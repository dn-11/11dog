package e2e_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nkeys"
)

const defaultAdminToken = "e2e-admin-secret"

var (
	builtBinDir string
	serverBin   string
	agentBin    string

	sharedMu      sync.Mutex
	sharedOne     *e2eHarness
	sharedTwo     *e2eHarness
	sharedTempDir []string
)

func shutdownSharedHarnesses() {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	for _, h := range []*e2eHarness{sharedOne, sharedTwo} {
		if h == nil {
			continue
		}
		for _, a := range h.agents {
			a.Stop()
		}
		if h.serverCmd != nil && h.serverCmd.Process != nil {
			_ = h.serverCmd.Process.Kill()
			_, _ = h.serverCmd.Process.Wait()
		}
		if h.natsSrv != nil {
			h.natsSrv.Shutdown()
		}
	}
	sharedOne = nil
	sharedTwo = nil
	for _, d := range sharedTempDir {
		_ = os.RemoveAll(d)
	}
	sharedTempDir = nil
}

func TestMain(m *testing.M) {
	if os.Getenv("DOG_E2E_BASE_URL") == "" {
		serverBin = strings.TrimSpace(os.Getenv("DOG_E2E_SERVER_BIN"))
		agentBin = strings.TrimSpace(os.Getenv("DOG_E2E_AGENT_BIN"))
		if serverBin == "" || agentBin == "" {
			tmpDir, err := os.MkdirTemp("", "11dog-e2e-bins-*")
			if err != nil {
				fmt.Fprintf(os.Stderr, "create temp bin dir: %v\n", err)
				os.Exit(1)
			}
			builtBinDir = tmpDir
			ext := ""
			if runtime.GOOS == "windows" {
				ext = ".exe"
			}
			repoRoot, err := findRepoRoot()
			if err != nil {
				fmt.Fprintf(os.Stderr, "find repo root: %v\n", err)
				_ = os.RemoveAll(tmpDir)
				os.Exit(1)
			}
			if serverBin == "" {
				serverBin = filepath.Join(tmpDir, "11dog-server"+ext)
				if err := buildBinary(repoRoot, "./cmd/server", serverBin); err != nil {
					fmt.Fprintf(os.Stderr, "build cmd/server: %v\n", err)
					_ = os.RemoveAll(tmpDir)
					os.Exit(1)
				}
			}
			if agentBin == "" {
				agentBin = filepath.Join(tmpDir, "11dog-agent"+ext)
				if err := buildBinary(repoRoot, "./cmd/agent", agentBin); err != nil {
					fmt.Fprintf(os.Stderr, "build cmd/agent: %v\n", err)
					_ = os.RemoveAll(tmpDir)
					os.Exit(1)
				}
			}
		}
	}

	code := m.Run()
	shutdownSharedHarnesses()
	if builtBinDir != "" {
		_ = os.RemoveAll(builtBinDir)
	}
	os.Exit(code)
}

func findRepoRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", wd)
		}
		dir = parent
	}
}

func buildBinary(repoRoot, pkg, outPath string) error {
	cmd := exec.Command("go", "build", "-o", outPath, pkg)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w\n%s", err, string(out))
	}
	return nil
}

// --- Opaque-box public API wire structs (no internal/* imports) ---

type publicNode struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Region       string   `json:"region"`
	Group        string   `json:"group"`
	ASN          uint32   `json:"asn"`
	Capabilities []string `json:"capabilities"`
	Status       string   `json:"status"`
}

type adminNodeCreated struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
	Creds string `json:"creds"`
}

type pingPacket struct {
	Seq     uint32  `json:"seq"`
	RTTMs   float64 `json:"rtt_ms"`
	TTL     uint32  `json:"ttl"`
	Timeout bool    `json:"timeout"`
	ReplyIP string  `json:"reply_ip,omitempty"`
}

