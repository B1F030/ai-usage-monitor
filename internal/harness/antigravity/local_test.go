// SPDX-License-Identifier: SUL-1.0

package antigravity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const quotaSummaryFixture = `{
  "response": {
    "groups": [
      {"displayName": "Gemini Models", "buckets": [
        {"bucketId": "gemini-5h", "displayName": "5-hour", "remainingFraction": 0.86, "resetTime": "2027-01-01T00:00:00Z"},
        {"bucketId": "gemini-weekly", "displayName": "Weekly", "remainingFraction": 0.55, "resetTime": "2027-01-05T00:00:00Z"}
      ]},
      {"displayName": "Claude and GPT models", "buckets": [
        {"bucketId": "3p-5h", "remainingFraction": 1, "resetTime": "2027-01-01T00:00:00Z"},
        {"bucketId": "3p-weekly", "remainingFraction": 0.4, "resetTime": "2027-01-05T00:00:00Z"},
        {"bucketId": "disabled", "remainingFraction": 0.1, "disabled": true}
      ]}
    ]
  }
}`

func TestParseQuotaSummary(t *testing.T) {
	buckets, err := parseQuotaSummary([]byte(quotaSummaryFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 4 {
		t.Fatalf("got %d buckets, want 4", len(buckets))
	}
	keys := []string{"gemini-5h", "gemini-weekly", "3p-5h", "3p-weekly"}
	for i, want := range keys {
		if buckets[i].Key != want {
			t.Errorf("bucket %d key = %q, want %q", i, buckets[i].Key, want)
		}
	}
	if got := *buckets[0].Remaining; got != 0.86 {
		t.Errorf("gemini-5h remaining = %v, want 0.86", got)
	}
	if buckets[1].Reset == nil || !buckets[1].Reset.Equal(time.Date(2027, 1, 5, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("gemini-weekly reset = %v", buckets[1].Reset)
	}
}

func TestParseQuotaSummaryNormalizesThirdParty(t *testing.T) {
	body := `{"groups":[{"buckets":[{"bucketId":"third-party-5h","remainingFraction":0.5}]}]}`
	buckets, err := parseQuotaSummary([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 || buckets[0].Key != "3p-5h" {
		t.Fatalf("buckets = %+v, want 3p-5h", buckets)
	}
}

func TestParseIdentity(t *testing.T) {
	email, plan, err := parseIdentity([]byte(`{"userStatus":{"email":"Ops@Example.com","userTier":{"name":"Pro"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if email != "Ops@Example.com" || plan != "Pro" {
		t.Fatalf("email=%q plan=%q", email, plan)
	}
}

func TestParseAntigravityProcesses(t *testing.T) {
	output := strings.Join([]string{
		`  101 /Applications/Antigravity IDE.app/Contents/Resources/app/extensions/antigravity/bin/language_server --csrf_token ide-token --extension_server_port 64123 --extension_server_csrf_token extension-token`,
		`  202 /usr/bin/some-other-process language_server`,
		`  303 /Applications/Antigravity.app/Contents/Resources/bin/language_server_macos_arm64 --app_data_dir antigravity`,
	}, "\n")
	processes := parseAntigravityProcesses(output)
	if len(processes) != 2 {
		t.Fatalf("got %d processes, want 2", len(processes))
	}
	if processes[0].PID != 101 || processes[0].CSRFToken != "ide-token" || processes[0].ExtensionPort != 64123 ||
		processes[0].ExtensionCSRFToken != "extension-token" {
		t.Errorf("process = %+v", processes[0])
	}
	if processes[1].CSRFToken != "" {
		t.Errorf("desktop app token = %q, want empty", processes[1].CSRFToken)
	}
}

func TestFlagValue(t *testing.T) {
	if got := flagValue(`language_server --csrf_token=abc --x 1`, "--csrf_token"); got != "abc" {
		t.Errorf("flagValue = %q, want abc", got)
	}
	if got := flagValue(`language_server --csrf_token "quoted"`, "--csrf_token"); got != "quoted" {
		t.Errorf("flagValue quoted = %q, want quoted", got)
	}
}

func TestParseLsofPorts(t *testing.T) {
	output := strings.Join([]string{
		"language_se 101 user 12u IPv4 0x1 0t0 TCP 127.0.0.1:64123 (LISTEN)",
		"language_se 101 user 13u IPv6 0x2 0t0 TCP [::1]:64124 (LISTEN)",
	}, "\n")
	ports := parseLsofPorts(output)
	if len(ports) != 2 || ports[0] != 64123 || ports[1] != 64124 {
		t.Fatalf("ports = %v", ports)
	}
}

func TestFetchLocalSnapshot(t *testing.T) {
	var paths []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("X-Codeium-Csrf-Token") != "local-token" {
			t.Errorf("missing CSRF token header")
		}
		if r.Header.Get("Connect-Protocol-Version") != "1" {
			t.Errorf("missing Connect protocol header")
		}
		switch r.URL.Path {
		case quotaSummaryPath:
			var body struct {
				ForceRefresh bool `json:"forceRefresh"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.ForceRefresh {
				t.Errorf("unexpected quota request body: %v", err)
			}
			_, _ = w.Write([]byte(quotaSummaryFixture))
		case userStatusPath:
			_, _ = w.Write([]byte(`{"userStatus":{"email":"Ops@Example.com","userTier":{"name":"Pro"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("test server port %q: %v", parsed.Port(), err)
	}
	snap, err := fetchLocalSnapshot(context.Background(), localEndpoint{Scheme: "https", Port: port, Token: "local-token"})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Email != "ops@example.com" || len(snap.Buckets) != 4 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(paths) != 2 || paths[0] != quotaSummaryPath || paths[1] != userStatusPath {
		t.Errorf("paths = %v", paths)
	}
}

func TestGrantChecks(t *testing.T) {
	now := time.Now()
	all := sharing.Set{{ProviderID: ID, ExternalID: sharing.AllLocalAccounts}: now}
	if !hasAllLocalGrant(all) {
		t.Fatal("provider-wide grant not recognized")
	}
	one := sharing.Set{{ProviderID: ID, ExternalID: "ops@example.com"}: now}
	if hasAllLocalGrant(one) {
		t.Fatal("account grant treated as provider-wide")
	}
	if !hasProviderGrant(one) || hasProviderGrant(sharing.Set{}) {
		t.Fatal("provider grant check is wrong")
	}
}

func TestLocalReports(t *testing.T) {
	remaining := 0.75
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	snap := localSnapshot{
		Email: "ops@example.com", FetchedAt: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC),
		Buckets: []localBucket{{Key: "gemini-5h", Remaining: &remaining, Reset: &reset}},
	}
	reports := localReports(agentlink.AccountRef{ProviderID: ID, ExternalID: "ops@example.com"}, snap)
	if len(reports) != 1 {
		t.Fatalf("got %d reports", len(reports))
	}
	report := reports[0]
	if report.Def.Unit != "percent" || report.Def.ResetKind != "fixed" {
		t.Errorf("def = %+v", report.Def)
	}
	if report.Reading.Remaining == nil || *report.Reading.Remaining != 75 {
		t.Errorf("remaining = %v", report.Reading.Remaining)
	}
	if report.Reading.Source != "api" || !report.Reading.CapturedAt.Equal(snap.FetchedAt) {
		t.Errorf("reading = %+v", report.Reading)
	}
}

// TestProbeLocalFindsRunningClient runs this test binary as a process named
// language_server under an antigravity path, so process discovery, lsof and
// the loopback request are exercised together.
func TestProbeLocalFindsRunningClient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process discovery uses ps and lsof")
	}
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("ps is unavailable")
	}
	if _, err := os.Stat("/usr/sbin/lsof"); err != nil {
		if _, err := os.Stat("/usr/bin/lsof"); err != nil {
			t.Skip("lsof is unavailable")
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "antigravity", "bin", "language_server")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(executable, link); err != nil {
		t.Skipf("cannot create a process link: %v", err)
	}
	command := exec.Command(link, "-test.run=TestFakeLanguageServerChild", "--", "--csrf_token", "fake-token") //nolint:gosec // test helper
	command.Env = append(os.Environ(), "AUM_FAKE_LANGUAGE_SERVER=1")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	}()

	deadline := time.Now().Add(10 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		snap, err := probeLocal(context.Background())
		if err == nil {
			if snap.Email != "ops@example.com" || len(snap.Buckets) != 4 {
				t.Fatalf("snapshot = %+v", snap)
			}
			return
		}
		last = err
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("probe did not read the test client: %v", last)
}

func TestFakeLanguageServerChild(t *testing.T) {
	if os.Getenv("AUM_FAKE_LANGUAGE_SERVER") != "1" {
		t.Skip("helper process")
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Codeium-Csrf-Token") != "fake-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case quotaSummaryPath:
			_, _ = w.Write([]byte(quotaSummaryFixture))
		case userStatusPath:
			_, _ = w.Write([]byte(`{"userStatus":{"email":"ops@example.com","userTier":{"name":"Pro"}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	select {}
}
