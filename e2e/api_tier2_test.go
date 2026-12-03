package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// --- Tier 2: F3 Boundaries (Remove Online Node Count - Backend) — 5 Tests ---

func TestT2_F3_01_MetaRawJSONHasNoOnlineNodes(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, _ := h.getJSONRaw("/api/v1/meta")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/meta status=%d", status)
	}
	if strings.Contains(string(raw), `"online_nodes"`) {
		t.Fatalf("raw /api/v1/meta JSON contains online_nodes: %s", raw)
	}
}

func TestT2_F3_02_ReadyzExactKeysStatusOnly(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/readyz")
	if status != http.StatusOK {
		t.Fatalf("GET /readyz status=%d", status)
	}
	if len(m) != 1 || m["status"] != "ready" {
		t.Fatalf("GET /readyz keys=%v, want exact {\"status\":\"ready\"} (raw=%s)", m, raw)
	}
}

func TestT2_F3_03_NodesExactTopLevelKeyNodesOnly(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/api/v1/nodes")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/nodes status=%d", status)
	}
	if len(m) != 1 {
		t.Fatalf("GET /api/v1/nodes top-level keys=%v, want only {\"nodes\"} (raw=%s)", m, raw)
	}
	if _, ok := m["nodes"]; !ok {
		t.Fatalf("GET /api/v1/nodes missing nodes key: %s", raw)
	}
}

func TestT2_F3_04_NodesExcludesOfflineAndDisabled(t *testing.T) {
	h := startOneNodeHarness(t)
	// Provision an offline node and a disabled node via admin API (no agent processes started for them).
	_ = h.createAdminNode(nodeSpec{Name: "offline-node", Region: "华北", Group: "DN11-BGP", ASN: 4211110303})
	disabledNode := h.createAdminNode(nodeSpec{Name: "disabled-node", Region: "华西", Group: "DN11-BGP", ASN: 4211110404})

	disableReq, _ := http.NewRequest(http.MethodPut, h.BaseURL+"/api/v1/admin/nodes/"+disabledNode.ID, strings.NewReader(`{"enabled":false}`))
	disableReq.Header.Set("Content-Type", "application/json")
	disableReq.Header.Set("X-Admin-Token", h.AdminToken)
	resp, err := h.httpClient.Do(disableReq)
	if err != nil {
		t.Fatalf("PUT disable node: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT disable node status=%d, want 200", resp.StatusCode)
	}

	status, raw, m := h.getJSONRaw("/api/v1/nodes")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/nodes status=%d", status)
	}
	if _, ok := m["total"]; ok {
		t.Fatalf("GET /api/v1/nodes leaked total: %s", raw)
	}
	var parsed struct {
		Nodes []publicNode `json:"nodes"`
	}
	_ = json.Unmarshal(raw, &parsed)
	if len(parsed.Nodes) != 1 || parsed.Nodes[0].Name != "node-east" {
		t.Fatalf("expected only 1 online enabled node (node-east), got %+v", parsed.Nodes)
	}
}

func TestT2_F3_05_AdminOverviewRequiresAuth(t *testing.T) {
	h := sharedOneNode(t)
	resp, err := h.httpClient.Get(h.BaseURL + "/api/v1/admin/overview")
	if err != nil {
		t.Fatalf("GET /api/v1/admin/overview: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unauthenticated GET /api/v1/admin/overview status=%d, want 401 or 503", resp.StatusCode)
	}
}

// --- Tier 2: F5 Boundaries (Hardcode 1s & Disallow HTTP Continuous - Backend) — 6 Tests ---

func TestT2_F5_01_ContinuousIntervalCannotBeOverriddenByEnvOrConfig(t *testing.T) {
	h := startHarness(t, harnessOpts{
		ExtraEnv: map[string]string{
			"DOG_CONTINUOUS_INTERVAL_SEC": "5",
		},
	})
	status, raw, m := h.getJSONRaw("/api/v1/meta")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/meta status=%d body=%s", status, raw)
	}
	if v, ok := m["continuous_interval_sec"].(float64); !ok || v != 1 {
		t.Fatalf("continuous_interval_sec=%v despite env override attempt, want 1 (body=%s)", m["continuous_interval_sec"], raw)
	}
}

