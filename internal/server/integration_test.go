package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dn-11/11dog/internal/agent"
	"github.com/dn-11/11dog/internal/config"
	"github.com/dn-11/11dog/internal/dn11"
	"github.com/dn-11/11dog/internal/model"
	natsmq "github.com/dn-11/11dog/internal/mq/nats"
	"github.com/dn-11/11dog/internal/natsauth"
	"github.com/dn-11/11dog/internal/server"
	"github.com/dn-11/11dog/internal/store"
	"github.com/google/uuid"
	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
)

type testStack struct {
	cfg       *config.ServerConfig
	store     *store.SQLStore
	authMgr   *natsauth.Manager
	natsSrv   *natsserver.Server
	natsWSURL string
	broker    *natsmq.Broker
	hub       *server.Hub
	orch      *server.Orchestrator
	httpSrv   *httptest.Server
}

func startTestNATSServer(t *testing.T) (*natsserver.Server, string, string) {
	t.Helper()
	opKP, err := nkeys.CreateOperator()
	if err != nil {
		t.Fatal(err)
	}
	opPub, _ := opKP.PublicKey()

	sysKP, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	sysPub, _ := sysKP.PublicKey()
	sysClaims := jwt.NewAccountClaims(sysPub)
	sysClaims.Name = "SYS"
	sysJWT, err := sysClaims.Encode(opKP)
	if err != nil {
		t.Fatal(err)
	}

	opClaims := jwt.NewOperatorClaims(opPub)
	opClaims.Name = "11dog-test-operator"
	opClaims.SystemAccount = sysPub
	opJWT, err := opClaims.Encode(opKP)
	if err != nil {
		t.Fatal(err)
	}

	accKP, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	accPub, _ := accKP.PublicKey()
	accSeed, _ := accKP.Seed()
	accClaims := jwt.NewAccountClaims(accPub)
	accClaims.Name = "11dog"
	accClaims.Limits.JetStreamLimits = jwt.JetStreamLimits{
		MemoryStorage:        jwt.NoLimit,
		DiskStorage:          jwt.NoLimit,
		Streams:              jwt.NoLimit,
		Consumer:             jwt.NoLimit,
		MemoryMaxStreamBytes: jwt.NoLimit,
		DiskMaxStreamBytes:   jwt.NoLimit,
		MaxAckPending:        jwt.NoLimit,
	}
	accJWT, err := accClaims.Encode(opKP)
	if err != nil {
		t.Fatal(err)
	}

	// Pick a free local port for NATS WebSocket listener.
	wsLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	wsPort := wsLis.Addr().(*net.TCPAddr).Port
	_ = wsLis.Close()

	storeDir := t.TempDir()
	confPath := filepath.Join(t.TempDir(), "nats-server.conf")
	confContent := "host: 127.0.0.1\nport: -1\njetstream {\n  store_dir: " + strconv.Quote(storeDir) + "\n}\n" +
		"websocket {\n  host: 127.0.0.1\n  port: " + strconv.Itoa(wsPort) + "\n  no_tls: true\n}\n" +
		"operator: " + opJWT + "\n" +
		"system_account: " + sysPub + "\n" +
		"resolver: MEMORY\nresolver_preload: {\n  " + sysPub + ": " + sysJWT + "\n  " + accPub + ": " + accJWT + "\n}\n"
	if err := os.WriteFile(confPath, []byte(confContent), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := &natsserver.Options{}
	if err := opts.ProcessConfigFile(confPath); err != nil {
		t.Fatalf("parse test nats-server.conf: %v\n%s", err, confContent)
	}
	ns, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("create test nats server: %v", err)
	}
	if testing.Verbose() {
		ns.ConfigureLogger()
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("test nats server did not become ready in time")
	}
	t.Cleanup(func() {
		ns.Shutdown()
	})
	return ns, "ws://127.0.0.1:" + strconv.Itoa(wsPort), string(accSeed)
}

