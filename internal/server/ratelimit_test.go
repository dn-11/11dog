package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dn-11/11dog/internal/config"
)

func TestIPRateLimiterDefaultsNilAndIsolation(t *testing.T) {
	var nilLimiter *IPRateLimiter
	if !nilLimiter.Allow("1.2.3.4") {
		t.Fatal("nil limiter Allow() should return true")
	}
	nilLimiter.StartCleanup(context.Background())

	def := NewIPRateLimiter(0, 0)
	if def.burst != 10 {
		t.Fatalf("default burst = %d, want 10", def.burst)
	}

	lim := NewIPRateLimiter(6, 2)
	if !lim.Allow("10.0.0.1") {
		t.Fatal("1st Allow for 10.0.0.1 should succeed")
	}
	if !lim.Allow("10.0.0.1") {
		t.Fatal("2nd Allow for 10.0.0.1 should succeed")
	}
	if lim.Allow("10.0.0.1") {
		t.Fatal("3rd Allow for 10.0.0.1 should be rate-limited after burst=2")
	}
	if !lim.Allow("10.0.0.2") {
		t.Fatal("different client IP 10.0.0.2 should be isolated and allowed")
	}
}

func TestClientIPExtraction(t *testing.T) {
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", nil)
	req1.Header.Set("X-Forwarded-For", " 203.0.113.10 , 10.0.0.1 ")
	req1.Header.Set("X-Real-IP", "198.51.100.2")
	req1.RemoteAddr = "172.16.0.1:12345"
	if got := ClientIP(req1); got != "203.0.113.10" {
		t.Fatalf("ClientIP with XFF = %q, want 203.0.113.10", got)
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", nil)
	req2.Header.Set("X-Real-IP", " 198.51.100.2 ")
	req2.RemoteAddr = "172.16.0.1:12345"
	if got := ClientIP(req2); got != "198.51.100.2" {
		t.Fatalf("ClientIP with X-Real-IP = %q, want 198.51.100.2", got)
	}

	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", nil)
	req3.RemoteAddr = "172.16.0.9:54321"
	if got := ClientIP(req3); got != "172.16.0.9" {
		t.Fatalf("ClientIP with RemoteAddr host:port = %q, want 172.16.0.9", got)
	}

	req4 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", nil)
	req4.RemoteAddr = "172.16.0.9"
	if got := ClientIP(req4); got != "172.16.0.9" {
		t.Fatalf("ClientIP with bare RemoteAddr = %q, want 172.16.0.9", got)
	}
}

func TestHTTPHandlerRateLimit429Response(t *testing.T) {
	cfg := config.DefaultServerConfig()
	lim := NewIPRateLimiter(6, 1)
	h := NewHTTPHandler(cfg, nil, nil, nil, lim, nil)

	// 1st POST consumes burst=1 (bad JSON reaches decoder and returns 400).
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{bad"))
	req1.RemoteAddr = "192.0.2.10:1111"
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusBadRequest {
		t.Fatalf("1st POST status = %d, want 400", rec1.Code)
	}

	// 2nd POST from same IP exceeds rate limit -> 429 JSON {"error": ...}.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{bad"))
	req2.RemoteAddr = "192.0.2.10:2222"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("2nd POST status = %d body=%s, want 429", rec2.Code, rec2.Body.String())
	}
	var errObj map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &errObj); err != nil {
		t.Fatalf("429 response not valid JSON: %v (%s)", err, rec2.Body.String())
	}
	if msg, ok := errObj["error"].(string); !ok || strings.TrimSpace(msg) == "" {
		t.Fatalf("429 response missing non-empty error string: %s", rec2.Body.String())
	}

	// GET /api/v1/meta remains 200 even when POST /api/v1/tasks is rate-limited.
	metaReq := httptest.NewRequest(http.MethodGet, "/api/v1/meta", nil)
	metaReq.RemoteAddr = "192.0.2.10:3333"
	metaRec := httptest.NewRecorder()
	h.ServeHTTP(metaRec, metaReq)
	if metaRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/meta status = %d, want 200", metaRec.Code)
	}

	// Different IP is unaffected.
	req3 := httptest.NewRequest(http.MethodPost, "/api/v1/tasks", strings.NewReader("{bad"))
	req3.RemoteAddr = "192.0.2.20:1111"
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("different IP POST status = %d, want 400", rec3.Code)
	}
}