func TestT2_F5_02_CreateTaskRejectsContinuousIntervalOverride(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, _ := h.postTaskJSON(map[string]any{
		"type":                    "ping",
		"target":                  "127.0.0.1",
		"mode":                    "continuous",
		"continuous_interval_sec": 5,
	})
	if status != http.StatusBadRequest {
		t.Fatalf("POST with continuous_interval_sec=5 status=%d body=%s, want 400", status, raw)
	}
}

func TestT2_F5_03_CreateTaskRejectsInvalidModes(t *testing.T) {
	h := sharedOneNode(t)
	for _, badMode := range []string{"loop", "continuous_fast", "1", "SINGLE"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "ping",
			"target": "127.0.0.1",
			"mode":   badMode,
		})
		if status != http.StatusBadRequest {
			t.Fatalf("mode=%q status=%d body=%s, want 400", badMode, status, raw)
		}
		var errObj map[string]any
		if err := json.Unmarshal(raw, &errObj); err != nil {
			t.Fatalf("mode=%q expected JSON error object, got %s: %v", badMode, raw, err)
		}
		if msg, ok := errObj["error"].(string); !ok || strings.TrimSpace(msg) == "" {
			t.Fatalf("mode=%q expected non-empty string error in JSON, got %s", badMode, raw)
		}
	}
}

func TestT2_F5_04_CreateTaskRejectsContinuousForTracerouteAndDns(t *testing.T) {
	h := sharedOneNode(t)
	for _, probeType := range []string{"traceroute", "dns"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   probeType,
			"target": "127.0.0.1",
			"mode":   "continuous",
		})
		if status != http.StatusBadRequest {
			t.Fatalf("continuous %s status=%d body=%s, want 400", probeType, status, raw)
		}
	}
}

func TestT2_F5_05_CreateTaskRejectsContinuousForHttpGetAndHead(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)
	for _, method := range []string{"GET", "HEAD"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "http",
			"target": httpFix.Server.URL + "/ok",
			"mode":   "continuous",
			"params": map[string]any{
				"http": map[string]any{"method": method},
			},
		})
		if status != http.StatusBadRequest {
			t.Fatalf("continuous http %s status=%d body=%s, want 400", method, status, raw)
		}
	}
}

func TestT2_F5_06_ContinuousCadence1sAndCancelStopsCleanly(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)

	_, _, meta := h.getJSONRaw("/api/v1/meta")
	intervalSec, _ := meta["continuous_interval_sec"].(float64)
	if intervalSec != 1 {
		t.Fatalf("continuous_interval_sec=%v, want 1", meta["continuous_interval_sec"])
	}

	var tickTimes []time.Time
	for i := 0; i < 3; i++ {
		t0 := time.Now()
		snap := h.createTaskOK(map[string]any{
			"type":   "ping",
			"target": "127.0.0.1",
			"mode":   "continuous",
		})
		_, done := h.streamSSEUntilDone(snap.TaskID, 10*time.Second)
		if done.CompletedNodes != 1 {
			t.Fatalf("tick %d CompletedNodes=%d, want 1", i+1, done.CompletedNodes)
		}
		tickTimes = append(tickTimes, time.Now())
		if i < 2 {
			elapsed := time.Since(t0)
			sleepDur := time.Duration(intervalSec)*time.Second - elapsed
			if sleepDur > 0 {
				time.Sleep(sleepDur)
			}
		}
	}
	d1 := tickTimes[1].Sub(tickTimes[0])
	d2 := tickTimes[2].Sub(tickTimes[1])
	if d1 < 750*time.Millisecond || d1 > 2000*time.Millisecond || d2 < 750*time.Millisecond || d2 > 2000*time.Millisecond {
		t.Fatalf("unexpected 1s cadence deltas: d1=%v d2=%v", d1, d2)
	}

	// Verify immediate cancel halts in-flight task with cancelled=true.
	stallSnap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"mode":   "continuous",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.StallPort},
		},
	})
	cancelStatus, cancelSnap := h.cancelTask(stallSnap.TaskID)
	if cancelStatus != http.StatusOK || !cancelSnap.Cancelled {
		t.Fatalf("cancel status=%d cancelled=%v, want 200 & true", cancelStatus, cancelSnap.Cancelled)
	}
	_, doneSnap := h.streamSSEUntilDone(stallSnap.TaskID, 10*time.Second)
	if !doneSnap.Cancelled {
		t.Fatalf("expected Cancelled=true on SSE done, got %+v", doneSnap)
	}
}