func startTestStack(t *testing.T, maxQueuePerNode int) *testStack {
	t.Helper()
	cfg := config.DefaultServerConfig()
	cfg.Auth.AdminToken = "test-admin-secret"
	cfg.NATS.MaxQueuePerNode = maxQueuePerNode
	cfg.NATS.TaskTTLSec = 30
	cfg.Limits.RateLimitRPM = 600
	cfg.Limits.RateLimitBurst = 100

	ns, natsWSURL, accSeed := startTestNATSServer(t)
	cfg.NATS.URL = ns.ClientURL()
	cfg.NATS.PublicURL = natsWSURL
	cfg.NATS.AccountSeed = accSeed

	authMgr, err := natsauth.NewManager(accSeed, cfg.NATS.StreamName)
	if err != nil {
		t.Fatal(err)
	}

	nodeStore, err := store.NewSQLStore("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := dn11.NewRegistry(cfg.DN11Prefixes)
	if err != nil {
		t.Fatal(err)
	}

	srvJWT, srvSeed, _, err := authMgr.IssueServerCreds()
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	broker, err := natsmq.NewBroker(ctx, natsmq.Options{
		URL:             cfg.NATS.URL,
		UserJWT:         srvJWT,
		UserSeed:        srvSeed,
		StreamName:      cfg.NATS.StreamName,
		MaxQueuePerNode: cfg.NATS.MaxQueuePerNode,
		TaskTTL:         time.Duration(cfg.NATS.TaskTTLSec) * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		logger = slog.Default()
	}
	hub, err := server.NewHub(ctx, cfg, broker, nodeStore, authMgr, logger)
	if err != nil {
		t.Fatal(err)
	}
	orch, err := server.NewOrchestrator(cfg, broker, hub, reg)
	if err != nil {
		t.Fatal(err)
	}

	handler := server.NewHTTPHandler(cfg, hub, orch, nodeStore, server.NewIPRateLimiter(600, 100), logger)
	httpSrv := httptest.NewServer(handler)

	t.Cleanup(func() {
		httpSrv.Close()
		hub.Close()
		_ = broker.Close()
		_ = nodeStore.Close()
	})

	return &testStack{
		cfg:       cfg,
		store:     nodeStore,
		authMgr:   authMgr,
		natsSrv:   ns,
		natsWSURL: natsWSURL,
		broker:    broker,
		hub:       hub,
		orch:      orch,
		httpSrv:   httpSrv,
	}
}

func registerDBNodeAndStartAgent(
	t *testing.T,
	st *testStack,
	name, region, group string,
	asn, maxConc uint32,
) (*store.NodeRecord, *agent.Client) {
	t.Helper()
	id := uuid.New()
	creds, err := st.authMgr.IssueAgentCreds(id)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.store.CreateNode(context.Background(), &store.NodeRecord{
		ID:             id,
		Name:           name,
		Region:         region,
		Group:          group,
		ASN:            asn,
		MaxConcurrency: maxConc,
		Creds:          creds,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultAgentConfig()
	cfg.NATSAddr = st.natsWSURL
	cfg.Creds = creds
	cfg.CredsFile = ""
	cfg.PIDFile = ""
	cfg.MaxConcurrency = maxConc

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	agentLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		agentLogger = slog.Default()
	}
	c := agent.NewClient(cfg, agentLogger)
	go func() {
		_ = c.Run(ctx)
	}()
	return rec, c
}

func waitForOnlineNodes(t *testing.T, baseURL string, wantCount int) []model.PublicNodeInfo {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	var lastNodes []model.PublicNodeInfo
	for time.Now().Before(deadline) {
		resp, err := http.Get(baseURL + "/api/v1/nodes")
		if err != nil {
			lastErr = err
		} else {
			var body struct {
				Nodes []model.PublicNodeInfo `json:"nodes"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			lastNodes = body.Nodes
			if len(body.Nodes) >= wantCount {
				return body.Nodes
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d online nodes (got=%d, lastErr=%v)", wantCount, len(lastNodes), lastErr)
	return nil
}

func createTaskHTTP(t *testing.T, baseURL string, req model.CreateTaskRequest) model.TaskSnapshot {
	t.Helper()
	raw, _ := json.Marshal(req)
	resp, err := http.Post(baseURL+"/api/v1/tasks", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("POST /api/v1/tasks failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("POST /api/v1/tasks status=%d body=%s", resp.StatusCode, b)
	}
	var snap model.TaskSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

func waitForSSEDone(t *testing.T, baseURL, taskID string) model.TaskSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/tasks/"+taskID+"/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE connect failed: %v", err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var curEvent string
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			curEvent = strings.TrimPrefix(line, "event: ")
			continue
		}
		if strings.HasPrefix(line, "data: ") && curEvent == "done" {
			data := strings.TrimPrefix(line, "data: ")
			var snap model.TaskSnapshot
			if err := json.Unmarshal([]byte(data), &snap); err != nil {
				t.Fatalf("unmarshal done snapshot: %v", err)
			}
			return snap
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("SSE read error: %v", err)
	}
	t.Fatal("SSE stream ended without done event")
	return model.TaskSnapshot{}
}

func TestE2ETcpingAndHTTPViaNativeNATSAndSSE(t *testing.T) {
	stack := startTestStack(t, 20)

	recHK, _ := registerDBNodeAndStartAgent(t, stack, "香港节点 01", "香港", "DN11-BGP", 4211110101, 4)
	recJP, _ := registerDBNodeAndStartAgent(t, stack, "东京节点 01", "东京", "DN11-IX", 4211110202, 4)
	nodes := waitForOnlineNodes(t, stack.httpSrv.URL, 2)

	for _, n := range nodes {
		if n.ID == uuid.Nil {
			t.Fatalf("expected non-nil UUID node_id, got %+v", n)
		}
	}

	// 1. Local TCP listener for TCPing verification.
	tcpLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLis.Close()
	go func() {
		for {
			c, err := tcpLis.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, portStr, _ := net.SplitHostPort(tcpLis.Addr().String())
	portNum, _ := strconv.Atoi(portStr)

	tcpSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeTcping,
		Target: "127.0.0.1",
		Params: model.ProbeParams{
			Tcping: &model.TcpingParams{
				Port: uint32(portNum),
			},
		},
	})
	doneTCP := waitForSSEDone(t, stack.httpSrv.URL, tcpSnap.TaskID)
	if doneTCP.CompletedNodes != 2 {
		t.Fatalf("tcping CompletedNodes=%d, want 2", doneTCP.CompletedNodes)
	}
	for _, nodeID := range []uuid.UUID{recHK.ID, recJP.ID} {
		res := doneTCP.Results[nodeID]
		if res == nil || res.Status != model.StatusCompleted || res.Tcping == nil {
			t.Fatalf("unexpected tcping result for %s: %+v", nodeID, res)
		}
		if res.Tcping.State != "open" || res.Tcping.Sent != 1 || res.Tcping.Connected != 1 || len(res.Tcping.RTTsMs) != 1 || res.Tcping.LossPercent != 0 {
			t.Fatalf("node %s tcping = %+v, want open with 1 sent/connected", nodeID, res.Tcping)
		}
	}

	// 2. Local HTTP server for HTTP probe verification.
	targetHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello dn11 via nats"))
	}))
	defer targetHTTP.Close()

	httpSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: targetHTTP.URL,
	})
	doneHTTP := waitForSSEDone(t, stack.httpSrv.URL, httpSnap.TaskID)
	if doneHTTP.CompletedNodes != 2 {
		t.Fatalf("http CompletedNodes=%d, want 2", doneHTTP.CompletedNodes)
	}
	for _, nodeID := range []uuid.UUID{recHK.ID, recJP.ID} {
		res := doneHTTP.Results[nodeID]
		if res == nil || res.Status != model.StatusCompleted || res.HTTP == nil {
			t.Fatalf("unexpected http result for %s: %+v", nodeID, res)
		}
		if res.HTTP.StatusCode != 200 || res.HTTP.Timing == nil {
			t.Fatalf("node %s http = %+v, want status 200 with timing", nodeID, res.HTTP)
		}
	}
}

func TestPublicAPISanitizationAndAdminAuthAndNATSConfig(t *testing.T) {
	stack := startTestStack(t, 20)
	registerDBNodeAndStartAgent(t, stack, "检查节点", "华东", "DN11-IX", 4211110505, 8)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	readyResp, err := http.Get(stack.httpSrv.URL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	readyRaw, _ := io.ReadAll(readyResp.Body)
	_ = readyResp.Body.Close()
	if readyResp.StatusCode != http.StatusOK || strings.Contains(string(readyRaw), "online_nodes") {
		t.Fatalf("unexpected /readyz status=%d body=%s", readyResp.StatusCode, readyRaw)
	}

	metaResp, err := http.Get(stack.httpSrv.URL + "/api/v1/meta")
	if err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := io.ReadAll(metaResp.Body)
	_ = metaResp.Body.Close()
	for _, forbidden := range []string{"nats_url", "max_queue_per_node", "version", "db_driver", "online_nodes"} {
		if strings.Contains(string(metaRaw), forbidden) {
			t.Fatalf("public /api/v1/meta leaked/contained forbidden field %q: %s", forbidden, metaRaw)
		}
	}
	var metaObj map[string]any
	if err := json.Unmarshal(metaRaw, &metaObj); err != nil {
		t.Fatal(err)
	}
	if v, ok := metaObj["continuous_interval_sec"].(float64); !ok || v != 1 {
		t.Fatalf("expected continuous_interval_sec=1 in /api/v1/meta, got %s", metaRaw)
	}

	nodesResp, err := http.Get(stack.httpSrv.URL + "/api/v1/nodes")
	if err != nil {
		t.Fatal(err)
	}
	nodesRaw, _ := io.ReadAll(nodesResp.Body)
	_ = nodesResp.Body.Close()
	for _, forbidden := range []string{"queue_depth", "max_concurrency", "active_tasks", "version", "last_seen_unix_ms", "token", "creds", "online_nodes", `"total"`} {
		if strings.Contains(string(nodesRaw), forbidden) {
			t.Fatalf("public /api/v1/nodes leaked/contained forbidden field %q: %s", forbidden, nodesRaw)
		}
	}

	for _, path := range []string{"/api/v1/admin/overview", "/api/v1/admin/nodes"} {
		unauthResp, err := http.Get(stack.httpSrv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = unauthResp.Body.Close()
		if unauthResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s without token status=%d, want 401", path, unauthResp.StatusCode)
		}

		req, _ := http.NewRequest(http.MethodGet, stack.httpSrv.URL+path, nil)
		req.Header.Set("X-Admin-Token", "test-admin-secret")
		authResp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		authBody, _ := io.ReadAll(authResp.Body)
		_ = authResp.Body.Close()
		if authResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s with token status=%d body=%s, want 200", path, authResp.StatusCode, authBody)
		}
	}
}

func TestAuthoritativeNodeCredsAndInstallScript(t *testing.T) {
	stack := startTestStack(t, 20)

	// 1. Create node via admin HTTP API (auto-generates UUID and mints .creds).
	createReqBody := `{"name":"数据库权威节点","region":"华南","group":"DN11-BGP","asn":4211110888,"max_concurrency":6}`
	req, _ := http.NewRequest(http.MethodPost, stack.httpSrv.URL+"/api/v1/admin/nodes", strings.NewReader(createReqBody))
	req.Header.Set("X-Admin-Token", "test-admin-secret")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var created model.NodeInfo
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.Token == "" || !strings.Contains(created.Creds, "BEGIN NATS USER JWT") {
		t.Fatalf("POST /api/v1/admin/nodes status=%d created=%+v", resp.StatusCode, created)
	}
	if created.ID == uuid.Nil {
		t.Fatalf("expected auto-generated UUID node_id, got %+v", created)
	}

	// 2. Verify static install script & token-authenticated .creds endpoint.
	scriptResp, err := http.Get(stack.httpSrv.URL + "/scripts/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	scriptBody, _ := io.ReadAll(scriptResp.Body)
	_ = scriptResp.Body.Close()
	if scriptResp.StatusCode != http.StatusOK ||
		strings.Contains(string(scriptBody), "BEGIN USER NKEY SEED") ||
		strings.Contains(string(scriptBody), created.Creds) ||
		!strings.Contains(string(scriptBody), "--token") ||
		!strings.Contains(string(scriptBody), "--nats") ||
		!strings.Contains(string(scriptBody), "ReadWritePaths=${INSTALL_DIR}") {
		t.Fatalf("unexpected static install script status=%d body=%s", scriptResp.StatusCode, scriptBody)
	}

	credsReq, _ := http.NewRequest(http.MethodGet, stack.httpSrv.URL+"/scripts/creds", nil)
	credsReq.Header.Set("Authorization", "Bearer "+created.Token)
	credsResp, err := http.DefaultClient.Do(credsReq)
	if err != nil {
		t.Fatal(err)
	}
	credsBody, _ := io.ReadAll(credsResp.Body)
	_ = credsResp.Body.Close()
	if credsResp.StatusCode != http.StatusOK || !strings.Contains(string(credsBody), "BEGIN NATS USER JWT") {
		t.Fatalf("unexpected /scripts/creds status=%d body=%s", credsResp.StatusCode, credsBody)
	}

	badScriptResp, err := http.Get(stack.httpSrv.URL + "/scripts/creds?token=bad;rm%20-rf")
	if err != nil {
		t.Fatal(err)
	}
	_ = badScriptResp.Body.Close()
	if badScriptResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid script token param, got %d", badScriptResp.StatusCode)
	}
}

func TestAdminTargetPolicyEnforcement(t *testing.T) {
	stack := startTestStack(t, 20)
	registerDBNodeAndStartAgent(t, stack, "策略测试节点", "华东", "DN11-BGP", 4211110401, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	policyPayload := `{"enabled":true,"allow_rules":["127.0.0.0/8","*.allowed.dn11"],"deny_rules":["blocked.allowed.dn11"]}`
	putReq, _ := http.NewRequest(http.MethodPut, stack.httpSrv.URL+"/api/v1/admin/target-policy", strings.NewReader(policyPayload))
	putReq.Header.Set("X-Admin-Token", "test-admin-secret")
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT target-policy status=%d, want 200", putResp.StatusCode)
	}

	for _, badTarget := range []string{"1.1.1.1", "blocked.allowed.dn11", "evil.example.com", "0177.0.0.1", "127.1", "2130706433", "0x7f000001"} {
		raw, _ := json.Marshal(model.CreateTaskRequest{
			Type:   model.ProbePing,
			Target: badTarget,
		})
		resp, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for restricted target %q, got %d", badTarget, resp.StatusCode)
		}
	}

	// Uppercase HTTP/HTTPS scheme must normalize to lowercase and obey TargetPolicy (allow 127.0.0.0/8, reject ftp://).
	snapUpperHTTP := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: "HTTP://127.0.0.1:8080/ok",
	})
	if snapUpperHTTP.Target != "http://127.0.0.1:8080/ok" {
		t.Fatalf("expected normalized target http://127.0.0.1:8080/ok, got %q", snapUpperHTTP.Target)
	}
	snapUpperHTTPS := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: "HTTPS://127.0.0.1:8443/Path",
	})
	if snapUpperHTTPS.Target != "https://127.0.0.1:8443/Path" {
		t.Fatalf("expected normalized target https://127.0.0.1:8443/Path, got %q", snapUpperHTTPS.Target)
	}
	// Trailing-dot IP inside allowed 127.0.0.0/8 passes, and ftp:// is rejected.
	_ = createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: "http://127.0.0.1.:80/ok",
	})

	// When 127.0.0.0/8 is in deny_rules, uppercase HTTP://127.0.0.1, trailing-dot 127.0.0.1., and ftp:// must all return 400.
	denyLoopback := `{"enabled":true,"allow_rules":[],"deny_rules":["127.0.0.0/8"]}`
	denyReq, _ := http.NewRequest(http.MethodPut, stack.httpSrv.URL+"/api/v1/admin/target-policy", strings.NewReader(denyLoopback))
	denyReq.Header.Set("X-Admin-Token", "test-admin-secret")
	denyReq.Header.Set("Content-Type", "application/json")
	denyResp, err := http.DefaultClient.Do(denyReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = denyResp.Body.Close()
	if denyResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT denyLoopback status=%d, want 200", denyResp.StatusCode)
	}
	for _, tc := range []model.CreateTaskRequest{
		{Type: model.ProbeHTTP, Target: "HTTP://127.0.0.1:80/ok"},
		{Type: model.ProbeHTTP, Target: "HTTPS://127.0.0.1:443/ok"},
		{Type: model.ProbeHTTP, Target: "http://127.0.0.1.:80/ok"},
		{Type: model.ProbeHTTP, Target: "ftp://127.0.0.1/ok"},
		{Type: model.ProbeTcping, Target: "127.0.0.1.", Params: model.ProbeParams{Tcping: &model.TcpingParams{Port: 80}}},
		{Type: model.ProbePing, Target: "127.0.0.1."},
	} {
		raw, _ := json.Marshal(tc)
		resp, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 under deny_rules 127.0.0.0/8 for %+v, got %d", tc, resp.StatusCode)
		}
	}

	// Restore allow_rules for remaining assertions in this test.
	restoreReq, _ := http.NewRequest(http.MethodPut, stack.httpSrv.URL+"/api/v1/admin/target-policy", strings.NewReader(policyPayload))
	restoreReq.Header.Set("X-Admin-Token", "test-admin-secret")
	restoreReq.Header.Set("Content-Type", "application/json")
	restoreResp, err := http.DefaultClient.Do(restoreReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = restoreResp.Body.Close()

	rawOK, _ := json.Marshal(model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "ok.allowed.dn11",
	})
	respOK, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(rawOK))
	if err != nil {
		t.Fatal(err)
	}
	var snapDefaultDNS model.TaskSnapshot
	_ = json.NewDecoder(respOK.Body).Decode(&snapDefaultDNS)
	_ = respOK.Body.Close()
	if respOK.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for allowed wildcard target with omitted dns_server, got %d", respOK.StatusCode)
	}
	if snapDefaultDNS.Params.DNS == nil || snapDefaultDNS.Params.DNS.DNSServer != "172.16.255.53" {
		t.Fatalf("expected omitted dns_server to normalize to 172.16.255.53, got %+v", snapDefaultDNS.Params.DNS)
	}

	// User-supplied dns_server outside allow_rules (including explicit default IP when not allowed) must return 400.
	for _, disallowedDNS := range []string{"8.8.8.8", "172.16.255.53"} {
		rawBadDNS, _ := json.Marshal(model.CreateTaskRequest{
			Type:   model.ProbeDNS,
			Target: "ok.allowed.dn11",
			Params: model.ProbeParams{
				DNS: &model.DNSParams{
					RecordType: "A",
					DNSServer:  disallowedDNS,
				},
			},
		})
		respBadDNS, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(rawBadDNS))
		if err != nil {
			t.Fatal(err)
		}
		badBody, _ := io.ReadAll(respBadDNS.Body)
		_ = respBadDNS.Body.Close()
		if respBadDNS.StatusCode != http.StatusBadRequest || !strings.Contains(string(badBody), "不在全局允许的测试范围内") {
			t.Fatalf("expected 400 TargetPolicy allowlist rejection for dns_server %q, got status=%d body=%s", disallowedDNS, respBadDNS.StatusCode, badBody)
		}
	}

	// User-supplied dns_server inside allow_rules and not denied must return 201.
	snapAllowedDNS := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "ok.allowed.dn11",
		Params: model.ProbeParams{
			DNS: &model.DNSParams{
				RecordType: "A",
				DNSServer:  "127.0.0.1",
			},
		},
	})
	if snapAllowedDNS.Params.DNS == nil || snapAllowedDNS.Params.DNS.DNSServer != "127.0.0.1" {
		t.Fatalf("expected allowed dns_server 127.0.0.1, got %+v", snapAllowedDNS.Params.DNS)
	}

	// Dynamic PUT /api/v1/admin/target-policy update must immediately enforce new allow/deny rules on dns_server.
	dynPolicy := `{"enabled":true,"allow_rules":["172.16.0.0/16","*.allowed.dn11"],"deny_rules":["172.16.1.0/24","blocked.allowed.dn11"]}`
	dynReq, _ := http.NewRequest(http.MethodPut, stack.httpSrv.URL+"/api/v1/admin/target-policy", strings.NewReader(dynPolicy))
	dynReq.Header.Set("X-Admin-Token", "test-admin-secret")
	dynReq.Header.Set("Content-Type", "application/json")
	dynResp, err := http.DefaultClient.Do(dynReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = dynResp.Body.Close()
	if dynResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT dynamic target-policy status=%d, want 200", dynResp.StatusCode)
	}

	// Previously allowed 127.0.0.1 is now outside allow_rules -> 400.
	rawOldAllowed, _ := json.Marshal(model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "ok.allowed.dn11",
		Params: model.ProbeParams{DNS: &model.DNSParams{RecordType: "A", DNSServer: "127.0.0.1"}},
	})
	respOldAllowed, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(rawOldAllowed))
	if err != nil {
		t.Fatal(err)
	}
	oldAllowedBody, _ := io.ReadAll(respOldAllowed.Body)
	_ = respOldAllowed.Body.Close()
	if respOldAllowed.StatusCode != http.StatusBadRequest || !strings.Contains(string(oldAllowedBody), "不在全局允许的测试范围内") {
		t.Fatalf("expected 400 after policy update for dns_server 127.0.0.1, got status=%d body=%s", respOldAllowed.StatusCode, oldAllowedBody)
	}

	// User-supplied dns_server matching deny_rules inside an allow CIDR -> 400.
	rawDeniedDNS, _ := json.Marshal(model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "ok.allowed.dn11",
		Params: model.ProbeParams{DNS: &model.DNSParams{RecordType: "A", DNSServer: "172.16.1.53"}},
	})
	respDeniedDNS, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(rawDeniedDNS))
	if err != nil {
		t.Fatal(err)
	}
	deniedBody, _ := io.ReadAll(respDeniedDNS.Body)
	_ = respDeniedDNS.Body.Close()
	if respDeniedDNS.StatusCode != http.StatusBadRequest || !strings.Contains(string(deniedBody), "命中全局禁止规则") {
		t.Fatalf("expected 400 deny rule rejection for dns_server 172.16.1.53, got status=%d body=%s", respDeniedDNS.StatusCode, deniedBody)
	}

	// User-supplied dns_server within updated allow_rules and not denied -> 201.
	snapDynAllowed := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "ok.allowed.dn11",
		Params: model.ProbeParams{DNS: &model.DNSParams{RecordType: "A", DNSServer: "172.16.2.53"}},
	})
	if snapDynAllowed.Params.DNS == nil || snapDynAllowed.Params.DNS.DNSServer != "172.16.2.53" {
		t.Fatalf("expected allowed dns_server 172.16.2.53, got %+v", snapDynAllowed.Params.DNS)
	}

	// Submitting empty allow/deny rule arrays must succeed and serialize as [] (not null).
	emptyReq, _ := http.NewRequest(http.MethodPut, stack.httpSrv.URL+"/api/v1/admin/target-policy", strings.NewReader(`{"enabled":true,"allow_rules":[],"deny_rules":[]}`))
	emptyReq.Header.Set("X-Admin-Token", "test-admin-secret")
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyResp, err := http.DefaultClient.Do(emptyReq)
	if err != nil {
		t.Fatal(err)
	}
	emptyBody, _ := io.ReadAll(emptyResp.Body)
	_ = emptyResp.Body.Close()
	if emptyResp.StatusCode != http.StatusOK ||
		!strings.Contains(string(emptyBody), `"allow_rules":[]`) ||
		!strings.Contains(string(emptyBody), `"deny_rules":[]`) {
		t.Fatalf("PUT empty target-policy status=%d body=%s", emptyResp.StatusCode, emptyBody)
	}
}

func TestAgentSelfUpdateDispatchAndApplyOverNATS(t *testing.T) {
	stack := startTestStack(t, 20)

	prevVer := agent.Version
	agent.Version = "1.0.0"
	defer func() { agent.Version = prevVer }()

	binDir := t.TempDir()
	stack.cfg.AgentBinDir = binDir
	hostedFilename := server.AgentBinaryFilename(runtime.GOOS, runtime.GOARCH)
	newBinaryPayload := []byte("fake-new-11dog-agent-binary-v2.0.0-nats")
	if err := os.WriteFile(filepath.Join(binDir, hostedFilename), newBinaryPayload, 0o755); err != nil {
		t.Fatal(err)
	}

	agentDir := t.TempDir()
	fakeExePath := filepath.Join(agentDir, "11dog-agent")
	if runtime.GOOS == "windows" {
		fakeExePath += ".exe"
	}
	if err := os.WriteFile(fakeExePath, []byte("old-agent-binary-v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	id := uuid.New()
	creds, err := stack.authMgr.IssueAgentCreds(id)
	if err != nil {
		t.Fatal(err)
	}
	recUpd, err := stack.store.CreateNode(context.Background(), &store.NodeRecord{
		ID:             id,
		Name:           "自更新测试节点",
		Region:         "香港",
		Group:          "DN11-BGP",
		ASN:            4211110777,
		MaxConcurrency: 4,
		Creds:          creds,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}

	agentCfg := config.DefaultAgentConfig()
	agentCfg.NATSAddr = stack.natsWSURL
	agentCfg.Creds = creds
	agentCfg.CredsFile = ""
	agentCfg.PIDFile = ""
	agentCfg.MaxConcurrency = 4

	oldCtx, stopOldAgent := context.WithCancel(context.Background())
	defer stopOldAgent()

	agentLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		agentLogger = slog.Default()
	}
	client := agent.NewClient(agentCfg, agentLogger)

	var restarted atomic.Bool
	client.SetUpdateHooks(
		func() (string, error) { return fakeExePath, nil },
		func(_ string) error {
			restarted.Store(true)
			return nil
		},
	)
	go func() {
		_ = client.Run(oldCtx)
	}()

	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	updReq, _ := http.NewRequest(
		http.MethodPost,
		stack.httpSrv.URL+"/api/v1/admin/nodes/"+recUpd.ID.String()+"/update",
		strings.NewReader(`{"version":"2.0.0","force":true}`),
	)
	updReq.Header.Set("X-Admin-Token", "test-admin-secret")
	updReq.Header.Set("Content-Type", "application/json")
	updResp, err := http.DefaultClient.Do(updReq)
	if err != nil {
		t.Fatal(err)
	}
	updBody, _ := io.ReadAll(updResp.Body)
	_ = updResp.Body.Close()
	if updResp.StatusCode != http.StatusOK {
		t.Fatalf("POST update status=%d body=%s, want 200", updResp.StatusCode, updBody)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if restarted.Load() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !restarted.Load() {
		t.Fatal("timed out waiting for agent self-update restart hook")
	}

	replacedBytes, err := os.ReadFile(fakeExePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(replacedBytes, newBinaryPayload) {
		t.Fatalf("replaced binary content = %q, want %q", string(replacedBytes), string(newBinaryPayload))
	}

	fetchAdminNodeList := func() []model.NodeInfo {
		nodesReq, _ := http.NewRequest(http.MethodGet, stack.httpSrv.URL+"/api/v1/admin/nodes", nil)
		nodesReq.Header.Set("X-Admin-Token", "test-admin-secret")
		nodesResp, err := http.DefaultClient.Do(nodesReq)
		if err != nil {
			return nil
		}
		var nodesBody struct {
			Nodes []model.NodeInfo `json:"nodes"`
		}
		_ = json.NewDecoder(nodesResp.Body).Decode(&nodesBody)
		_ = nodesResp.Body.Close()
		return nodesBody.Nodes
	}

	// 1. Before the new agent process comes online, status stays "restarting".
	deadlineStatus := time.Now().Add(3 * time.Second)
	var lastNodes []model.NodeInfo
	seenRestarting := false
	for time.Now().Before(deadlineStatus) {
		lastNodes = fetchAdminNodeList()
		if len(lastNodes) == 1 && lastNodes[0].UpdateStatus != nil && lastNodes[0].UpdateStatus.State == "restarting" {
			seenRestarting = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !seenRestarting {
		t.Fatalf("expected node update_status=restarting in NATS KV before new process starts, got %+v", lastNodes)
	}

	// 2. Simulate new agent process starting up with upgraded version 2.0.0;
	// Hub must automatically close the state loop from "restarting" to "up_to_date".
	stopOldAgent()
	agent.Version = "2.0.0"

	newCtx, stopNewAgent := context.WithCancel(context.Background())
	defer stopNewAgent()
	newClient := agent.NewClient(agentCfg, agentLogger)
	go func() {
		_ = newClient.Run(newCtx)
	}()

	deadlineConverge := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineConverge) {
		lastNodes = fetchAdminNodeList()
		if len(lastNodes) == 1 &&
			lastNodes[0].Version == "2.0.0" &&
			lastNodes[0].UpdateStatus != nil &&
			lastNodes[0].UpdateStatus.State == "up_to_date" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected node update_status to converge to up_to_date after new process connects, got %+v", lastNodes)
}

func TestAgentSelfUpdateVersionMismatchOnRestart(t *testing.T) {
	stack := startTestStack(t, 20)

	prevVer := agent.Version
	agent.Version = "1.0.0"
	defer func() { agent.Version = prevVer }()

	binDir := t.TempDir()
	stack.cfg.AgentBinDir = binDir
	hostedFilename := server.AgentBinaryFilename(runtime.GOOS, runtime.GOARCH)
	if err := os.WriteFile(filepath.Join(binDir, hostedFilename), []byte("rollback-binary-v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	fakeExePath := filepath.Join(t.TempDir(), "11dog-agent")
	if runtime.GOOS == "windows" {
		fakeExePath += ".exe"
	}
	if err := os.WriteFile(fakeExePath, []byte("old-binary-v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	id := uuid.New()
	creds, err := stack.authMgr.IssueAgentCreds(id)
	if err != nil {
		t.Fatal(err)
	}
	recUpd, err := stack.store.CreateNode(context.Background(), &store.NodeRecord{
		ID:             id,
		Name:           "回滚检测节点",
		Region:         "东京",
		Group:          "DN11-IX",
		ASN:            4211110778,
		MaxConcurrency: 4,
		Creds:          creds,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}

	agentCfg := config.DefaultAgentConfig()
	agentCfg.NATSAddr = stack.natsWSURL
	agentCfg.Creds = creds
	agentCfg.MaxConcurrency = 4

	oldCtx, stopOld := context.WithCancel(context.Background())
	defer stopOld()
	agentLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	oldClient := agent.NewClient(agentCfg, agentLogger)

	var restarted atomic.Bool
	oldClient.SetUpdateHooks(
		func() (string, error) { return fakeExePath, nil },
		func(_ string) error {
			restarted.Store(true)
			return nil
		},
	)
	go func() { _ = oldClient.Run(oldCtx) }()

	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	updReq, _ := http.NewRequest(
		http.MethodPost,
		stack.httpSrv.URL+"/api/v1/admin/nodes/"+recUpd.ID.String()+"/update",
		strings.NewReader(`{"version":"2.0.0","force":true}`),
	)
	updReq.Header.Set("X-Admin-Token", "test-admin-secret")
	updReq.Header.Set("Content-Type", "application/json")
	updResp, err := http.DefaultClient.Do(updReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = updResp.Body.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && !restarted.Load() {
		time.Sleep(50 * time.Millisecond)
	}
	if !restarted.Load() {
		t.Fatal("timed out waiting for restart hook")
	}

	// Simulate container/process restarting back into old version 1.0.0 instead of target 2.0.0.
	stopOld()
	agent.Version = "1.0.0"

	newCtx, stopNew := context.WithCancel(context.Background())
	defer stopNew()
	newClient := agent.NewClient(agentCfg, agentLogger)
	go func() { _ = newClient.Run(newCtx) }()

	deadlineFail := time.Now().Add(5 * time.Second)
	var lastNodes []model.NodeInfo
	for time.Now().Before(deadlineFail) {
		nodesReq, _ := http.NewRequest(http.MethodGet, stack.httpSrv.URL+"/api/v1/admin/nodes", nil)
		nodesReq.Header.Set("X-Admin-Token", "test-admin-secret")
		nodesResp, err := http.DefaultClient.Do(nodesReq)
		if err == nil {
			var nodesBody struct {
				Nodes []model.NodeInfo `json:"nodes"`
			}
			_ = json.NewDecoder(nodesResp.Body).Decode(&nodesBody)
			_ = nodesResp.Body.Close()
			lastNodes = nodesBody.Nodes
			if len(lastNodes) == 1 &&
				lastNodes[0].UpdateStatus != nil &&
				lastNodes[0].UpdateStatus.State == "failed" &&
				strings.Contains(lastNodes[0].UpdateStatus.Message, "不一致") {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected update_status=failed on post-restart version mismatch, got %+v", lastNodes)
}

func TestAgentSelfUpdateRestartedSignalAndStuckTimeout(t *testing.T) {
	stack := startTestStack(t, 20)

	prevVer := agent.Version
	agent.Version = "1.0.0"
	defer func() { agent.Version = prevVer }()

	rec, _ := registerDBNodeAndStartAgent(t, stack, "超时与信号测试节点", "华东", "DN11-BGP", 4211110779, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	ctx := context.Background()
	updatesKV, err := stack.broker.JetStream().KeyValue(ctx, "DOG_UPDATES")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify tableflip child "restarted" signal closes "restarting" -> "up_to_date".
	curConnMs := stack.hub.ListNodes()[0].ConnectedAtMs
	restartingRaw, _ := json.Marshal(model.AgentUpdateState{
		TargetVersion:     "2.0.0",
		PreviousVersion:   "1.0.0",
		PrevConnectedAtMs: curConnMs,
		State:             "restarting",
		Message:           "正在平滑切换进程...",
		UpdatedAtMs:       time.Now().UnixMilli(),
	})
	if _, err := updatesKV.Put(ctx, rec.ID.String(), restartingRaw); err != nil {
		t.Fatal(err)
	}

	restartedSignal, _ := json.Marshal(model.AgentUpdateState{
		TargetVersion: "2.0.0",
		State:         "restarted",
		Message:       "平滑重启完成，当前运行版本 2.0.0",
		UpdatedAtMs:   time.Now().UnixMilli(),
	})
	if err := stack.broker.Conn().Publish("agent.update."+rec.ID.String(), restartedSignal); err != nil {
		t.Fatal(err)
	}
	_ = stack.broker.Conn().Flush()

	deadline := time.Now().Add(3 * time.Second)
	converged := false
	for time.Now().Before(deadline) {
		nodes := stack.hub.ListNodes()
		if len(nodes) == 1 && nodes[0].UpdateStatus != nil && nodes[0].UpdateStatus.State == "up_to_date" {
			converged = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !converged {
		t.Fatalf("expected restarted signal to converge state to up_to_date, got %+v", stack.hub.ListNodes())
	}

	// 2. Verify a stuck "restarting" state (e.g. crashed binary, no new session) times out to "failed".
	staleRestartingRaw, _ := json.Marshal(model.AgentUpdateState{
		TargetVersion:     "3.0.0",
		PreviousVersion:   "1.0.0",
		PrevConnectedAtMs: curConnMs,
		State:             "restarting",
		Message:           "正在平滑切换进程...",
		UpdatedAtMs:       time.Now().Add(-3 * time.Minute).UnixMilli(),
	})
	if _, err := updatesKV.Put(ctx, rec.ID.String(), staleRestartingRaw); err != nil {
		t.Fatal(err)
	}

	afterTimeout := stack.hub.ListNodes()
	if len(afterTimeout) != 1 || afterTimeout[0].UpdateStatus == nil || afterTimeout[0].UpdateStatus.State != "failed" {
		t.Fatalf("expected stale restarting state to converge to failed, got %+v", afterTimeout)
	}
	if !strings.Contains(afterTimeout[0].UpdateStatus.Message, "等待节点重启上线超时") {
		t.Fatalf("unexpected timeout failure message: %+v", afterTimeout[0].UpdateStatus)
	}
}

func TestSSERealtimeDN11EnrichmentAndFixedDNSAndNoIPv6(t *testing.T) {
	stack := startTestStack(t, 20)
	rec1, _ := registerDBNodeAndStartAgent(t, stack, "香港节点 01", "香港", "DN11-BGP", 4211110101, 4)
	rec2, _ := registerDBNodeAndStartAgent(t, stack, "东京节点 02", "东京", "DN11-IX", 4211110202, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 2)

	// 1. IPv6 target and AAAA DNS record type must be rejected.
	for _, payload := range []string{
		`{"type":"ping","target":"fd00::1"}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"AAAA"}}}`,
	} {
		resp, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for IPv6/AAAA request %s, got %d", payload, resp.StatusCode)
		}
	}

	// 2. Custom dns_server validation: invalid formats return 400, omitted normalizes to 172.16.255.53,
	//    and valid IPv4 propagates to snapshot & agent subtask execution.
	for _, badDNS := range []string{
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"dns.google"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"8.8.8.8:53"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"::1"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"::ffff:8.8.8.8"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"172.16.255.0/24"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"[172.16.255.53]"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"8.8.8.8 1.1.1.1"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"record_type":"A","dns_server":"0172.016.255.053"}}}`,
	} {
		badDNSResp, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", strings.NewReader(badDNS))
		if err != nil {
			t.Fatal(err)
		}
		_ = badDNSResp.Body.Close()
		if badDNSResp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid dns_server payload %s, got %d", badDNS, badDNSResp.StatusCode)
		}
	}

	dnsSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeDNS,
		Target: "example.dn11",
		Params: model.ProbeParams{
			DNS: &model.DNSParams{
				RecordType: "A",
			},
		},
	})
	if dnsSnap.Params.DNS == nil || dnsSnap.Params.DNS.RecordType != "A" || dnsSnap.Params.DNS.DNSServer != "172.16.255.53" {
		t.Fatalf("expected normalized DNSParams{RecordType: A, DNSServer: 172.16.255.53}, got %+v", dnsSnap.Params.DNS)
	}

	customDNSSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:    model.ProbeDNS,
		Target:  "example.dn11",
		NodeIDs: []uuid.UUID{rec1.ID},
		Params: model.ProbeParams{
			DNS: &model.DNSParams{
				RecordType: "A",
				DNSServer:  " 127.0.0.1 ",
			},
		},
	})
	if customDNSSnap.Params.DNS == nil || customDNSSnap.Params.DNS.DNSServer != "127.0.0.1" {
		t.Fatalf("expected trimmed canonical DNSServer 127.0.0.1, got %+v", customDNSSnap.Params.DNS)
	}
	doneCustomDNS := waitForSSEDone(t, stack.httpSrv.URL, customDNSSnap.TaskID)
	resCustomDNS := doneCustomDNS.Results[rec1.ID]
	if resCustomDNS == nil || resCustomDNS.DNS == nil || resCustomDNS.DNS.ServerUsed != "127.0.0.1:53" {
		t.Fatalf("expected agent subtask to propagate ServerUsed=127.0.0.1:53, got %+v", resCustomDNS)
	}

	// 3. Verify SSE "progress" and "result" events carry DN11 ASN ownership BEFORE "done".
	snap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:    model.ProbeTraceroute,
		Target:  "172.16.10.1",
		NodeIDs: []uuid.UUID{rec1.ID, rec2.ID},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, stack.httpSrv.URL+"/api/v1/tasks/"+snap.TaskID+"/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Publish a progress hop & result for rec1 only (leaving rec2 unfinished so "done" is NOT emitted yet).
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
			EventType: "progress",
			TaskID:    snap.TaskID,
			NodeID:    rec1.ID,
			Type:      model.ProbeTraceroute,
			Status:    model.StatusRunning,
			Progress: &model.ProgressPayload{
				TracerouteHop: &model.TracerouteHop{
					Hop:      1,
					IP:       "172.16.1.1",
					RTTsMs:   []float64{2.5},
					AvgRTTMs: 2.5,
				},
			},
		})
		time.Sleep(40 * time.Millisecond)
		_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
			EventType: "result",
			TaskID:    snap.TaskID,
			NodeID:    rec1.ID,
			Type:      model.ProbeTraceroute,
			Status:    model.StatusCompleted,
			Result: &model.NodeTaskResult{
				TaskID:     snap.TaskID,
				NodeID:     rec1.ID,
				Type:       model.ProbeTraceroute,
				Status:     model.StatusCompleted,
				ResolvedIP: "172.16.10.1",
			},
		})
	}()

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var curEvent string
	gotProgressDN11 := false
	gotResultDN11 := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			curEvent = strings.TrimPrefix(line, "event: ")
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		switch curEvent {
		case "progress":
			var ev model.TaskEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil &&
				ev.Progress != nil && ev.Progress.TracerouteHop != nil &&
				ev.Progress.TracerouteHop.DN11 != nil &&
				ev.Progress.TracerouteHop.DN11.ASN == 4211110000 {
				gotProgressDN11 = true
			}
		case "result":
			var ev model.TaskEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil &&
				ev.Result != nil &&
				ev.Result.NodeName == "香港节点 01" &&
				ev.Result.ResolvedDN11 != nil &&
				ev.Result.ResolvedDN11.ASN == 4211110000 {
				gotResultDN11 = true
			}
		}
		if gotProgressDN11 && gotResultDN11 {
			return
		}
	}
	t.Fatalf("expected live SSE DN11 enrichment before done: gotProgressDN11=%v gotResultDN11=%v", gotProgressDN11, gotResultDN11)
}

