package server

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/dn-11/11dog/internal/config"
	"github.com/dn-11/11dog/internal/model"
	"github.com/dn-11/11dog/internal/store"
)

func TestTargetPolicyWildcardCIDRAndDBPersistence(t *testing.T) {
	st, err := store.NewSQLStore("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("NewSQLStore failed: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	cfg := config.DefaultServerConfig()

	mgr, err := NewTargetPolicyManager(ctx, st, cfg)
	if err != nil {
		t.Fatalf("NewTargetPolicyManager failed: %v", err)
	}

	// Default disabled policy allows everything.
	if err := mgr.CheckTarget("https://anything.example.com/path"); err != nil {
		t.Fatalf("disabled policy should allow target, got %v", err)
	}

	// Configure allow + deny rules with domain wildcards and IPv4 CIDRs.
	updated, err := mgr.Update(ctx, model.TargetPolicy{
		Enabled: true,
		AllowRules: []string{
			"172.16.0.0/16",
			"10.42.0.0/16",
			"*.dn11.org",
			"example.com",
			"node-*.test.net",
		},
		DenyRules: []string{
			"172.16.1.0/24",
			"secret.dn11.org",
			"*.blocked.dn11.org",
		},
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if !updated.Enabled || updated.UpdatedAtMs == 0 {
		t.Fatalf("unexpected updated policy: %+v", updated)
	}

	allowedCases := []string{
		"172.16.2.10",
		"http://172.16.2.10:8080/healthz",
		"10.42.1.5",
		"a.dn11.org",
		"a.b.dn11.org",
		"https://sub.dn11.org:8443/api",
		"EXAMPLE.COM.",
		"node-hk01.test.net",
	}
	for _, target := range allowedCases {
		if err := mgr.CheckTarget(target); err != nil {
			t.Errorf("expected target %q to be allowed, got error: %v", target, err)
		}
	}

	deniedCases := []string{
		"172.16.1.55",                 // hits deny CIDR overriding allow CIDR
		"8.8.8.8",                     // outside allow CIDRs
		"secret.dn11.org",             // hits exact deny domain overriding *.dn11.org
		"x.blocked.dn11.org",          // hits wildcard deny domain
		"dn11.org",                    // apex does not match *.dn11.org
		"sub.example.com",             // does not match exact example.com
		"https://evil.com/test",       // outside allow domains
	}
	for _, target := range deniedCases {
		if err := mgr.CheckTarget(target); err == nil {
			t.Errorf("expected target %q to be rejected, but it was allowed", target)
		}
	}

	// IPv6 CIDR/IP rules are rejected since DN11 is IPv4-only.
	if _, err := mgr.Update(ctx, model.TargetPolicy{
		Enabled:    true,
		AllowRules: []string{"fd00::/48"},
	}); err == nil {
		t.Fatal("expected error for IPv6 CIDR rule")
	}

	// Verify DB persistence: reloading a fresh manager from the same DB restores rules into memory.
	mgr2, err := NewTargetPolicyManager(ctx, st, cfg)
	if err != nil {
		t.Fatalf("reload TargetPolicyManager failed: %v", err)
	}
	if !mgr2.Get().Enabled || len(mgr2.Get().AllowRules) != 5 || len(mgr2.Get().DenyRules) != 3 {
		t.Fatalf("reloaded policy mismatch: %+v", mgr2.Get())
	}
	if err := mgr2.CheckTarget("secret.dn11.org"); err == nil {
		t.Fatal("reloaded manager should reject secret.dn11.org")
	}
	if err := mgr2.CheckTarget("ok.dn11.org"); err != nil {
		t.Fatalf("reloaded manager should allow ok.dn11.org: %v", err)
	}

	// Invalid CIDR / domain rules are rejected without corrupting in-memory cache.
	if _, err := mgr2.Update(ctx, model.TargetPolicy{
		Enabled:    true,
		AllowRules: []string{"172.16.0.0/99"},
	}); err == nil {
		t.Fatal("expected error for invalid CIDR rule")
	}
	if _, err := mgr2.Update(ctx, model.TargetPolicy{
		Enabled:   true,
		DenyRules: []string{"bad domain!@#"},
	}); err == nil {
		t.Fatal("expected error for invalid domain rule")
	}

	// Empty allow/deny rule lists are valid and must return non-nil empty slices.
	emptyPol, err := mgr2.Update(ctx, model.TargetPolicy{
		Enabled:    true,
		AllowRules: nil,
		DenyRules:  []string{},
	})
	if err != nil {
		t.Fatalf("Update with empty rules failed: %v", err)
	}
	if emptyPol.AllowRules == nil || emptyPol.DenyRules == nil || len(emptyPol.AllowRules) != 0 || len(emptyPol.DenyRules) != 0 {
		t.Fatalf("expected non-nil empty slices, got %#v", emptyPol)
	}

	// CheckIP unit coverage: allow/deny/unmap/subject/disabled.
	_, err = mgr2.Update(ctx, model.TargetPolicy{
		Enabled:    true,
		AllowRules: []string{"172.16.0.0/16"},
		DenyRules:  []string{"172.16.1.0/24"},
	})
	if err != nil {
		t.Fatalf("Update for CheckIP test failed: %v", err)
	}
	if err := mgr2.CheckIP(netip.MustParseAddr("172.16.2.53"), "DNS 服务器 IP"); err != nil {
		t.Fatalf("expected 172.16.2.53 to pass CheckIP, got %v", err)
	}
	if err := mgr2.CheckIP(netip.MustParseAddr("::ffff:172.16.1.53"), "DNS 服务器 IP"); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "DNS 服务器 IP 172.16.1.53 命中全局禁止规则") {
		t.Fatalf("expected deny error for mapped IPv4 in CheckIP, got %v", err)
	}
	if err := mgr2.CheckIP(netip.MustParseAddr("8.8.8.8"), "DNS 服务器 IP"); !errors.Is(err, ErrInvalidRequest) || !strings.Contains(err.Error(), "DNS 服务器 IP 8.8.8.8 不在全局允许的测试范围内") {
		t.Fatalf("expected allowlist error in CheckIP, got %v", err)
	}
	if _, err := mgr2.Update(ctx, model.TargetPolicy{Enabled: false}); err != nil {
		t.Fatalf("disable policy failed: %v", err)
	}
	if err := mgr2.CheckIP(netip.MustParseAddr("8.8.8.8"), "DNS 服务器 IP"); err != nil {
		t.Fatalf("disabled policy should allow CheckIP, got %v", err)
	}

	// Trailing-dot IP and non-canonical IPv4 coverage (Gap 4).
	if _, err := mgr2.Update(ctx, model.TargetPolicy{
		Enabled:    true,
		AllowRules: []string{"172.16.0.0/16", "127.0.0.0/8"},
		DenyRules:  []string{"127.0.0.0/8", "172.16.1.0/24"},
	}); err != nil {
		t.Fatalf("Update for trailing-dot IP test failed: %v", err)
	}
	for _, trailingAllowed := range []string{"172.16.2.10.", "http://172.16.2.10.:8080/ok"} {
		if err := mgr2.CheckTarget(trailingAllowed); err != nil {
			t.Errorf("expected trailing-dot allowed IP %q to pass, got %v", trailingAllowed, err)
		}
	}
	for _, blocked := range []string{
		"127.0.0.1.",
		"http://127.0.0.1.:80/ok",
		"172.16.1.55.",
		"http://[::ffff:127.0.0.1]:80/ok",
		"0177.0.0.1",
		"127.1",
		"2130706433",
		"0x7f000001",
		"http://0177.0.0.1:80/ok",
	} {
		if err := mgr2.CheckTarget(blocked); err == nil {
			t.Errorf("expected target %q to be rejected by TargetPolicy, but it was allowed", blocked)
		}
	}
}