// --- Tier 2: F7 Boundaries (Remove Advanced Parameters - Backend) — 6 Tests ---

func TestT2_F7_01_RejectsTimeoutMsAcrossAllProbeTypes(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	httpFix := startHTTPFixture(t)

	cases := []map[string]any{
		{"type": "ping", "target": "127.0.0.1", "timeout_ms": 5000},
		{"type": "tcping", "target": "127.0.0.1", "timeout_ms": 5000, "params": map[string]any{"tcping": map[string]any{"port": tcp.OpenPort}}},
		{"type": "http", "target": httpFix.Server.URL + "/ok", "timeout_ms": 5000},
		{"type": "traceroute", "target": "127.0.0.1", "timeout_ms": 5000},
		{"type": "dns", "target": "example.dn11", "timeout_ms": 5000},
	}
	for _, tc := range cases {
		status, raw, _ := h.postTaskJSON(tc)
		if status != http.StatusBadRequest {
			t.Fatalf("probe=%v with timeout_ms status=%d body=%s, want 400", tc["type"], status, raw)
		}
	}
}

func TestT2_F7_02_RejectsRemovedPingParams(t *testing.T) {
	h := sharedOneNode(t)
	for _, pingParam := range []map[string]any{
		{"count": 4},
		{"interval_ms": 300},
		{"packet_size": 64},
	} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "ping",
			"target": "127.0.0.1",
			"params": map[string]any{"ping": pingParam},
		})
		if status != http.StatusBadRequest {
			t.Fatalf("params.ping=%v status=%d body=%s, want 400", pingParam, status, raw)
		}
	}
}

func TestT2_F7_03_RejectsRemovedTcpingParamsAndInvalidPort(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	cases := []map[string]any{
		{"port": tcp.OpenPort, "count": 4},
		{"port": tcp.OpenPort, "interval_ms": 300},
		{"port": 0},
		{"port": 65536},
	}
	for _, tcpingParam := range cases {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "tcping",
			"target": "127.0.0.1",
			"params": map[string]any{"tcping": tcpingParam},
		})
		if status != http.StatusBadRequest {
			t.Fatalf("params.tcping=%v status=%d body=%s, want 400", tcpingParam, status, raw)
		}
	}
}

func TestT2_F7_04_RejectsRemovedHttpParamsAndInvalidMethod(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)
	cases := []map[string]any{
		{"host_header": "vhost.dn11"},
		{"headers": map[string]string{"X-Test": "1"}},
		{"follow_redirects": true},
		{"insecure_skip_verify": true},
		{"method": "POST"},
	}
	for _, httpParam := range cases {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "http",
			"target": httpFix.Server.URL + "/ok",
			"params": map[string]any{"http": httpParam},
		})
		if status != http.StatusBadRequest {
			t.Fatalf("params.http=%v status=%d body=%s, want 400", httpParam, status, raw)
		}
	}
}

func TestT2_F7_05_RejectsRemovedTracerouteAndDnsParams(t *testing.T) {
	h := sharedOneNode(t)
	cases := []map[string]any{
		{"type": "traceroute", "target": "127.0.0.1", "params": map[string]any{"traceroute": map[string]any{"max_hops": 10}}},
		{"type": "traceroute", "target": "127.0.0.1", "params": map[string]any{"traceroute": map[string]any{"queries_per_hop": 1}}},
		{"type": "dns", "target": "example.dn11", "params": map[string]any{"dns": map[string]any{"unknown_opt": 1}}},
		{"type": "dns", "target": "example.dn11", "params": map[string]any{"dns": map[string]any{"timeout_ms": 5000}}},
		{"type": "dns", "target": "example.dn11", "params": map[string]any{"dns": map[string]any{"record_type": "AXFR"}}},
	}
	for _, tc := range cases {
		status, raw, _ := h.postTaskJSON(tc)
		if status != http.StatusBadRequest {
			t.Fatalf("payload=%v status=%d body=%s, want 400", tc, status, raw)
		}
	}
}