func TestTaskValidationModeAndUnknownFields(t *testing.T) {
	stack := startTestStack(t, 20)
	registerDBNodeAndStartAgent(t, stack, "校验节点", "香港", "DN11-BGP", 4211110101, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	postRaw := func(body string) int {
		resp, err := http.Post(stack.httpSrv.URL+"/api/v1/tasks", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Valid modes
	for _, validBody := range []string{
		`{"type":"ping","target":"127.0.0.1"}`,
		`{"type":"ping","target":"127.0.0.1","mode":"single"}`,
		`{"type":"ping","target":"127.0.0.1","mode":"continuous"}`,
		`{"type":"tcping","target":"127.0.0.1","mode":"continuous","params":{"tcping":{"port":80}}}`,
		`{"type":"http","target":"http://127.0.0.1","mode":"single"}`,
		`{"type":"http","target":"HTTP://127.0.0.1:8080/ok","mode":"single"}`,
		`{"type":"http","target":"HTTPS://127.0.0.1:8443/ok","mode":"single"}`,
		`{"type":"traceroute","target":"127.0.0.1","mode":"single"}`,
		`{"type":"dns","target":"example.dn11","mode":"single"}`,
		`{"type":"dns","target":"example.dn11","mode":"single","params":{"dns":{"dns_server":"1.1.1.1"}}}`,
		`{"type":"dns","target":"example.dn11","mode":"single","params":{"dns":{"dns_server":" 8.8.8.8 "}}}`,
		`{"type":"dns","target":"example.dn11","mode":"single","params":{"dns":{"dns_server":"   "}}}`,
	} {
		if code := postRaw(validBody); code != http.StatusCreated {
			t.Fatalf("valid payload %s returned %d, want 201", validBody, code)
		}
	}

	// Verify scheme normalization in returned TaskSnapshot.
	upperSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: "HTTPS://127.0.0.1:8443/MixedCase",
	})
	if upperSnap.Target != "https://127.0.0.1:8443/MixedCase" {
		t.Fatalf("expected lowercase scheme normalization, got %q", upperSnap.Target)
	}

	// Invalid modes, disallowed continuous types, removed/unknown fields, foreign params, non-HTTP schemes, non-canonical IPv4, trailing tokens
	for _, invalidBody := range []string{
		`{"type":"ping","target":"127.0.0.1","mode":"burst"}`,
		`{"type":"http","target":"http://127.0.0.1","mode":"continuous"}`,
		`{"type":"traceroute","target":"127.0.0.1","mode":"continuous"}`,
		`{"type":"dns","target":"example.dn11","mode":"continuous"}`,
		`{"type":"ping","target":"127.0.0.1","timeout_ms":5000}`,
		`{"type":"ping","target":"127.0.0.1","continuous_interval_sec":5}`,
		`{"type":"ping","target":"127.0.0.1","params":{"ping":{"count":4}}}`,
		`{"type":"ping","target":"127.0.0.1","params":{"ping":{}}}`,
		`{"type":"ping","target":"127.0.0.1","params":{"dns":{"dns_server":"evil.com"}}}`,
		`{"type":"ping","target":"127.0.0.1","params":{"http":{"method":"GET"}}}`,
		`{"type":"ping","target":"127.0.0.1","params":{"tcping":{"port":80}}}`,
		`{"type":"traceroute","target":"127.0.0.1","params":{"tcping":{"port":80}}}`,
		`{"type":"http","target":"http://127.0.0.1","params":{"dns":{"record_type":"A"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"http":{"method":"GET"}}}`,
		`{"type":"http","target":"ftp://127.0.0.1/ok"}`,
		`{"type":"http","target":"file:///etc/passwd"}`,
		`{"type":"http","target":"javascript:alert(1)"}`,
		`{"type":"http","target":"http://:8080/ok"}`,
		`{"type":"http","target":"http://127.0.0.1:99999/ok"}`,
		`{"type":"ping","target":"://bad"}`,
		`{"type":"ping","target":"http://:8080"}`,
		`{"type":"tcping","target":"://bad","params":{"tcping":{"port":80}}}`,
		`{"type":"traceroute","target":"http://:8080"}`,
		`{"type":"ping","target":"::ffff:127.0.0.1"}`,
		`{"type":"http","target":"http://[::ffff:127.0.0.1]:8080/ok"}`,
		`{"type":"ping","target":"0177.0.0.1"}`,
		`{"type":"ping","target":"127.1"}`,
		`{"type":"ping","target":"2130706433"}`,
		`{"type":"ping","target":"0x7f000001"}`,
		`{"type":"http","target":"http://0177.0.0.1:80/ok"}`,
		`{"type":"http","target":"http://127.1:80/ok"}`,
		`{"type":"tcping","target":"127.0.0.1","params":{"tcping":{"port":80,"count":4}}}`,
		`{"type":"tcping","target":"127.0.0.1","params":{"tcping":{"port":80,"interval_ms":200}}}`,
		`{"type":"http","target":"http://127.0.0.1","params":{"http":{"follow_redirects":true}}}`,
		`{"type":"http","target":"http://127.0.0.1","params":{"http":{"insecure_skip_verify":true}}}`,
		`{"type":"http","target":"http://127.0.0.1","params":{"http":{"host_header":"evil.dn11"}}}`,
		`{"type":"http","target":"http://127.0.0.1","params":{"http":{"headers":{"X-Test":"1"}}}}`,
		`{"type":"traceroute","target":"127.0.0.1","params":{"traceroute":{"max_hops":10}}}`,
		`{"type":"traceroute","target":"127.0.0.1","params":{"traceroute":{}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"dns_server":"dns.google"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"dns_server":"1.1.1.1:53"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"dns_server":"::1"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"dns_server":"::ffff:1.1.1.1"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"dns_server":"1.1.1.0/24"}}}`,
		`{"type":"dns","target":"example.dn11","params":{"dns":{"unknown_field":1}}}`,
		`{"type":"ping","target":"127.0.0.1"}{"extra":1}`,
	} {
		if code := postRaw(invalidBody); code != http.StatusBadRequest {
			t.Fatalf("invalid payload %s returned %d, want 400", invalidBody, code)
		}
	}
}

func TestE2EHTTPNoRedirectAndStrictTLS(t *testing.T) {
	stack := startTestStack(t, 20)
	rec, _ := registerDBNodeAndStartAgent(t, stack, "HTTP测试节点", "香港", "DN11-BGP", 4211110101, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	// 1. 302 redirect endpoint must NOT be followed.
	var hitFinal atomic.Bool
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			hitFinal.Store(true)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/final", http.StatusFound)
	}))
	defer redirSrv.Close()

	redirSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: redirSrv.URL + "/redir",
	})
	doneRedir := waitForSSEDone(t, stack.httpSrv.URL, redirSnap.TaskID)
	resRedir := doneRedir.Results[rec.ID]
	if resRedir == nil || resRedir.Status != model.StatusCompleted || resRedir.HTTP == nil {
		t.Fatalf("unexpected 302 HTTP result: %+v", resRedir)
	}
	if resRedir.HTTP.StatusCode != http.StatusFound || resRedir.HTTP.RedirectCount != 0 || resRedir.HTTP.FinalURL != redirSrv.URL+"/redir" {
		t.Fatalf("expected unfollowed 302 with redirect_count=0, got %+v", resRedir.HTTP)
	}
	if hitFinal.Load() {
		t.Fatal("redirect target /final was unexpectedly hit by agent")
	}

	// 2. Untrusted/self-signed TLS server must fail TLS verification.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()

	tlsSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeHTTP,
		Target: tlsSrv.URL,
	})
	doneTLS := waitForSSEDone(t, stack.httpSrv.URL, tlsSnap.TaskID)
	resTLS := doneTLS.Results[rec.ID]
	if resTLS == nil || resTLS.Status != model.StatusError || resTLS.HTTP != nil || resTLS.ErrorMessage == "" {
		t.Fatalf("expected TLS verification failure StatusError, got %+v", resTLS)
	}
}

