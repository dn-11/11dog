package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// --- Tier 3: Backend Pairwise Combinations (T3-05, T3-07, T3-08) ---

func TestT3_05_APIStrictnessMatrix(t *testing.T) {
	h := sharedOneNode(t)
	httpFix := startHTTPFixture(t)

	// Valid mode: "continuous" on ping combined with removed params.ping.count -> 400
	s1, raw1, _ := h.postTaskJSON(map[string]any{
		"type":   "ping",
		"target": "127.0.0.1",
		"mode":   "continuous",
		"params": map[string]any{
			"ping": map[string]any{"count": 4},
		},
	})
	if s1 != http.StatusBadRequest {
		t.Fatalf("continuous ping + removed ping.count status=%d body=%s, want 400", s1, raw1)
	}

	// Valid mode: "single" on http combined with removed params.http.follow_redirects -> 400
	s2, raw2, _ := h.postTaskJSON(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/ok",
		"mode":   "single",
		"params": map[string]any{
			"http": map[string]any{"follow_redirects": true},
		},
	})
	if s2 != http.StatusBadRequest {
		t.Fatalf("single http + removed follow_redirects status=%d body=%s, want 400", s2, raw2)
	}
}

func TestT3_07_HttpRedirectRequestCountTwoNodes(t *testing.T) {
	h := sharedTwoNode(t)
	httpFix := startHTTPFixture(t)

	destBefore := httpFix.DestHits.Load()
	snap := h.createTaskOK(map[string]any{
		"type":   "http",
		"target": httpFix.Server.URL + "/r302",
	})
	if snap.TotalNodes != 2 {
		t.Fatalf("TotalNodes=%d, want 2", snap.TotalNodes)
	}
	_, done := h.streamSSEUntilDone(snap.TaskID, 15*time.Second)
	if done.CompletedNodes != 2 {
		t.Fatalf("CompletedNodes=%d, want 2", done.CompletedNodes)
	}
	if httpFix.DestHits.Load()-destBefore != 0 {
		t.Fatalf("/dest hit %d times across 2 nodes, want 0", httpFix.DestHits.Load()-destBefore)
	}
	if len(done.Results) != 2 {
		t.Fatalf("expected 2 done.Results, got %d (completed=%d)", len(done.Results), done.CompletedNodes)
	}
	for nodeID, res := range done.Results {
		if res.Status != "completed" || res.HTTP == nil || res.HTTP.StatusCode != 302 || res.HTTP.RedirectCount != 0 {
			t.Fatalf("node %s unexpected HTTP 302 result: %+v", nodeID, res)
		}
	}
}

func TestT3_08_BackendDefaultEnforcementAcrossProbes(t *testing.T) {
	h := sharedOneNode(t)
	tcp := startTCPFixtures(t)

	// 1. Minimal Ping -> sent=1
	pingSnap := h.createTaskOK(map[string]any{"type": "ping", "target": "127.0.0.1"})
	_, pingDone := h.streamSSEUntilDone(pingSnap.TaskID, 15*time.Second)
	if len(pingDone.Results) == 0 {
		t.Fatalf("expected non-empty pingDone.Results, got empty (completed=%d)", pingDone.CompletedNodes)
	}
	for _, res := range pingDone.Results {
		if !isNonElevatedWindowsICMPError(res) {
			if res.Ping == nil || res.Ping.Sent != 1 {
				t.Fatalf("ping default sent=%v, want 1", res.Ping)
			}
		}
	}

	// 2. Minimal TCPing -> sent=1
	tcpSnap := h.createTaskOK(map[string]any{
		"type":   "tcping",
		"target": "127.0.0.1",
		"params": map[string]any{"tcping": map[string]any{"port": tcp.OpenPort}},
	})
	_, tcpDone := h.streamSSEUntilDone(tcpSnap.TaskID, 15*time.Second)
	if len(tcpDone.Results) == 0 {
		t.Fatalf("expected non-empty tcpDone.Results, got empty (completed=%d)", tcpDone.CompletedNodes)
	}
	for _, res := range tcpDone.Results {
		if res.Tcping == nil || res.Tcping.Sent != 1 {
			t.Fatalf("tcping default sent=%v, want 1", res.Tcping)
		}
	}

	// 3. Minimal Traceroute -> runs with backend defaults (max_hops=30, queries_per_hop=3)
	trSnap := h.createTaskOK(map[string]any{"type": "traceroute", "target": "127.0.0.1"})
	_, trDone := h.streamSSEUntilDone(trSnap.TaskID, 20*time.Second)
	if len(trDone.Results) == 0 {
		t.Fatalf("expected non-empty trDone.Results, got empty (completed=%d)", trDone.CompletedNodes)
	}
	for _, res := range trDone.Results {
		if !isNonElevatedWindowsICMPError(res) {
			if res.Traceroute == nil || len(res.Traceroute.Hops) == 0 || len(res.Traceroute.Hops) > 30 {
				t.Fatalf("traceroute hops=%v, want 1..30", res.Traceroute)
			}
		}
	}

	// 4. Minimal DNS -> defaults to A query using default 172.16.255.53:53
	dnsSnap := h.createTaskOK(map[string]any{"type": "dns", "target": "example.dn11"})
	if dnsParam, ok := dnsSnap.Params["dns"].(map[string]any); !ok || dnsParam["record_type"] != "A" {
		t.Fatalf("expected DNS default record_type=A in TaskSnapshot.Params, got %+v", dnsSnap.Params)
	}
	_, dnsDone := h.streamSSEUntilDone(dnsSnap.TaskID, 15*time.Second)
	if len(dnsDone.Results) == 0 {
		t.Fatalf("expected non-empty dnsDone.Results, got empty (completed=%d)", dnsDone.CompletedNodes)
	}
	for _, res := range dnsDone.Results {
		if res.DNS == nil || !strings.HasPrefix(res.DNS.ServerUsed, "172.16.255.53") {
			t.Fatalf("expected non-nil DNS with default server 172.16.255.53, got %+v", res.DNS)
		}
	}
}