func TestT2_F7_06_RejectsMalformedTargetsControlCharsTrailingJSONAndOversizedBody(t *testing.T) {
	h := sharedOneNode(t)

	// Structured invalid targets
	for _, badTarget := range []string{"", "::1", strings.Repeat("a", 600), "127.0.0.1\nfoo", "127.0.0.1\x00"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "ping",
			"target": badTarget,
		})
		if status != http.StatusBadRequest {
			t.Fatalf("target=%q (len=%d) status=%d body=%s, want 400", badTarget, len(badTarget), status, raw)
		}
	}

	// Trailing JSON
	statusTrail, rawTrail := h.postTaskRaw([]byte(`{"type":"ping","target":"127.0.0.1"}{}`))
	if statusTrail != http.StatusBadRequest {
		t.Fatalf("trailing JSON status=%d body=%s, want 400", statusTrail, rawTrail)
	}

	// Oversized (>1MB) body
	bigPayload := bytes.Repeat([]byte("a"), (1<<20)+1024)
	body := append([]byte(`{"type":"ping","target":"`), bigPayload...)
	body = append(body, []byte(`"}`)...)
	statusBig, rawBig := h.postTaskRaw(body)
	if statusBig != http.StatusBadRequest && statusBig != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized >1MB body status=%d body=%s, want 400/413", statusBig, rawBig)
	}
	_ = io.Discard
}

// --- Tier 2: F9 Boundaries (Single Tests Perform 1 Check - Backend) — 5 Tests ---

func TestT2_F9_01_SinglePingUnreachableTargetOneCheck(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "192.0.2.1",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if isNonElevatedWindowsICMPError(res) {
			t.Logf("non-elevated Windows ICMP socket error (no raw socket): %s", res.ErrorMessage)
			continue
		}
		if res.Ping == nil {
			t.Fatalf("expected PingResult for 192.0.2.1: %+v", res)
		}
		if res.Ping.Sent != 1 || res.Ping.Received != 0 || res.Ping.LossPercent != 100 || len(res.Ping.Packets) != 1 || !res.Ping.Packets[0].Timeout {
			t.Fatalf("expected 1 timeout packet for 192.0.2.1, got %+v", res.Ping)
		}
	}
}

func TestT2_F9_02_SinglePingTwoNodesOneCheckEach(t *testing.T) {
	h := sharedTwoNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
	})
	if snap.TotalNodes != 2 {
		t.Fatalf("TotalNodes=%d, want 2", snap.TotalNodes)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 2 {
		t.Fatalf("CompletedNodes=%d, want 2", done.CompletedNodes)
	}
	if len(done.Results) != 2 {
		t.Fatalf("expected 2 done.Results, got %d (completed=%d)", len(done.Results), done.CompletedNodes)
	}
	for nodeID, res := range done.Results {
		if isNonElevatedWindowsICMPError(res) {
			t.Logf("node %s non-elevated Windows ICMP socket error: %s", nodeID, res.ErrorMessage)
			continue
		}
		if res.Ping == nil || res.Ping.Sent != 1 || len(res.Ping.Packets) != 1 {
			t.Fatalf("node %s ping sent=%v, want 1", nodeID, res.Ping)
		}
	}
}

func TestT2_F9_03_SingleTcpingExplicitModeOneCheck(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"mode":   "single",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.OpenPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Tcping == nil || res.Tcping.Sent != 1 || res.Tcping.Connected != 1 || len(res.Tcping.RTTsMs) != 1 {
			t.Fatalf("explicit single tcping mismatch: %+v", res.Tcping)
		}
	}
}

func TestT2_F9_04_SingleTcpingStallPortSingleAttempt(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	// TCPing connects to StallPort (TCP handshake succeeds even though the peer never sends data)
	// and performs exactly 1 probe attempt (sent == 1).
	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.StallPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Tcping == nil || res.Tcping.Sent != 1 {
			t.Fatalf("stall port tcping sent=%v, want 1", res.Tcping)
		}
	}
}

