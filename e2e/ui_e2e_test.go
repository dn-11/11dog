package e2e_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestUI_BrowserE2ESuite(t *testing.T) {
	if os.Getenv("DOG_E2E_SKIP_UI") == "1" {
		t.Skip("DOG_E2E_SKIP_UI=1")
	}

	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Fatalf("node runtime not found in PATH (required for UI E2E; set DOG_E2E_SKIP_UI=1 to skip): %v", err)
	}

	repoRoot, err := findRepoRoot()
	if err != nil {
		t.Fatalf("find repo root: %v", err)
	}

	uiTier := strings.TrimSpace(os.Getenv("DOG_E2E_UI_TIER"))
	switch uiTier {
	case "", "1", "2", "3", "4":
	default:
		t.Fatalf("invalid DOG_E2E_UI_TIER %q: expected 1, 2, 3, 4, or empty", uiTier)
	}

	needAll := uiTier == ""
	needCustomNet := needAll || uiTier == "1"
	needZeroNode := needAll || uiTier == "1"
	needLegacyTitle := needAll || uiTier == "2"
	needLowRL := needAll || uiTier == "2"
	needChurn := needAll || uiTier == "2"
	needPolicy := needAll || uiTier == "2"
	needT406 := needAll || uiTier == "4"
	needProbes := needAll || uiTier == "1" || uiTier == "3" || uiTier == "4"
	needCtrl := needAll || uiTier == "2" || uiTier == "4"

	mainH := startTwoNodeHarness(t)
	var customNetH, legacyTitleH, zeroNodeH, lowRLH, churnH, t406H, policyH *e2eHarness
	if needCustomNet {
		customNetH = startHarness(t, harnessOpts{NetworkName: "CORP-NET"})
	}
	if needLegacyTitle {
		legacyTitleH = startHarness(t, harnessOpts{SiteTitle: "11DOGDN11 测速DN11", NetworkName: "DN11"})
	}
	if needZeroNode {
		zeroNodeH = startHarness(t, harnessOpts{})
	}
	if needLowRL {
		lowRLH = startHarness(t, harnessOpts{
			RateLimitRPM:   6,
			RateLimitBurst: 1,
			Nodes: []nodeSpec{
				{Name: "node-rl", Region: "华东", Group: "DN11-BGP", ASN: 4211110111, MaxConcurrency: 4},
			},
		})
	}
	if needChurn {
		churnH = startOneNodeHarness(t)
	}
	if needT406 {
		t406H = startTwoNodeHarness(t)
	}
	if needPolicy {
		policyH = startHarness(t, harnessOpts{
			AllowedCIDRs: []string{"*.dn11", "172.16.0.0/12", "127.0.0.0/8"},
			DeniedCIDRs:  []string{"172.16.255.99/32"},
			Nodes: []nodeSpec{
				{Name: "node-policy", Region: "华东", Group: "DN11-BGP", ASN: 4211110112, MaxConcurrency: 4},
			},
		})
	}

	var tcpFix tcpFixtures
	var httpFix *httpFixture
	var tlsFix tlsFixtures
	if needProbes {
		tcpFix = startTCPFixtures(t)
		httpFix = startHTTPFixture(t)
		tlsFix = startTLSFixtures(t)
	}

	var ctrlSrv *httptest.Server
	if needCtrl {
		ctrlMux := http.NewServeMux()
		ctrlMux.HandleFunc("POST /stop-churn-agent", func(w http.ResponseWriter, _ *http.Request) {
			if churnH != nil && len(churnH.agents) > 0 {
				churnH.agents[0].Stop()
			}
			w.WriteHeader(http.StatusOK)
		})
		ctrlMux.HandleFunc("POST /kill-t406-west", func(w http.ResponseWriter, _ *http.Request) {
			if t406H != nil {
				for _, a := range t406H.agents {
					if a.Spec.Name == "node-west" {
						a.Stop()
					}
				}
			}
			w.WriteHeader(http.StatusOK)
		})
		ctrlMux.HandleFunc("GET /http-hits", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			var destHits, countHits, tlsSelfHits int64
			if httpFix != nil {
				destHits = httpFix.DestHits.Load()
				countHits = httpFix.CountHits.Load()
			}
			if tlsFix.SelfSignedHits != nil {
				tlsSelfHits = tlsFix.SelfSignedHits.Load()
			}
			_ = json.NewEncoder(w).Encode(map[string]int64{
				"dest":     destHits,
				"count":    countHits,
				"tls_self": tlsSelfHits,
			})
		})
		ctrlSrv = httptest.NewServer(ctrlMux)
		t.Cleanup(ctrlSrv.Close)
	}

	edgeTmpDir := t.TempDir()

	args := []string{
		"--test",
		"--test-concurrency=1",
		"--test-reporter=spec",
	}
	switch uiTier {
	case "":
		args = append(args, "e2e/ui_tier1_2_test.mjs", "e2e/ui_tier3_4_test.mjs")
	case "1":
		args = append(args, "--test-name-pattern=^(Tier 1 UI|T1-)", "e2e/ui_tier1_2_test.mjs")
	case "2":
		args = append(args, "--test-name-pattern=^(Tier 2 UI|T2-)", "e2e/ui_tier1_2_test.mjs")
	case "3":
		args = append(args, "--test-name-pattern=^(Tier 3|T3-)", "e2e/ui_tier3_4_test.mjs")
	case "4":
		args = append(args, "--test-name-pattern=^(Tier 4|T4-)", "e2e/ui_tier3_4_test.mjs")
	}

	cmd := exec.Command(nodeBin, args...)
	cmd.Dir = repoRoot
	env := append(os.Environ(),
		"DOG_E2E_BASE_URL="+mainH.BaseURL,
		"DOG_E2E_ADMIN_TOKEN="+mainH.AdminToken,
		"DOG_E2E_TMP_DIR="+edgeTmpDir,
	)
	if customNetH != nil {
		env = append(env, "DOG_E2E_CUSTOM_NET_URL="+customNetH.BaseURL)
	}
	if legacyTitleH != nil {
		env = append(env, "DOG_E2E_LEGACY_TITLE_URL="+legacyTitleH.BaseURL)
	}
	if zeroNodeH != nil {
		env = append(env, "DOG_E2E_ZERO_NODE_URL="+zeroNodeH.BaseURL)
	}
	if lowRLH != nil {
		env = append(env, "DOG_E2E_LOW_RL_URL="+lowRLH.BaseURL)
	}
	if churnH != nil {
		env = append(env, "DOG_E2E_CHURN_URL="+churnH.BaseURL)
	}
	if t406H != nil {
		env = append(env, "DOG_E2E_T406_URL="+t406H.BaseURL)
	}
	if policyH != nil {
		env = append(env, "DOG_E2E_POLICY_URL="+policyH.BaseURL)
	}
	if ctrlSrv != nil {
		env = append(env, "DOG_E2E_CTRL_URL="+ctrlSrv.URL)
	}
	if needProbes {
		env = append(env,
			"DOG_E2E_TCP_OPEN_PORT="+strconv.Itoa(tcpFix.OpenPort),
			"DOG_E2E_TCP_CLOSED_PORT="+strconv.Itoa(tcpFix.ClosedPort),
			"DOG_E2E_HTTP_URL="+httpFix.Server.URL,
			"DOG_E2E_TLS_SELF_URL="+tlsFix.SelfSignedURL,
			"DOG_E2E_TLS_EXPIRED_URL="+tlsFix.ExpiredURL,
			"DOG_E2E_TLS_WRONGSAN_URL="+tlsFix.WrongSANURL,
		)
	}
	cmd.Env = env

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	runErr := cmd.Run()
	outputStr := strings.TrimSpace(out.String())
	if outputStr != "" {
		t.Logf("node --test output:\n%s", outputStr)
	}
	if runErr != nil {
		t.Fatalf("UI E2E suite failed: %v", runErr)
	}
}