type pingResult struct {
	Sent        uint32       `json:"sent"`
	Received    uint32       `json:"received"`
	LossPercent float64      `json:"loss_percent"`
	MinRTTMs    float64      `json:"min_rtt_ms"`
	AvgRTTMs    float64      `json:"avg_rtt_ms"`
	MaxRTTMs    float64      `json:"max_rtt_ms"`
	MdevRTTMs   float64      `json:"mdev_rtt_ms"`
	TTL         uint32       `json:"ttl"`
	Packets     []pingPacket `json:"packets"`
}

type tcpingResult struct {
	Port        uint32    `json:"port"`
	Sent        uint32    `json:"sent"`
	Connected   uint32    `json:"connected"`
	LossPercent float64   `json:"loss_percent"`
	MinRTTMs    float64   `json:"min_rtt_ms"`
	AvgRTTMs    float64   `json:"avg_rtt_ms"`
	MaxRTTMs    float64   `json:"max_rtt_ms"`
	State       string    `json:"state"`
	RTTsMs      []float64 `json:"rtts_ms"`
}

type httpTiming struct {
	DNSMs      float64 `json:"dns_ms"`
	TCPMs      float64 `json:"tcp_ms"`
	TLSMs      float64 `json:"tls_ms"`
	TTFBMs     float64 `json:"ttfb_ms"`
	DownloadMs float64 `json:"download_ms"`
	TotalMs    float64 `json:"total_ms"`
}

type httpResult struct {
	StatusCode    int32       `json:"status_code"`
	StatusText    string      `json:"status_text"`
	FinalURL      string      `json:"final_url"`
	ContentLength uint64      `json:"content_length"`
	RedirectCount uint32      `json:"redirect_count"`
	TLSVersion    string      `json:"tls_version,omitempty"`
	TLSSubject    string      `json:"tls_subject,omitempty"`
	Timing        *httpTiming `json:"timing,omitempty"`
}

type tracerouteHop struct {
	Hop         uint32    `json:"hop"`
	IP          string    `json:"ip,omitempty"`
	Hostname    string    `json:"hostname,omitempty"`
	RTTsMs      []float64 `json:"rtts_ms"`
	AvgRTTMs    float64   `json:"avg_rtt_ms"`
	LossPercent float64   `json:"loss_percent"`
	Timeout     bool      `json:"timeout"`
}

type tracerouteResult struct {
	Reached bool            `json:"reached"`
	Hops    []tracerouteHop `json:"hops"`
}

type dnsRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	TTL   uint32 `json:"ttl"`
	Value string `json:"value"`
}

type dnsResult struct {
	ServerUsed  string      `json:"server_used"`
	QueryTimeMs float64     `json:"query_time_ms"`
	Rcode       string      `json:"rcode"`
	Records     []dnsRecord `json:"records"`
}

type nodeTaskResult struct {
	TaskID       string            `json:"task_id"`
	SubtaskID    string            `json:"subtask_id"`
	NodeID       string            `json:"node_id"`
	NodeName     string            `json:"node_name"`
	Region       string            `json:"region"`
	Group        string            `json:"group"`
	NodeASN      uint32            `json:"node_asn"`
	Type         string            `json:"type"`
	Status       string            `json:"status"`
	ErrorMessage string            `json:"error_message,omitempty"`
	ResolvedIP   string            `json:"resolved_ip,omitempty"`
	Ping         *pingResult       `json:"ping,omitempty"`
	Tcping       *tcpingResult     `json:"tcping,omitempty"`
	HTTP         *httpResult       `json:"http,omitempty"`
	Traceroute   *tracerouteResult `json:"traceroute,omitempty"`
	DNS          *dnsResult        `json:"dns,omitempty"`
}

type taskSnapshot struct {
	TaskID          string                     `json:"task_id"`
	Type            string                     `json:"type"`
	Target          string                     `json:"target"`
	Params          map[string]any             `json:"params"`
	CreatedUnixMs   int64                      `json:"created_unix_ms"`
	DeadlineUnixMs  int64                      `json:"deadline_unix_ms"`
	Cancelled       bool                       `json:"cancelled"`
	TotalNodes      int                        `json:"total_nodes"`
	CompletedNodes  int                        `json:"completed_nodes"`
	OverloadedNodes int                        `json:"overloaded_nodes"`
	Results         map[string]*nodeTaskResult `json:"results"`
}