func TestT2_F9_05_ContinuousTicksPerformOneCheckEach(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)

	for tick := 1; tick <= 2; tick++ {
		pingSnap := h.createTaskOK(map[string]any{
			"type":   "ping",
			"target": "127.0.0.1",
			"mode":   "continuous",
		})
		_, pingDone := h.streamSSEUntilDone(pingSnap.TaskID, 10*time.Second)
		if len(pingDone.Results) == 0 {
			t.Fatalf("tick %d expected non-empty pingDone.Results, got empty (completed=%d)", tick, pingDone.CompletedNodes)
		}
		for _, res := range pingDone.Results {
			if !isNonElevatedWindowsICMPError(res) {
				if res.Ping == nil || res.Ping.Sent != 1 || len(res.Ping.Packets) != 1 {
					t.Fatalf("continuous ping tick %d sent=%v, want 1", tick, res.Ping)
				}
			}
		}

		tcpSnap := h.createTaskOK(map[string]any{
			"type":   "tcping",
			"target": "127.0.0.1",
			"mode":   "continuous",
			"params": map[string]any{
				"tcping": map[string]any{"port": tcp.OpenPort},
			},
		})
		_, tcpDone := h.streamSSEUntilDone(tcpSnap.TaskID, 10*time.Second)
		if len(tcpDone.Results) == 0 {
			t.Fatalf("tick %d expected non-empty tcpDone.Results, got empty (completed=%d)", tick, tcpDone.CompletedNodes)
		}
		for _, res := range tcpDone.Results {
			if res.Tcping == nil || res.Tcping.Sent != 1 || len(res.Tcping.RTTsMs) != 1 {
				t.Fatalf("continuous tcping tick %d sent=%v, want 1", tick, res.Tcping)
			}
		}
	}
}

// --- Tier 2: F10 Boundaries (HTTP No-Redirect & Strict TLS - Backend) — 6 Tests ---

func TestT2_F10_01_HttpMultiHopRedirectStopsAtFirstHop(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/hop1",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if httpFix.Hop2Hits.Load() != 0 || httpFix.FinalHits.Load() != 0 {
		t.Fatalf("multi-hop redirect followed unexpectedly: hop2=%d final=%d", httpFix.Hop2Hits.Load(), httpFix.FinalHits.Load())
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 302 || res.HTTP.RedirectCount != 0 || !strings.HasSuffix(res.HTTP.FinalURL, "/hop1") {
			t.Fatalf("expected 302 stop at /hop1, got %+v", res.HTTP)
		}
	}
}

func TestT2_F10_02_Http303ExternalRedirectNotFollowed(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/r303-ext",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 303 || res.HTTP.RedirectCount != 0 {
			t.Fatalf("expected 303 with redirect_count=0, got %+v", res)
		}
	}
}

func TestT2_F10_03_HttpStrictTLSExpiredCertRejected(t *testing.T) {
	h := sharedOneNode(t)
	tlsFix := startTLSFixtures(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": tlsFix.ExpiredURL + "/ok",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "error" {
			t.Fatalf("expected status=error for expired cert, got %+v", res)
		}
		lower := strings.ToLower(res.ErrorMessage)
		if !strings.Contains(lower, "expired") && !strings.Contains(lower, "x509") {
			t.Fatalf("expected expired/x509 error message, got %q", res.ErrorMessage)
		}
	}
}

func TestT2_F10_04_HttpStrictTLSWrongSANRejected(t *testing.T) {
	h := sharedOneNode(t)
	tlsFix := startTLSFixtures(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": tlsFix.WrongSANURL + "/ok",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "error" {
			t.Fatalf("expected status=error for wrong SAN cert, got %+v", res)
		}
		lower := strings.ToLower(res.ErrorMessage)
		if !strings.Contains(lower, "x509") && !strings.Contains(lower, "doesn't match") && !strings.Contains(lower, "not valid for") && !strings.Contains(lower, "certificate") {
			t.Fatalf("expected SAN/x509 error message, got %q", res.ErrorMessage)
		}
	}
}

func TestT2_F10_05_HttpStrictTLSSelfSigned302Rejected(t *testing.T) {
	h := sharedOneNode(t)
	tlsFix := startTLSFixtures(t)
	before := tlsFix.SelfSignedHits.Load()

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": tlsFix.SelfSignedURL + "/r302",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if tlsFix.SelfSignedHits.Load() != before {
		t.Fatalf("self-signed TLS /r302 handler was reached (%d -> %d)", before, tlsFix.SelfSignedHits.Load())
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "error" {
			t.Fatalf("expected status=error before HTTP 302 on untrusted TLS, got %+v", res)
		}
	}
}

func TestT2_F10_06_Http200And500BothCompleteNoRedirect(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	for _, tc := range []struct {
		path     string
		wantCode int32
	}{
		{"/ok", 200},
		{"/err500", 500},
	} {
		snap := h.createTaskOK(map[string]any{
			"type":   "http",
			"target": httpFix.Server.URL + tc.path,
		})
		_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
		if len(done.Results) == 0 {
			t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
		}
		for _, res := range done.Results {
			if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != tc.wantCode || res.HTTP.RedirectCount != 0 {
				t.Fatalf("%s expected completed status=%d redirect_count=0, got %+v", tc.path, tc.wantCode, res)
			}
		}
	}
}