func TestOrchestratorSnapshotDeepCopyAndCancelTerminalGuard(t *testing.T) {
	stack := startTestStack(t, 20)
	// Register an online node in DB/Hub WITHOUT starting an agent so we control exact NATS events deterministically.
	id := uuid.New()
	creds, err := stack.authMgr.IssueAgentCreds(id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = stack.store.CreateNode(context.Background(), &store.NodeRecord{
		ID:             id,
		Name:           "并发快照测试节点",
		Region:         "香港",
		Group:          "DN11-BGP",
		ASN:            4211110999,
		MaxConcurrency: 4,
		Creds:          creds,
		Enabled:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hbPayload, _ := json.Marshal(model.AgentHeartbeat{
		NodeID:          id,
		Capabilities:    []model.ProbeType{model.ProbePing, model.ProbeTraceroute, model.ProbeTcping},
		MaxConcurrency:  4,
		Version:         "1.0.0",
		TimestampUnixMs: time.Now().UnixMilli(),
	})
	if err := stack.broker.Conn().Publish("agent.hb."+id.String(), hbPayload); err != nil {
		t.Fatal(err)
	}
	_ = stack.broker.Conn().Flush()
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	// (a) Deep-copy snapshot isolation under concurrent GetTask / HTTP GET / json.Marshal during multi-hop progress updates.
	snapInit := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbeTraceroute,
		Target: "172.16.10.1",
	})
	publishHop := func(hopNum uint32, ip string) {
		_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
			EventType: "progress",
			TaskID:    snapInit.TaskID,
			NodeID:    id,
			Type:      model.ProbeTraceroute,
			Status:    model.StatusRunning,
			Progress: &model.ProgressPayload{
				TracerouteHop: &model.TracerouteHop{
					Hop:      hopNum,
					IP:       ip,
					RTTsMs:   []float64{float64(hopNum)},
					AvgRTTMs: float64(hopNum),
				},
			},
		})
	}
	publishHop(1, "172.16.1.1")

	var snap1 *model.TaskSnapshot
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s, ok := stack.orch.GetTask(snapInit.TaskID)
		if ok && s.Results[id] != nil && s.Results[id].Traceroute != nil && len(s.Results[id].Traceroute.Hops) == 1 {
			snap1 = s
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if snap1 == nil {
		t.Fatal("timed out waiting for initial hop=1 snapshot")
	}

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					if s, ok := stack.orch.GetTask(snapInit.TaskID); ok {
						_, _ = json.Marshal(s)
					}
					resp, err := http.Get(stack.httpSrv.URL + "/api/v1/tasks/" + snapInit.TaskID)
					if err == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
					}
				}
			}
		}()
	}

	for hop := uint32(2); hop <= 11; hop++ {
		publishHop(hop, fmt.Sprintf("172.16.1.%d", hop))
		time.Sleep(5 * time.Millisecond)
	}
	deadlineHops := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadlineHops) {
		s, _ := stack.orch.GetTask(snapInit.TaskID)
		if s != nil && s.Results[id] != nil && s.Results[id].Traceroute != nil && len(s.Results[id].Traceroute.Hops) == 11 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	close(stopReaders)
	wg.Wait()

	// Verify snap1 was completely isolated from subsequent progress mutations.
	if len(snap1.Results[id].Traceroute.Hops) != 1 || snap1.Results[id].Traceroute.Hops[0].Hop != 1 || len(snap1.Results[id].Traceroute.Hops[0].RTTsMs) != 1 {
		t.Fatalf("snap1 was mutated by subsequent progress events: %+v", snap1.Results[id].Traceroute)
	}
	snapFinal, _ := stack.orch.GetTask(snapInit.TaskID)
	if snapFinal == nil || snapFinal.Results[id].Traceroute == nil || len(snapFinal.Results[id].Traceroute.Hops) != 11 {
		t.Fatalf("expected 11 hops in final snapshot, got %+v", snapFinal)
	}

	// (b) CancelTask followed by late agent "completed" result must preserve StatusCancelled (terminal-state guard),
	//     and CancelTask must still publish cancel events even if the caller's request ctx is immediately cancelled.
	cancelCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq() // Simulate HTTP client disconnecting immediately as CancelTask runs.
	if _, err := stack.orch.CancelTask(cancelCtx, snapInit.TaskID); err != nil {
		t.Fatalf("CancelTask with cancelled caller ctx failed: %v", err)
	}
	doneCancel := waitForSSEDone(t, stack.httpSrv.URL, snapInit.TaskID)
	if !doneCancel.Cancelled || doneCancel.Results[id].Status != model.StatusCancelled {
		t.Fatalf("expected StatusCancelled after CancelTask, got %+v", doneCancel.Results[id])
	}

	// Publish a late agent "completed" result for the already-cancelled task.
	_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
		EventType: "result",
		TaskID:    snapInit.TaskID,
		NodeID:    id,
		Type:      model.ProbeTraceroute,
		Status:    model.StatusCompleted,
		Result: &model.NodeTaskResult{
			TaskID:     snapInit.TaskID,
			NodeID:     id,
			Type:       model.ProbeTraceroute,
			Status:     model.StatusCompleted,
			ResolvedIP: "172.16.10.1",
		},
	})
	time.Sleep(120 * time.Millisecond)
	afterLate, _ := stack.orch.GetTask(snapInit.TaskID)
	if afterLate.Results[id].Status != model.StatusCancelled {
		t.Fatalf("late result overwrote terminal StatusCancelled: got %s", afterLate.Results[id].Status)
	}

	// (c) CancelTask on an already-completed task must NOT set Cancelled=true.
	snapDoneTask := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbePing,
		Target: "172.16.10.1",
	})
	_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
		EventType: "result",
		TaskID:    snapDoneTask.TaskID,
		NodeID:    id,
		Type:      model.ProbePing,
		Status:    model.StatusCompleted,
		Result: &model.NodeTaskResult{
			TaskID: snapDoneTask.TaskID,
			NodeID: id,
			Type:   model.ProbePing,
			Status: model.StatusCompleted,
			Ping:   &model.PingResult{Sent: 1, Received: 1, Packets: []model.PingPacket{{Seq: 1, RTTMs: 1.0}}},
		},
	})
	doneSnap := waitForSSEDone(t, stack.httpSrv.URL, snapDoneTask.TaskID)
	if doneSnap.Cancelled || doneSnap.Results[id].Status != model.StatusCompleted {
		t.Fatalf("expected completed non-cancelled task, got %+v", doneSnap)
	}
	afterCancelDone, err := stack.orch.CancelTask(context.Background(), snapDoneTask.TaskID)
	if err != nil {
		t.Fatalf("CancelTask on completed task failed: %v", err)
	}
	if afterCancelDone.Cancelled || afterCancelDone.Results[id].Status != model.StatusCompleted {
		t.Fatalf("CancelTask must not set Cancelled=true on completed task, got %+v", afterCancelDone)
	}

	// (d) Concurrent CancelTask vs StatusCompleted race across 30 iterations must never yield Cancelled=true when all nodes completed.
	for iter := 0; iter < 30; iter++ {
		raceSnap := createTaskHTTP(t, stack.httpSrv.URL, model.CreateTaskRequest{
			Type:   model.ProbeTcping,
			Target: "172.16.10.1",
			Params: model.ProbeParams{Tcping: &model.TcpingParams{Port: 80}},
		})
		var raceWG sync.WaitGroup
		raceWG.Add(2)
		go func() {
			defer raceWG.Done()
			_ = stack.broker.PublishResult(context.Background(), &model.TaskEvent{
				EventType: "result",
				TaskID:    raceSnap.TaskID,
				NodeID:    id,
				Type:      model.ProbeTcping,
				Status:    model.StatusCompleted,
				Result: &model.NodeTaskResult{
					TaskID: raceSnap.TaskID,
					NodeID: id,
					Type:   model.ProbeTcping,
					Status: model.StatusCompleted,
				},
			})
		}()
		go func() {
			defer raceWG.Done()
			if iter%2 == 0 {
				time.Sleep(time.Millisecond)
			}
			_, _ = stack.orch.CancelTask(context.Background(), raceSnap.TaskID)
		}()
		raceWG.Wait()
		raceDone := waitForSSEDone(t, stack.httpSrv.URL, raceSnap.TaskID)
		nodeStatus := raceDone.Results[id].Status
		if nodeStatus == model.StatusCompleted && raceDone.Cancelled {
			t.Fatalf("iter=%d: terminal race produced Cancelled=true while node status=%s", iter, nodeStatus)
		}
		if nodeStatus == model.StatusCancelled && !raceDone.Cancelled {
			t.Fatalf("iter=%d: node status=%s but Cancelled=false", iter, nodeStatus)
		}
	}
}