type taskEvent struct {
	EventType string          `json:"event_type"`
	TaskID    string          `json:"task_id"`
	SubtaskID string          `json:"subtask_id,omitempty"`
	NodeID    string          `json:"node_id,omitempty"`
	Type      string          `json:"type,omitempty"`
	Status    string          `json:"status,omitempty"`
	Result    *nodeTaskResult `json:"result,omitempty"`
	Snapshot  *taskSnapshot   `json:"snapshot,omitempty"`
}

type sseFrame struct {
	Event string
	Data  string
}

// --- Harness & Subprocess Lifecycle ---

type nodeSpec struct {
	Name           string
	Region         string
	Group          string
	ASN            uint32
	MaxConcurrency uint32
}

type harnessOpts struct {
	SiteTitle      string
	NetworkName    string
	AdminToken     string
	RateLimitRPM   int
	RateLimitBurst int
	MaxTargetLen   int
	AllowedCIDRs   []string
	DeniedCIDRs    []string
	ExtraEnv       map[string]string
	Nodes          []nodeSpec
	Persistent     bool
}

func formatYAMLStringList(key string, items []string) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(key)
	b.WriteString(":\n")
	for _, item := range items {
		b.WriteString("    - ")
		b.WriteString(strconv.Quote(item))
		b.WriteByte('\n')
	}
	return b.String()
}

type runningAgent struct {
	ID   string
	Spec nodeSpec
	cmd  *exec.Cmd
	logs *bytes.Buffer
	mu   sync.Mutex
}

func (a *runningAgent) Stop() {
	if a == nil || a.cmd == nil || a.cmd.Process == nil {
		return
	}
	_ = a.cmd.Process.Kill()
	_, _ = a.cmd.Process.Wait()
	a.cmd = nil
}

type e2eHarness struct {
	t          *testing.T
	BaseURL    string
	AdminToken string
	NATSWSURL  string
	TempDir    string
	natsSrv    *natsserver.Server
	serverCmd  *exec.Cmd
	serverLogs *bytes.Buffer
	agents     []*runningAgent
	httpClient *http.Client
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free TCP port: %v", err)
	}
	port := lis.Addr().(*net.TCPAddr).Port
	_ = lis.Close()
	return port
}

func startInProcessNATS(t *testing.T, persistent bool) (*natsserver.Server, string, string, string) {
	t.Helper()
	opKP, err := nkeys.CreateOperator()
	if err != nil {
		t.Fatalf("create operator nkey: %v", err)
	}
	opPub, _ := opKP.PublicKey()

	sysKP, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatalf("create sys account: %v", err)
	}
	sysPub, _ := sysKP.PublicKey()
	sysClaims := jwt.NewAccountClaims(sysPub)
	sysClaims.Name = "SYS"
	sysJWT, err := sysClaims.Encode(opKP)
	if err != nil {
		t.Fatalf("encode sys jwt: %v", err)
	}

	opClaims := jwt.NewOperatorClaims(opPub)
	opClaims.Name = "11dog-e2e-op"
	opClaims.SystemAccount = sysPub
	opJWT, err := opClaims.Encode(opKP)
	if err != nil {
		t.Fatalf("encode op jwt: %v", err)
	}

	accKP, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatalf("create app account: %v", err)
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
		t.Fatalf("encode app jwt: %v", err)
	}

	clientPort := freeTCPPort(t)
	wsPort := freeTCPPort(t)
	var tmpDir string
	if persistent {
		tmpDir, err = os.MkdirTemp("", "11dog-e2e-nats-*")
		if err != nil {
			t.Fatalf("mkdir nats temp: %v", err)
		}
		sharedTempDir = append(sharedTempDir, tmpDir)
	} else {
		tmpDir = t.TempDir()
	}
	jsDir := filepath.Join(tmpDir, "jetstream")
	confPath := filepath.Join(tmpDir, "nats.conf")
	conf := fmt.Sprintf(`host: 127.0.0.1
port: %d
jetstream {
  store_dir: %s
}
websocket {
  host: 127.0.0.1
  port: %d
  no_tls: true
}
operator: %s
system_account: %s
resolver: MEMORY
resolver_preload: {
  %s: %s
  %s: %s
}
`, clientPort, strconv.Quote(jsDir), wsPort, opJWT, sysPub, sysPub, sysJWT, accPub, accJWT)

	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		t.Fatalf("write nats.conf: %v", err)
	}
	opts := &natsserver.Options{}
	if err := opts.ProcessConfigFile(confPath); err != nil {
		t.Fatalf("process nats.conf: %v", err)
	}
	ns, err := natsserver.NewServer(opts)
	if err != nil {
		t.Fatalf("create nats server: %v", err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("in-process nats server did not become ready")
	}
	if !persistent {
		t.Cleanup(func() {
			ns.Shutdown()
		})
	}
	return ns, "nats://127.0.0.1:" + strconv.Itoa(clientPort), "ws://127.0.0.1:" + strconv.Itoa(wsPort), string(accSeed)
}