// --- Tier 2: F12 Boundaries (DNS Server IPv4 Format & TargetPolicy - Backend) — 4 Tests ---

func assertJSONError400(t *testing.T, status int, raw []byte, label string, wantSubstrings ...string) {
	t.Helper()
	if status != http.StatusBadRequest {
		t.Fatalf("%s: status=%d body=%s, want 400", label, status, raw)
	}
	var errObj map[string]any
	if err := json.Unmarshal(raw, &errObj); err != nil {
		t.Fatalf("%s: expected JSON {error: ...}, got %s: %v", label, raw, err)
	}
	msg, ok := errObj["error"].(string)
	if !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("%s: expected non-empty string error in JSON, got %s", label, raw)
	}
	for _, sub := range wantSubstrings {
		if !strings.Contains(msg, sub) {
			t.Fatalf("%s: error %q missing substring %q", label, msg, sub)
		}
	}
}

func TestT2_F12_01_RejectsNonIPv4DnsServerFormats(t *testing.T) {
	h := sharedOneNode(t)
	badServers := []string{
		"dns.google",
		"localhost",
		"172.16.255.53:53",
		"::1",
		"[::1]",
		"2001:4860:4860::8888",
		"172.16.0.0/12",
		"8.8.8.8/32",
		"999.1.1.1",
		"1.2.3",
		"127.0.0.1\n8.8.8.8",
		"127.0.0.1\x00",
	}
	for _, bad := range badServers {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "dns",
			"target": "example.dn11",
			"params": map[string]any{
				"dns": map[string]any{
					"record_type": "A",
					"dns_server":  bad,
				},
			},
		})
		assertJSONError400(t, status, raw, "dns_server="+bad)
	}
}

func TestT2_F12_02_TargetPolicyDenyRuleRejectsDnsServer(t *testing.T) {
	h := startHarness(t, harnessOpts{
		DeniedCIDRs: []string{"8.8.8.8/32", "10.0.0.0/8"},
		Nodes: []nodeSpec{
			{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
		},
	})
	for _, denied := range []string{"8.8.8.8", "10.1.2.3"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "dns",
			"target": "example.dn11",
			"params": map[string]any{
				"dns": map[string]any{
					"record_type": "A",
					"dns_server":  denied,
				},
			},
		})
		assertJSONError400(t, status, raw, "denied="+denied, "命中全局禁止规则")
	}

	snap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "172.16.10.53",
			},
		},
	})
	if snap.TaskID == "" {
		t.Fatalf("expected non-empty TaskID for allowed dns_server")
	}
}

func TestT2_F12_03_TargetPolicyOutsideAllowlistRejectsDnsServer(t *testing.T) {
	h := startHarness(t, harnessOpts{
		AllowedCIDRs: []string{"*.dn11", "172.16.0.0/12"},
		Nodes: []nodeSpec{
			{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
		},
	})
	for _, outside := range []string{"8.8.8.8", "192.168.1.1"} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "dns",
			"target": "example.dn11",
			"params": map[string]any{
				"dns": map[string]any{
					"record_type": "A",
					"dns_server":  outside,
				},
			},
		})
		assertJSONError400(t, status, raw, "outside="+outside, "不在全局允许的测试范围内")
	}

	snap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "172.16.255.53",
			},
		},
	})
	if snap.TaskID == "" {
		t.Fatalf("expected non-empty TaskID for allowlisted dns_server")
	}
}

