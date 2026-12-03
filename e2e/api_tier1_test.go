package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// --- Tier 1: F3 (Remove Online Node Count - Backend) — 5 Tests ---

func TestT1_F3_01_MetaOmitsOnlineNodes(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/api/v1/meta")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/meta status=%d body=%s", status, raw)
	}
	if _, ok := m["online_nodes"]; ok {
		t.Fatalf("GET /api/v1/meta must NOT contain online_nodes: %s", raw)
	}
	for _, key := range []string{"site_title", "network_name", "continuous_interval_sec"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("GET /api/v1/meta missing %q: %s", key, raw)
		}
	}
	if v, ok := m["continuous_interval_sec"].(float64); !ok || v != 1 {
		t.Fatalf("continuous_interval_sec=%v, want 1", m["continuous_interval_sec"])
	}
}

func TestT1_F3_02_ReadyzOmitsOnlineNodes(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/readyz")
	if status != http.StatusOK {
		t.Fatalf("GET /readyz status=%d body=%s", status, raw)
	}
	if _, ok := m["online_nodes"]; ok {
		t.Fatalf("GET /readyz must NOT contain online_nodes: %s", raw)
	}
	if m["status"] != "ready" {
		t.Fatalf("GET /readyz status field=%v, want ready", m["status"])
	}
}

func TestT1_F3_03_NodesOmitsTotalAndOnlineNodes(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/api/v1/nodes")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/nodes status=%d body=%s", status, raw)
	}
	if _, ok := m["total"]; ok {
		t.Fatalf("GET /api/v1/nodes must NOT contain total: %s", raw)
	}
	if _, ok := m["online_nodes"]; ok {
		t.Fatalf("GET /api/v1/nodes must NOT contain online_nodes: %s", raw)
	}
	if _, ok := m["nodes"].([]any); !ok {
		t.Fatalf("GET /api/v1/nodes missing nodes array: %s", raw)
	}
}