func TestHTTPHandlerRateLimit429Integration(t *testing.T) {
	stack := startTestStack(t, 20)
	registerDBNodeAndStartAgent(t, stack, "限流测试节点", "华东", "DN11-BGP", 4211110111, 4)
	waitForOnlineNodes(t, stack.httpSrv.URL, 1)

	lim := server.NewIPRateLimiter(6, 1)
	rlSrv := httptest.NewServer(server.NewHTTPHandler(stack.cfg, stack.hub, stack.orch, stack.store, lim, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer rlSrv.Close()

	// 1st valid POST consumes burst=1 -> 201 Created.
	snap := createTaskHTTP(t, rlSrv.URL, model.CreateTaskRequest{
		Type:   model.ProbePing,
		Target: "127.0.0.1",
	})
	if snap.TaskID == "" {
		t.Fatal("expected valid task ID on 1st POST")
	}

	// 2nd POST immediately exceeds rate limit -> 429 JSON {"error": ...}.
	raw, _ := json.Marshal(model.CreateTaskRequest{Type: model.ProbePing, Target: "127.0.0.1"})
	resp429, err := http.Post(rlSrv.URL+"/api/v1/tasks", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	body429, _ := io.ReadAll(resp429.Body)
	_ = resp429.Body.Close()
	if resp429.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 2nd POST, got %d body=%s", resp429.StatusCode, body429)
	}
	var errObj map[string]any
	if err := json.Unmarshal(body429, &errObj); err != nil || strings.TrimSpace(fmt.Sprint(errObj["error"])) == "" {
		t.Fatalf("expected JSON {error: ...} on 429, got %s", body429)
	}

	// GET /api/v1/meta and GET /api/v1/nodes remain 200.
	for _, path := range []string{"/api/v1/meta", "/api/v1/nodes"} {
		r, err := http.Get(rlSrv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s during 429 returned %d, want 200", path, r.StatusCode)
		}
	}
}