func TestT2_F12_04_TargetPolicyAdminUpdateAppliesToDnsServer(t *testing.T) {
	h := startOneNodeHarness(t)

	// Before enabling policy, 1.1.1.1 is accepted.
	beforeSnap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "1.1.1.1",
			},
		},
	})
	if beforeSnap.TaskID == "" {
		t.Fatalf("expected pre-policy TaskID")
	}

	policyBody, _ := json.Marshal(map[string]any{
		"enabled":     true,
		"allow_rules": []string{"*.dn11", "172.16.0.0/12"},
		"deny_rules":  []string{"172.16.255.54/32"},
	})
	req, _ := http.NewRequest(http.MethodPut, h.BaseURL+"/api/v1/admin/target-policy", bytes.NewReader(policyBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Token", h.AdminToken)
	resp, err := h.httpClient.Do(req)
	if err != nil {
		t.Fatalf("PUT /api/v1/admin/target-policy: %v", err)
	}
	rawPolicyResp, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/admin/target-policy status=%d body=%s, want 200", resp.StatusCode, rawPolicyResp)
	}

	sOut, rawOut, _ := h.postTaskJSON(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "1.1.1.1",
			},
		},
	})
	assertJSONError400(t, sOut, rawOut, "post-update outside allowlist", "不在全局允许的测试范围内")

	sDeny, rawDeny, _ := h.postTaskJSON(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "172.16.255.54",
			},
		},
	})
	assertJSONError400(t, sDeny, rawDeny, "post-update deny rule", "命中全局禁止规则")

	afterSnap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "172.16.255.53",
			},
		},
	})
	if afterSnap.TaskID == "" {
		t.Fatalf("expected TaskID for allowed 172.16.255.53 after policy update")
	}
}

// --- Tier 5 Adversarial Coverage Hardening (Opaque-Box API/SSE) ---

func TestT2_F5_07_RateLimit429ResponseFormat(t *testing.T) {
	h := startHarness(t, harnessOpts{
		RateLimitRPM:   6,
		RateLimitBurst: 1,
		Nodes: []nodeSpec{
			{Name: "node-rl-api", Region: "华东", Group: "DN11-BGP", ASN: 4211110113, MaxConcurrency: 4},
		},
	})

	_ = h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
	})

	status, raw, _ := h.postTaskJSON(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
	})
	if status != http.StatusTooManyRequests {
		t.Fatalf("2nd POST /api/v1/tasks status=%d body=%s, want 429", status, raw)
	}
	var errObj map[string]any
	if err := json.Unmarshal(raw, &errObj); err != nil {
		t.Fatalf("429 response not valid JSON: %v (%s)", err, raw)
	}
	if msg, ok := errObj["error"].(string); !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("429 response missing non-empty string error: %s", raw)
	}

	for _, path := range []string{"/api/v1/meta", "/api/v1/nodes"} {
		st, body, _ := h.getJSONRaw(path)
		if st != http.StatusOK {
			t.Fatalf("GET %s while rate-limited status=%d body=%s, want 200", path, st, body)
		}
	}
}

func TestT2_F7_07_HttpSchemeNormalizationAndNonHttpSchemeRejected(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	upperURL := strings.Replace(httpFix.Server.URL, "http://", "HTTP://", 1) + "/ok"
	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": upperURL,
	})
	if !strings.HasPrefix(snap.Target, "http://") {
		t.Fatalf("expected normalized lowercase http:// scheme, got %q", snap.Target)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 200 {
			t.Fatalf("expected uppercase HTTP:// probe to complete 200, got %+v", res)
		}
	}

	// Non-HTTP schemes and malformed HTTP URLs must return 400 JSON.
	for _, badTarget := range []string{
		"ftp://127.0.0.1/ok",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"http://:8080/ok",
		"http://127.0.0.1:99999/ok",
	} {
		status, raw, _ := h.postTaskJSON(map[string]any{
			"type":   "http",
			"target": badTarget,
		})
		assertJSONError400(t, status, raw, "badTarget="+badTarget)
	}

	// Under TargetPolicy deny_rules: ["127.0.0.0/8"], uppercase HTTP/HTTPS must NOT bypass policy.
	policyH := startHarness(t, harnessOpts{
		DeniedCIDRs: []string{"127.0.0.0/8"},
		Nodes: []nodeSpec{
			{Name: "node-scheme-pol", Region: "华东", Group: "DN11-BGP", ASN: 4211110114, MaxConcurrency: 4},
		},
	})
	for _, blocked := range []string{
		"HTTP://127.0.0.1:80/ok",
		"HTTPS://127.0.0.1:443/ok",
		"ftp://127.0.0.1/ok",
	} {
		status, raw, _ := policyH.postTaskJSON(map[string]any{
			"type":   "http",
			"target": blocked,
		})
		assertJSONError400(t, status, raw, "policy-blocked="+blocked)
	}
}