func startHarness(t *testing.T, opts harnessOpts) *e2eHarness {
	t.Helper()

	if extURL := strings.TrimSpace(os.Getenv("DOG_E2E_BASE_URL")); extURL != "" &&
		opts.SiteTitle == "" && opts.NetworkName == "" && opts.RateLimitRPM == 0 &&
		len(opts.AllowedCIDRs) == 0 && len(opts.DeniedCIDRs) == 0 &&
		len(opts.ExtraEnv) == 0 && len(opts.Nodes) == 0 {
		tok := strings.TrimSpace(os.Getenv("DOG_E2E_ADMIN_TOKEN"))
		if tok == "" {
			tok = defaultAdminToken
		}
		return &e2eHarness{
			t:          t,
			BaseURL:    strings.TrimRight(extURL, "/"),
			AdminToken: tok,
			httpClient: &http.Client{Timeout: 20 * time.Second},
		}
	}

	if serverBin == "" || agentBin == "" {
		t.Fatal("compiled server/agent binaries not initialized (set DOG_E2E_SERVER_BIN/AGENT_BIN or unset DOG_E2E_BASE_URL)")
	}

	ns, natsURL, wsURL, accSeed := startInProcessNATS(t, opts.Persistent)
	var tmpDir string
	if opts.Persistent {
		var err error
		tmpDir, err = os.MkdirTemp("", "11dog-e2e-srv-*")
		if err != nil {
			t.Fatalf("mkdir srv temp: %v", err)
		}
		sharedTempDir = append(sharedTempDir, tmpDir)
	} else {
		tmpDir = t.TempDir()
	}
	httpPort := freeTCPPort(t)
	httpAddr := "127.0.0.1:" + strconv.Itoa(httpPort)
	baseURL := "http://" + httpAddr

	siteTitle := opts.SiteTitle
	if siteTitle == "" {
		siteTitle = "11DOG E2E"
	}
	networkName := opts.NetworkName
	if networkName == "" {
		networkName = "DN11"
	}
	adminToken := opts.AdminToken
	if adminToken == "" {
		adminToken = defaultAdminToken
	}
	rpm := opts.RateLimitRPM
	if rpm <= 0 {
		rpm = 6000
	}
	burst := opts.RateLimitBurst
	if burst <= 0 {
		burst = 500
	}
	maxTargetLen := opts.MaxTargetLen
	if maxTargetLen <= 0 {
		maxTargetLen = 512
	}

	limitsExtra := formatYAMLStringList("allowed_cidrs", opts.AllowedCIDRs) +
		formatYAMLStringList("denied_cidrs", opts.DeniedCIDRs)
	dbPath := filepath.Join(tmpDir, "e2e.db")
	cfgPath := filepath.Join(tmpDir, "server.yaml")
	cfgYAML := fmt.Sprintf(`http_listen_addr: %q
agent_bin_dir: %q
site_title: %q
network_name: %q
auth:
  admin_token: %q
db:
  driver: sqlite
  dsn: %q
nats:
  url: %q
  public_url: %q
  stream_name: "DOG_TASKS"
  max_queue_per_node: 32
  task_ttl_sec: 45
  account_seed: %q
limits:
  rate_limit_rpm: %d
  rate_limit_burst: %d
  max_target_len: %d
  task_history_ttl_sec: 600
%sdn11_registry:
  enabled: false
`, httpAddr, filepath.Join(tmpDir, "bin"), siteTitle, networkName, adminToken, dbPath, natsURL, wsURL, accSeed, rpm, burst, maxTargetLen, limitsExtra)

	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatalf("write server.yaml: %v", err)
	}

	cmd := exec.Command(serverBin, "-config", cfgPath)
	cmd.Dir = tmpDir
	env := append(os.Environ(),
		"DOG_HTTP_LISTEN="+httpAddr,
		"DOG_DB_DRIVER=sqlite",
		"DOG_DB_DSN="+dbPath,
		"DOG_DN11_REGISTRY_ENABLED=false",
		"DOG_NATS_URL="+natsURL,
		"DOG_PUBLIC_NATS_URL="+wsURL,
		"DOG_NATS_ACCOUNT_SEED="+accSeed,
		"DOG_ADMIN_TOKEN="+adminToken,
	)
	for k, v := range opts.ExtraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env

	h := &e2eHarness{
		t:          t,
		BaseURL:    baseURL,
		AdminToken: adminToken,
		NATSWSURL:  wsURL,
		TempDir:    tmpDir,
		natsSrv:    ns,
		serverCmd:  cmd,
		serverLogs: &bytes.Buffer{},
		httpClient: &http.Client{Timeout: 20 * time.Second},
	}
	cmd.Stdout = h.serverLogs
	cmd.Stderr = h.serverLogs

	if err := cmd.Start(); err != nil {
		t.Fatalf("start 11dog-server: %v", err)
	}
	if !opts.Persistent {
		t.Cleanup(func() {
			for _, a := range h.agents {
				a.Stop()
			}
			if h.serverCmd != nil && h.serverCmd.Process != nil {
				_ = h.serverCmd.Process.Kill()
				_, _ = h.serverCmd.Process.Wait()
			}
		})
	}

	h.waitReady()

	for _, spec := range opts.Nodes {
		h.startAgent(spec)
	}
	if len(opts.Nodes) > 0 {
		h.waitOnlineNodes(len(opts.Nodes))
	}

	return h
}