func TestT1_F3_04_NodesListsTwoOnlineAgents(t *testing.T) {
	h := sharedTwoNode(t)
	status, raw, m := h.getJSONRaw("/api/v1/nodes")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/nodes status=%d body=%s", status, raw)
	}
	var parsed struct {
		Nodes []publicNode `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("decode /api/v1/nodes: %v", err)
	}
	if len(parsed.Nodes) != 2 {
		t.Fatalf("got %d nodes, want 2 (raw=%s)", len(parsed.Nodes), raw)
	}
	for _, n := range parsed.Nodes {
		if n.ID == "" || n.Name == "" || n.Region == "" || n.Group == "" || n.ASN == 0 || len(n.Capabilities) == 0 || n.Status != "online" {
			t.Fatalf("incomplete PublicNodeInfo: %+v", n)
		}
	}
	if _, ok := m["total"]; ok {
		t.Fatalf("unexpected total key in /api/v1/nodes: %s", raw)
	}
}

func TestT1_F3_05_ZeroOnlineNodesResponses(t *testing.T) {
	h := startHarness(t, harnessOpts{})

	sMeta, rawMeta, mMeta := h.getJSONRaw("/api/v1/meta")
	if sMeta != http.StatusOK {
		t.Fatalf("/api/v1/meta status=%d", sMeta)
	}
	if _, ok := mMeta["online_nodes"]; ok {
		t.Fatalf("/api/v1/meta leaked online_nodes: %s", rawMeta)
	}

	sReady, rawReady, mReady := h.getJSONRaw("/readyz")
	if sReady != http.StatusOK {
		t.Fatalf("/readyz status=%d", sReady)
	}
	if _, ok := mReady["online_nodes"]; ok {
		t.Fatalf("/readyz leaked online_nodes: %s", rawReady)
	}

	sNodes, rawNodes, mNodes := h.getJSONRaw("/api/v1/nodes")
	if sNodes != http.StatusOK {
		t.Fatalf("/api/v1/nodes status=%d", sNodes)
	}
	if _, ok := mNodes["total"]; ok {
		t.Fatalf("/api/v1/nodes leaked total: %s", rawNodes)
	}
	if _, ok := mNodes["online_nodes"]; ok {
		t.Fatalf("/api/v1/nodes leaked online_nodes: %s", rawNodes)
	}
	arr, ok := mNodes["nodes"].([]any)
	if !ok || len(arr) != 0 {
		t.Fatalf("/api/v1/nodes want empty non-null nodes array, got %s", rawNodes)
	}
}

// --- Tier 1: F5 (Hardcode 1s Continuous & Disallow HTTP Continuous - Backend) — 6 Tests ---

func TestT1_F5_01_MetaContinuousIntervalSecIs1(t *testing.T) {
	h := sharedOneNode(t)
	status, raw, m := h.getJSONRaw("/api/v1/meta")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/meta status=%d body=%s", status, raw)
	}
	if v, ok := m["continuous_interval_sec"].(float64); !ok || v != 1 {
		t.Fatalf("continuous_interval_sec=%v (%T), want 1 (body=%s)", m["continuous_interval_sec"], m["continuous_interval_sec"], raw)
	}
}

func TestT1_F5_02_PingContinuousModeAcceptedAndStreamsSSE(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
		"mode":   "continuous",
	})
	if snap.TaskID == "" || snap.TotalNodes != 1 {
		t.Fatalf("unexpected continuous ping snapshot: %+v", snap)
	}
	frames, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(frames) == 0 || done.CompletedNodes != 1 {
		t.Fatalf("expected SSE frames and completed_nodes=1, got frames=%d done=%+v", len(frames), done)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if isNonElevatedWindowsICMPError(res) {
			t.Logf("non-elevated Windows ICMP socket error observed as expected: %s", res.ErrorMessage)
			continue
		}
		if res.Status != "completed" || res.Ping == nil || res.Ping.Sent != 1 {
			t.Fatalf("unexpected ping continuous tick result: %+v", res)
		}
	}
}

func TestT1_F5_03_TcpingContinuousModeAndCancel(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"mode":   "continuous",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.OpenPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.Tcping == nil || res.Tcping.Sent != 1 || res.Tcping.Connected != 1 {
			t.Fatalf("unexpected tcping continuous tick result: %+v", res)
		}
	}

	// Verify cancel lifecycle on an in-flight continuous tcping tick against stall port.
	stallSnap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"mode":   "continuous",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.StallPort},
		},
	})
	cancelStatus, cancelledSnap := h.cancelTask(stallSnap.TaskID)
	if cancelStatus != http.StatusOK || !cancelledSnap.Cancelled {
		t.Fatalf("cancel status=%d cancelled=%v, want 200 & true", cancelStatus, cancelledSnap.Cancelled)
	}
	_, stallDone := h.streamSSEUntilDone(stallSnap.TaskID, 10*time.Second)
	if !stallDone.Cancelled {
		t.Fatalf("expected done snapshot Cancelled=true, got %+v", stallDone)
	}
}

func TestT1_F5_04_PingSingleModeCompletesWithDone(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
		"mode":   "single",
	})
	frames, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	hasDone := false
	for _, f := range frames {
		if f.Event == "done" {
			hasDone = true
		}
	}
	if !hasDone || done.CompletedNodes != 1 {
		t.Fatalf("expected SSE done event & CompletedNodes=1, got hasDone=%v done=%+v", hasDone, done)
	}
}

func TestT1_F5_05_PingOmittedModeDefaultsToSingle(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
}

func TestT1_F5_06_HttpContinuousModeRejected400(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	status, raw, _ := h.postTaskJSON(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/ok",
		"mode":   "continuous",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("POST http continuous status=%d body=%s, want 400", status, raw)
	}
	var errObj map[string]any
	if err := json.Unmarshal(raw, &errObj); err != nil {
		t.Fatalf("expected JSON {error: ...}, got %s: %v", raw, err)
	}
	if msg, ok := errObj["error"].(string); !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("expected non-empty string error in JSON, got %s", raw)
	}
}

// --- Tier 1: F7 (Remove Advanced Parameters - Backend) — 6 Tests ---

func TestT1_F7_01_MinimalPingAccepted(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
	})
	if snap.TaskID == "" || snap.Type != "ping" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestT1_F7_02_MinimalTcpingAccepted(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.OpenPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
}

func TestT1_F7_03_HttpGetAndHeadAccepted(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)
	for _, method := range []string{"GET", "HEAD"} {
		snap := h.createTaskOK(map[string]any{
			"type":   "http",
			"target": httpFix.Server.URL + "/ok",
			"params": map[string]any{
				"http": map[string]any{"method": method},
			},
		})
		_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
		if len(done.Results) == 0 {
			t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
		}
		for _, res := range done.Results {
			if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 200 {
				t.Fatalf("method %s failed: %+v", method, res)
			}
		}
	}
}

func TestT1_F7_04_MinimalTracerouteAccepted(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "traceroute",
		"target": "127.0.0.1",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 20*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if isNonElevatedWindowsICMPError(res) {
			t.Logf("non-elevated Windows ICMP traceroute error as expected: %s", res.ErrorMessage)
			continue
		}
		if res.Status != "completed" || res.Traceroute == nil {
			t.Fatalf("unexpected traceroute result: %+v", res)
		}
	}
}

func TestT1_F7_05_ValidDnsAccepted(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{"record_type": "A"},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		// In offline E2E without 172.16.255.53:53, DNSResult still records ServerUsed="172.16.255.53:53"
		// with status error/timeout, or completed/NOERROR when reachable.
		if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "172.16.255.53") {
			t.Fatalf("expected non-nil DNS with ServerUsed prefix 172.16.255.53, got %+v", res.DNS)
		}
	}
}

func TestT1_F7_06_NodeSelectorsSupported(t *testing.T) {
	h := sharedTwoNode(t)
	nodes := h.waitOnlineNodes(2)

	snapByID := h.createTaskOK(map[string]any{
		"type":     "ping",
		"target":   "127.0.0.1",
		"node_ids": []string{nodes[0].ID},
	})
	if snapByID.TotalNodes != 1 {
		t.Fatalf("node_ids selector TotalNodes=%d, want 1", snapByID.TotalNodes)
	}

	snapByRegion := h.createTaskOK(map[string]any{
		"type":    "ping",
		"target":  "127.0.0.1",
		"regions": []string{"华南"},
	})
	if snapByRegion.TotalNodes != 1 {
		t.Fatalf("regions selector TotalNodes=%d, want 1", snapByRegion.TotalNodes)
	}

	snapByGroup := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
		"groups": []string{"DN11-BGP"},
	})
	if snapByGroup.TotalNodes != 1 {
		t.Fatalf("groups selector TotalNodes=%d, want 1", snapByGroup.TotalNodes)
	}
}

// --- Tier 1: F9 (Single Tests Perform 1 Check - API/SSE) — 4 Tests ---

func TestT1_F9_01_SinglePingPerformsOneCheck(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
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
			t.Fatalf("expected non-nil PingResult: %+v", res)
		}
		if res.Ping.Sent != 1 {
			t.Fatalf("ping.sent=%d, want 1", res.Ping.Sent)
		}
		if len(res.Ping.Packets) != 1 {
			t.Fatalf("len(ping.packets)=%d, want 1", len(res.Ping.Packets))
		}
		if res.Ping.Received > 1 || (res.Ping.LossPercent != 0 && res.Ping.LossPercent != 100) {
			t.Fatalf("unexpected received/loss for 1 packet: %+v", res.Ping)
		}
	}
}

func TestT1_F9_02_SingleTcpingOpenPortOneCheck(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.OpenPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.Tcping == nil {
			t.Fatalf("unexpected tcping result: %+v", res)
		}
		if res.Tcping.Sent != 1 || res.Tcping.Connected != 1 || len(res.Tcping.RTTsMs) != 1 || res.Tcping.State != "open" || res.Tcping.LossPercent != 0 {
			t.Fatalf("tcping open 1-check mismatch: %+v", res.Tcping)
		}
	}
}

func TestT1_F9_03_SingleTcpingClosedPortOneCheck(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"params": map[string]any{
			"tcping": map[string]any{"port": tcp.ClosedPort},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Tcping == nil {
			t.Fatalf("expected non-nil tcping result: %+v", res)
		}
		if res.Tcping.Sent != 1 || res.Tcping.Connected != 0 || len(res.Tcping.RTTsMs) != 0 || res.Tcping.LossPercent != 100 {
			t.Fatalf("tcping closed 1-check mismatch: %+v", res.Tcping)
		}
	}
}

func TestT1_F9_04_SingleHttpPerformsOneRequest(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)
	before := httpFix.CountHits.Load()

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/count",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	after := httpFix.CountHits.Load()
	if after-before != 1 {
		t.Fatalf("/count hit delta=%d, want exactly 1", after-before)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 200 {
			t.Fatalf("unexpected http /count result: %+v", res)
		}
	}
}

// --- Tier 1: F10 (HTTP No-Redirect & Strict TLS - API/SSE) — 4 Tests ---

func TestT1_F10_01_HttpNoRedirect302(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/r302",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if httpFix.DestHits.Load() != 0 {
		t.Fatalf("/dest was hit %d times, want 0 (must not follow 302)", httpFix.DestHits.Load())
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.HTTP.StatusCode != 302 || res.HTTP.RedirectCount != 0 || !strings.HasSuffix(res.HTTP.FinalURL, "/r302") {
			t.Fatalf("http 302 no-redirect mismatch: %+v", res.HTTP)
		}
	}
}

func TestT1_F10_02_HttpNoRedirect301Head(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/r301",
		"params": map[string]any{
			"http": map[string]any{"method": "HEAD"},
		},
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if httpFix.DestHits.Load() != 0 {
		t.Fatalf("/dest was hit %d times, want 0", httpFix.DestHits.Load())
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.HTTP.StatusCode != 301 || res.HTTP.RedirectCount != 0 {
			t.Fatalf("http 301 HEAD mismatch: %+v", res.HTTP)
		}
	}
}

func TestT1_F10_03_HttpNoRedirect307And308(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	for _, tc := range []struct {
		path     string
		wantCode int32
	}{
		{"/r307", 307},
		{"/r308", 308},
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
			if res.Status != "completed" || res.HTTP == nil {
				t.Fatalf("%s unexpected result: %+v", tc.path, res)
			}
			if res.HTTP.StatusCode != tc.wantCode || res.HTTP.RedirectCount != 0 {
				t.Fatalf("%s status_code=%d redirect_count=%d, want %d & 0", tc.path, res.HTTP.StatusCode, res.HTTP.RedirectCount, tc.wantCode)
			}
		}
	}
	if httpFix.DestHits.Load() != 0 {
		t.Fatalf("/dest was hit %d times, want 0", httpFix.DestHits.Load())
	}
}

func TestT1_F10_04_HttpStrictTLSSelfSignedRejected(t *testing.T) {
	h := sharedOneNode(t)
	tlsFix := startTLSFixtures(t)

	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": tlsFix.SelfSignedURL + "/ok",
	})
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if tlsFix.SelfSignedHits.Load() != 0 {
		t.Fatalf("self-signed TLS handler reached %d times, want 0", tlsFix.SelfSignedHits.Load())
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.Status != "error" {
			t.Fatalf("expected status=error for self-signed TLS, got %+v", res)
		}
		lower := strings.ToLower(res.ErrorMessage)
		if !strings.Contains(lower, "x509") && !strings.Contains(lower, "tls") && !strings.Contains(lower, "certificate") {
			t.Fatalf("expected TLS/x509 error message, got %q", res.ErrorMessage)
		}
	}
}

// --- Tier 1: F12 (Optional DNS Server IPv4 + TargetPolicy - Backend) — 4 Tests ---

func TestT1_F12_01_DnsOmittedAndEmptyServerUsesDefault(t *testing.T) {
	h := sharedOneNode(t)
	cases := []struct {
		name string
		dns  map[string]any
	}{
		{"omitted", map[string]any{"record_type": "A"}},
		{"empty", map[string]any{"record_type": "A", "dns_server": ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := h.createTaskOK(map[string]any{
				"type":   "dns",
				"target": "example.dn11",
				"params": map[string]any{"dns": tc.dns},
			})
			if dnsMap, ok := snap.Params["dns"].(map[string]any); ok {
				if srv, has := dnsMap["dns_server"]; has && srv != "" && srv != "172.16.255.53" {
					t.Fatalf("unexpected snapshot params.dns.dns_server=%v", srv)
				}
			}
			_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
			if done.CompletedNodes != 1 {
				t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
			}
			if len(done.Results) == 0 {
				t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
			}
			for _, res := range done.Results {
				if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "172.16.255.53") {
					t.Fatalf("expected non-nil DNS with default ServerUsed prefix 172.16.255.53, got %+v", res.DNS)
				}
			}
		})
	}
}

func TestT1_F12_02_DnsValidAllowedIPv4AcceptedAndServerUsed(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "A",
				"dns_server":  "127.0.0.1",
			},
		},
	})
	dnsMap, ok := snap.Params["dns"].(map[string]any)
	if !ok || dnsMap["dns_server"] != "127.0.0.1" {
		t.Fatalf("expected snapshot params.dns.dns_server=127.0.0.1, got %+v", snap.Params)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "127.0.0.1") {
			t.Fatalf("expected non-nil DNS with ServerUsed prefix 127.0.0.1, got %+v", res.DNS)
		}
	}
}

func TestT1_F12_03_DnsWhitespaceTrimmedIPv4Accepted(t *testing.T) {
	h := sharedOneNode(t)
	snap := h.createTaskOK(map[string]any{
		"type":   "dns",
		"target": "example.dn11",
		"params": map[string]any{
			"dns": map[string]any{
				"record_type": "TXT",
				"dns_server":  "  127.0.0.1  ",
			},
		},
	})
	dnsMap, ok := snap.Params["dns"].(map[string]any)
	if !ok || dnsMap["dns_server"] != "127.0.0.1" {
		t.Fatalf("expected trimmed snapshot params.dns.dns_server=127.0.0.1, got %+v", snap.Params)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "127.0.0.1") {
			t.Fatalf("expected non-nil DNS with ServerUsed prefix 127.0.0.1, got %+v", res.DNS)
		}
	}
}

func TestT1_F12_04_DnsAllowlistPolicyAcceptsPermittedIPv4(t *testing.T) {
	h := startHarness(t, harnessOpts{
		AllowedCIDRs: []string{"*.dn11", "172.16.0.0/12"},
		Nodes: []nodeSpec{
			{Name: "node-east", Region: "华东", Group: "DN11-BGP", ASN: 4211110101, MaxConcurrency: 8},
		},
	})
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
	dnsMap, ok := snap.Params["dns"].(map[string]any)
	if !ok || dnsMap["dns_server"] != "172.16.10.53" {
		t.Fatalf("expected snapshot params.dns.dns_server=172.16.10.53, got %+v", snap.Params)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 1 {
		t.Fatalf("CompletedNodes=%d, want 1", done.CompletedNodes)
	}
	if len(done.Results) == 0 {
		t.Fatalf("expected non-empty done.Results, got empty (completed=%d)", done.CompletedNodes)
	}
	for _, res := range done.Results {
		if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "172.16.10.53") {
			t.Fatalf("expected non-nil DNS with ServerUsed prefix 172.16.10.53, got %+v", res.DNS)
		}
	}
}