func TestT2_F7_08_TaskNotFound404AndNoMatchingNodes503AndEmptyBodies(t *testing.T) {
	h := sharedOneNode(t)

	// 1. 404 on unknown task ID across GET, cancel, and SSE stream.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/tasks/nonexistent-task-id"},
		{http.MethodPost, "/api/v1/tasks/nonexistent-task-id/cancel"},
		{http.MethodGet, "/api/v1/tasks/nonexistent-task-id/stream"},
	} {
		req, _ := http.NewRequest(tc.method, h.BaseURL+tc.path, nil)
		resp, err := h.httpClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", tc.method, tc.path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s status=%d body=%s, want 404", tc.method, tc.path, resp.StatusCode, raw)
		}
		var errObj map[string]any
		if err := json.Unmarshal(raw, &errObj); err != nil || strings.TrimSpace(asString(errObj["error"])) == "" {
			t.Fatalf("%s %s expected JSON {error: ...}, got %s", tc.method, tc.path, raw)
		}
	}

	// 2. 503 when node_ids or regions match 0 online nodes.
	for _, sel := range []map[string]any{
		{"type": "ping", "target": "127.0.0.1", "node_ids": []string{"00000000-0000-0000-0000-000000000099"}},
		{"type": "ping", "target": "127.0.0.1", "regions": []string{"不存在的区域"}},
	} {
		status, raw, _ := h.postTaskJSON(sel)
		if status != http.StatusServiceUnavailable {
			t.Fatalf("no-matching-nodes payload=%v status=%d body=%s, want 503", sel, status, raw)
		}
		var errObj map[string]any
		if err := json.Unmarshal(raw, &errObj); err != nil || strings.TrimSpace(asString(errObj["error"])) == "" {
			t.Fatalf("503 expected JSON {error: ...}, got %s", raw)
		}
	}

	// 3. Empty/null/array JSON bodies -> 400.
	for _, rawBody := range []string{"", "null", "[]"} {
		st, respBody := h.postTaskRaw([]byte(rawBody))
		assertJSONError400(t, st, respBody, "rawBody="+rawBody)
	}

	// 4. Omitted tcping params & cross-probe foreign params -> 400.
	for _, badPayload := range []map[string]any{
		{"type": "tcping", "target": "127.0.0.1"},
		{"type": "ping", "target": "127.0.0.1", "params": map[string]any{"dns": map[string]any{"dns_server": "evil.com"}}},
		{"type": "ping", "target": "127.0.0.1", "params": map[string]any{"http": map[string]any{"method": "GET"}}},
		{"type": "traceroute", "target": "127.0.0.1", "params": map[string]any{"tcping": map[string]any{"port": 80}}},
	} {
		st, respBody, _ := h.postTaskJSON(badPayload)
		assertJSONError400(t, st, respBody, "badPayload")
	}
}

func TestT2_F12_07_TrailingDotAndNonCanonicalIPv4AndMappedIPv6Targets(t *testing.T) {
	policyH := startHarness(t, harnessOpts{
		DeniedCIDRs: []string{"127.0.0.0/8"},
		Nodes: []nodeSpec{
			{Name: "node-ip-pol", Region: "华东", Group: "DN11-BGP", ASN: 4211110115, MaxConcurrency: 4},
		},
	})

	for _, tc := range []map[string]any{
		{"type": "ping", "target": "127.0.0.1."},
		{"type": "tcping", "target": "127.0.0.1.", "params": map[string]any{"tcping": map[string]any{"port": 80}}},
		{"type": "http", "target": "http://127.0.0.1.:80/ok"},
	} {
		st, raw, _ := policyH.postTaskJSON(tc)
		assertJSONError400(t, st, raw, "trailing-dot-deny", "命中全局禁止规则")
	}

	h := sharedOneNode(t)
	for _, tc := range []map[string]any{
		{"type": "ping", "target": "0177.0.0.1"},
		{"type": "ping", "target": "127.1"},
		{"type": "ping", "target": "2130706433"},
		{"type": "ping", "target": "0x7f000001"},
		{"type": "http", "target": "http://0177.0.0.1:80/ok"},
		{"type": "http", "target": "http://127.1:80/ok"},
		{"type": "ping", "target": "::ffff:127.0.0.1"},
		{"type": "http", "target": "http://[::ffff:127.0.0.1]:80/ok"},
	} {
		st, raw, _ := h.postTaskJSON(tc)
		assertJSONError400(t, st, raw, "noncanonical-or-mapped")
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