func (h *e2eHarness) withT(t *testing.T) *e2eHarness {
	cp := *h
	cp.t = t
	return &cp
}

func sharedTwoNode(t *testing.T) *e2eHarness {
	t.Helper()
	if os.Getenv("DOG_E2E_BASE_URL") != "" {
		return startHarness(t, harnessOpts{})
	}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if sharedTwo == nil {
		sharedTwo = startHarness(t, harnessOpts{
			Persistent: true,
			Nodes: []nodeSpec{
				{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
				{Name: "node-west", Region: "华南", Group: "DN11-IX", ASN: 4211110202, MaxConcurrency: 8},
			},
		})
	}
	return sharedTwo.withT(t)
}

func sharedOneNode(t *testing.T) *e2eHarness {
	t.Helper()
	if os.Getenv("DOG_E2E_BASE_URL") != "" {
		return startHarness(t, harnessOpts{})
	}
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if sharedOne == nil {
		sharedOne = startHarness(t, harnessOpts{
			Persistent: true,
			Nodes: []nodeSpec{
				{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
			},
		})
	}
	return sharedOne.withT(t)
}

func startTwoNodeHarness(t *testing.T) *e2eHarness {
	t.Helper()
	return startHarness(t, harnessOpts{
		Nodes: []nodeSpec{
			{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
			{Name: "node-west", Region: "华南", Group: "DN11-IX", ASN: 4211110202, MaxConcurrency: 8},
		},
	})
}

func startOneNodeHarness(t *testing.T) *e2eHarness {
	t.Helper()
	return startHarness(t, harnessOpts{
		Nodes: []nodeSpec{
			{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
		},
	})
}

func (h *e2eHarness) waitReady() {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := h.httpClient.Get(h.BaseURL + "/readyz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			lastErr = fmt.Errorf("readyz status %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Fatalf("server /readyz not ready in time (lastErr=%v)\nlogs:\n%s", lastErr, h.serverLogs.String())
}

func (h *e2eHarness) createAdminNode(spec nodeSpec) adminNodeCreated {
	h.t.Helper()
	if spec.MaxConcurrency == 0 {
		spec.MaxConcurrency = 8
	}
	payload := map[string]any{
		"name":            spec.Name,
		"region":          spec.Region,
		"group":           spec.Group,
		"asn":             spec.ASN,
		"max_concurrency": spec.MaxConcurrency,
	}
	body, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, h.BaseURL+"/api/v1/admin/nodes", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Token", h.AdminToken)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		h.t.Fatalf("POST /api/v1/admin/nodes: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		h.t.Fatalf("POST /api/v1/admin/nodes status=%d body=%s", resp.StatusCode, raw)
	}
	var out adminNodeCreated
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("decode admin node: %v", err)
	}
	return out
}

func (h *e2eHarness) startAgent(spec nodeSpec) *runningAgent {
	h.t.Helper()
	created := h.createAdminNode(spec)
	credsFile := filepath.Join(h.TempDir, "agent-"+created.ID+".creds")
	if err := os.WriteFile(credsFile, []byte(created.Creds), 0o600); err != nil {
		h.t.Fatalf("write creds file: %v", err)
	}
	pidFile := filepath.Join(h.TempDir, "agent-"+created.ID+".pid")

	var logBuf bytes.Buffer
	cmd := exec.Command(agentBin, "-nats", h.NATSWSURL, "-creds", credsFile, "-max-concurrency", strconv.Itoa(int(maxU32(spec.MaxConcurrency, 8))))
	cmd.Dir = h.TempDir
	cmd.Env = append(os.Environ(),
		"DOG_NATS_ADDR="+h.NATSWSURL,
		"DOG_NATS_CREDS_FILE="+credsFile,
		"DOG_PID_FILE="+pidFile,
	)
	cmd.Stdout = &logBuf
	cmd.Stderr = &logBuf
	if err := cmd.Start(); err != nil {
		h.t.Fatalf("start agent %s: %v", spec.Name, err)
	}
	ra := &runningAgent{ID: created.ID, Spec: spec, cmd: cmd, logs: &logBuf}
	h.agents = append(h.agents, ra)
	return ra
}

func maxU32(a, b uint32) uint32 {
	if a > 0 {
		return a
	}
	return b
}

func (h *e2eHarness) waitOnlineNodes(wantCount int) []publicNode {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last []publicNode
	for time.Now().Before(deadline) {
		resp, err := h.httpClient.Get(h.BaseURL + "/api/v1/nodes")
		if err == nil {
			var parsed struct {
				Nodes []publicNode `json:"nodes"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&parsed)
			_ = resp.Body.Close()
			last = parsed.Nodes
			if len(last) >= wantCount {
				return last
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %d online nodes (got=%d)\nserver logs:\n%s", wantCount, len(last), h.serverLogs.String())
	return nil
}

// --- HTTP & SSE Helpers ---

func (h *e2eHarness) getJSONRaw(path string) (int, []byte, map[string]any) {
	h.t.Helper()
	resp, err := h.httpClient.Get(h.BaseURL + path)
	if err != nil {
		h.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read %s body: %v", path, err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, raw, m
}

func (h *e2eHarness) postTaskRaw(body []byte) (int, []byte) {
	h.t.Helper()
	resp, err := h.httpClient.Post(h.BaseURL+"/api/v1/tasks", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("POST /api/v1/tasks: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func (h *e2eHarness) postTaskJSON(payload any) (int, []byte, *taskSnapshot) {
	h.t.Helper()
	rawReq, err := json.Marshal(payload)
	if err != nil {
		h.t.Fatalf("marshal task payload: %v", err)
	}
	status, rawResp := h.postTaskRaw(rawReq)
	var snap taskSnapshot
	if status == http.StatusCreated {
		if err := json.Unmarshal(rawResp, &snap); err != nil {
			h.t.Fatalf("unmarshal TaskSnapshot: %v (body=%s)", err, rawResp)
		}
		return status, rawResp, &snap
	}
	return status, rawResp, nil
}

func (h *e2eHarness) createTaskOK(payload any) taskSnapshot {
	h.t.Helper()
	status, raw, snap := h.postTaskJSON(payload)
	if status != http.StatusCreated || snap == nil {
		h.t.Fatalf("POST /api/v1/tasks status=%d body=%s, want 201", status, raw)
	}
	return *snap
}

func (h *e2eHarness) cancelTask(taskID string) (int, taskSnapshot) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.BaseURL+"/api/v1/tasks/"+taskID+"/cancel", nil)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		h.t.Fatalf("POST cancel %s: %v", taskID, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var snap taskSnapshot
	_ = json.Unmarshal(raw, &snap)
	return resp.StatusCode, snap
}

func (h *e2eHarness) streamSSEUntilDone(taskID string, timeout time.Duration) ([]sseFrame, taskSnapshot) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.BaseURL+"/api/v1/tasks/"+taskID+"/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("SSE connect %s: %v", taskID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		h.t.Fatalf("SSE status=%d body=%s", resp.StatusCode, b)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		h.t.Fatalf("SSE Content-Type=%q, want text/event-stream", ct)
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)

	var frames []sseFrame
	var curEvent string
	var curData []string

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if curEvent != "" || len(curData) > 0 {
				dataStr := strings.Join(curData, "\n")
				frames = append(frames, sseFrame{Event: curEvent, Data: dataStr})
				if curEvent == "done" {
					var snap taskSnapshot
					if err := json.Unmarshal([]byte(dataStr), &snap); err != nil {
						h.t.Fatalf("unmarshal SSE done snapshot: %v (data=%s)", err, dataStr)
					}
					return frames, snap
				}
			}
			curEvent = ""
			curData = nil
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event: ") {
			curEvent = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			curData = append(curData, strings.TrimPrefix(line, "data: "))
		}
	}
	if err := scanner.Err(); err != nil {
		h.t.Fatalf("SSE scanner error for %s: %v", taskID, err)
	}
	h.t.Fatalf("SSE stream %s ended without done event (frames=%d)", taskID, len(frames))
	return frames, taskSnapshot{}
}

// isNonElevatedWindowsICMPError checks whether a ping/traceroute failure is specifically
// the OS raw-socket permission failure on non-elevated Windows.
func isNonElevatedWindowsICMPError(res *nodeTaskResult) bool {
	if runtime.GOOS != "windows" || res == nil {
		return false
	}
	msg := strings.ToLower(res.ErrorMessage)
	return res.Status == "error" && (strings.Contains(msg, "icmp listen failed") || strings.Contains(msg, "cap_net_raw") || strings.Contains(msg, "access is denied") || strings.Contains(msg, "forbidden by its access permissions"))
}

// --- Deterministic Local Fixtures ---

type tcpFixtures struct {
	OpenPort   int
	ClosedPort int
	StallPort  int
}

func startTCPFixtures(t *testing.T) tcpFixtures {
	t.Helper()

	openLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen open tcp: %v", err)
	}
	t.Cleanup(func() { _ = openLis.Close() })
	go func() {
		for {
			c, err := openLis.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	closedLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed tcp: %v", err)
	}
	closedPort := closedLis.Addr().(*net.TCPAddr).Port
	_ = closedLis.Close()

	stallLis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen stall tcp: %v", err)
	}
	var held []net.Conn
	var heldMu sync.Mutex
	t.Cleanup(func() {
		_ = stallLis.Close()
		heldMu.Lock()
		for _, c := range held {
			_ = c.Close()
		}
		heldMu.Unlock()
	})
	go func() {
		for {
			c, err := stallLis.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
		}
	}()

	return tcpFixtures{
		OpenPort:   openLis.Addr().(*net.TCPAddr).Port,
		ClosedPort: closedPort,
		StallPort:  stallLis.Addr().(*net.TCPAddr).Port,
	}
}

type httpFixture struct {
	Server    *httptest.Server
	DestHits  atomic.Int64
	CountHits atomic.Int64
	Hop2Hits  atomic.Int64
	FinalHits atomic.Int64
}

func startHTTPFixture(t *testing.T) *httpFixture {
	t.Helper()
	f := &httpFixture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/err500", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("err500"))
	})
	mux.HandleFunc("/count", func(w http.ResponseWriter, _ *http.Request) {
		f.CountHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("counted"))
	})
	mux.HandleFunc("/dest", func(w http.ResponseWriter, _ *http.Request) {
		f.DestHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("destination"))
	})
	mux.HandleFunc("/r301", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dest", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/r302", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dest", http.StatusFound)
	})
	mux.HandleFunc("/r303", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dest", http.StatusSeeOther)
	})
	mux.HandleFunc("/r303-ext", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://other.invalid/")
		w.WriteHeader(http.StatusSeeOther)
	})
	mux.HandleFunc("/r307", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dest", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/r308", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dest", http.StatusPermanentRedirect)
	})
	mux.HandleFunc("/hop1", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop2", http.StatusFound)
	})
	mux.HandleFunc("/hop2", func(w http.ResponseWriter, r *http.Request) {
		f.Hop2Hits.Add(1)
		http.Redirect(w, r, "/final", http.StatusFound)
	})
	mux.HandleFunc("/final", func(w http.ResponseWriter, _ *http.Request) {
		f.FinalHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("final"))
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Server.Close)
	return f
}

type tlsFixtures struct {
	SelfSignedURL  string
	SelfSignedHits *atomic.Int64
	ExpiredURL     string
	WrongSANURL    string
}

func makeCustomCert(t *testing.T, notBefore, notAfter time.Time, dnsNames []string, ips []net.IP) tls.Certificate {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "11dog-e2e-tls"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create x509 cert: %v", err)
	}
	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
}

func startTLSFixtures(t *testing.T) tlsFixtures {
	t.Helper()

	selfHits := &atomic.Int64{}
	selfMux := http.NewServeMux()
	selfMux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) {
		selfHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("tls-ok"))
	})
	selfMux.HandleFunc("/r302", func(w http.ResponseWriter, r *http.Request) {
		selfHits.Add(1)
		http.Redirect(w, r, "/ok", http.StatusFound)
	})
	selfSrv := httptest.NewTLSServer(selfMux)
	t.Cleanup(selfSrv.Close)

	now := time.Now()
	expCert := makeCustomCert(t, now.Add(-48*time.Hour), now.Add(-24*time.Hour), []string{"127.0.0.1"}, []net.IP{net.ParseIP("127.0.0.1")})
	expSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	expSrv.TLS = &tls.Config{Certificates: []tls.Certificate{expCert}}
	expSrv.StartTLS()
	t.Cleanup(expSrv.Close)

	wrongCert := makeCustomCert(t, now.Add(-time.Hour), now.Add(24*time.Hour), []string{"wrong-host.dn11"}, nil)
	wrongSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	wrongSrv.TLS = &tls.Config{Certificates: []tls.Certificate{wrongCert}}
	wrongSrv.StartTLS()
	t.Cleanup(wrongSrv.Close)

	// Unused import guard when uuid is referenced by other files in package e2e_test.
	_ = uuid.Nil

	return tlsFixtures{
		SelfSignedURL:  selfSrv.URL,
		SelfSignedHits: selfHits,
		ExpiredURL:     expSrv.URL,
		WrongSANURL:    wrongSrv.URL,
	}
}
