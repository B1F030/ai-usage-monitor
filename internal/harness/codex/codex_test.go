// SPDX-License-Identifier: SUL-1.0

package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
)

const testAccountID = "acct_abc123"

// fakeCodexEnv makes the test binary act as a synthetic codex app-server.
const fakeCodexEnv = "AICM_TEST_FAKE_CODEX"

func TestMain(m *testing.M) {
	if os.Getenv(fakeCodexEnv) == "1" {
		fakeCodex()
		return
	}
	os.Exit(m.Run())
}

// fakeCodex answers codex app-server JSON-RPC requests on stdin with canned
// responses until stdin closes.
func fakeCodex() {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for in.Scan() {
		var req struct {
			Method string `json:"method"`
			ID     int    `json:"id"`
			Params struct {
				RefreshToken bool `json:"refreshToken"`
			} `json:"params"`
		}
		if json.Unmarshal(in.Bytes(), &req) != nil {
			continue
		}
		var resp string
		switch req.Method {
		case "initialize":
			resp = `{"jsonrpc":"2.0","id":1,"result":{"userAgent":"fake-codex","codexHome":"/tmp","platformFamily":"unix","platformOs":"macos"}}`
		case "account/rateLimits/read":
			resp = `{"jsonrpc":"2.0","id":2,"result":{"rateLimits":{"primary":{"usedPercent":22,"windowDurationMins":300,"resetsAt":1772636400},"secondary":{"usedPercent":55,"windowDurationMins":10080,"resetsAt":1773223200},"credits":{"hasCredits":true,"unlimited":false,"balance":"7.25"},"planType":"plus"},"accountId":"acct_abc123"}}`
		case "account/read":
			if req.Params.RefreshToken {
				os.Exit(86)
			}
			resp = `{"jsonrpc":"2.0","id":2,"result":{"account":{"type":"chatgpt","email":"test@example.com","planType":"plus"}}}`
		case "account/usage/read":
			resp = `{"jsonrpc":"2.0","id":2,"result":{"summary":{"lifetimeTokens":98765}}}`
		case "initialized":
			continue
		default:
			fmt.Fprintln(os.Stderr, "unexpected RPC")
			os.Exit(87)
		}
		resp = strings.Replace(resp, `"id":1`, `"id":@ID`, 1)
		resp = strings.Replace(resp, `"id":2`, `"id":@ID`, 1)
		resp = strings.Replace(resp, "@ID", strconv.Itoa(req.ID), 1)
		_, _ = os.Stdout.WriteString(resp + "\n")
	}
}

func TestDiscoverGolden(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	token := writeAuth(t, filepath.Join(home, ".codex"))

	h := New(home)
	got, err := h.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	compareGolden(t, got, "testdata/discover.golden.json")

	golden, err := os.ReadFile("testdata/discover.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{token, "secret-access-token", "secret-refresh-token"} {
		if bytes.Contains(golden, []byte(secret)) {
			t.Fatalf("golden contains a credential")
		}
	}
}

func TestRolloutGolden(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	codexHome := filepath.Join(home, ".codex")
	writeAuth(t, codexHome)

	sessionID := "11111111-2222-3333-4444-555555555555"
	day := filepath.Join(codexHome, "sessions", "2026", "03", "04")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(day, "rollout-2026-03-04T10-00-00-"+sessionID+".jsonl")

	lines := []string{
		`{"timestamp":"2026-03-04T10:00:00.000Z","type":"session_meta","payload":{"session_id":"` + sessionID + `","id":"` + sessionID + `","timestamp":"2026-03-04T10:00:00Z","cwd":"/work/project","originator":"codex_cli_rs","cli_version":"0.1.0"}}`,
		`{"timestamp":"2026-03-04T10:00:01.000Z","type":"turn_context","payload":{"model":"gpt-5.1-codex","cwd":"/work/project","approval_policy":"never","sandbox_policy":{"mode":"read-only"}}}`,
		`{"timestamp":"2026-03-04T10:00:02.000Z","type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":{"primary":{"used_percent":5,"window_minutes":300,"resets_in_seconds":18000}}}}`,
		`{"timestamp":"2026-03-04T10:00:03.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1000,"cached_input_tokens":400,"output_tokens":50,"reasoning_output_tokens":10}},"rate_limits":null}}`,
		`{"timestamp":"2026-03-04T10:00:04.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":2000,"cached_input_tokens":800,"output_tokens":100,"reasoning_output_tokens":20}},"rate_limits":{"primary":{"used_percent":12,"window_minutes":300,"resets_at":1772636400},"secondary":{"used_percent":40,"window_minutes":10080,"resets_in_seconds":604800},"credits":{"has_credits":true,"unlimited":false,"balance":"12.5"},"plan_type":"plus"}}}`,
		`{"timestamp":`,
	}
	partial := `{"timestamp":"2026-03-04T10:00:05.000Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":9`
	content := strings.Join(lines, "\n") + "\n" + partial
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	zst := filepath.Join(day, "rollout-2026-03-04T10-00-00-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee.jsonl.zst")
	if err := os.WriteFile(zst, []byte("not a zstd frame"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := New(home)
	batch, err := h.scanRollouts(context.Background(), agentlink.AccountRef{ProviderID: providerID, ExternalID: testAccountID}, nil)
	if err == nil || !strings.Contains(err.Error(), "1 compressed rollouts not supported yet") {
		t.Fatalf("Scan error = %v, want compressed rollouts warning", err)
	}

	compareGolden(t, batch.Usage, "testdata/rollout_usage.golden.json")
	compareGolden(t, batch.Meters, "testdata/rollout_meters.golden.json")

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Cursors[path].Offset >= info.Size() {
		t.Fatalf("cursor offset %d advanced over the partial line (size %d)", batch.Cursors[path].Offset, info.Size())
	}

	again, err := h.scanRollouts(context.Background(), agentlink.AccountRef{ProviderID: providerID, ExternalID: testAccountID}, batch.Cursors)
	if err == nil || !strings.Contains(err.Error(), "compressed rollouts not supported yet") {
		t.Fatalf("second Scan error = %v, want compressed rollouts warning", err)
	}
	if len(again.Usage) != 0 || len(again.Meters) != 0 {
		t.Fatalf("second Scan returned %d events and %d meters, want none", len(again.Usage), len(again.Meters))
	}
}

func TestAppServerPathFindsBundledDesktopApp(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no codex on PATH
	bundle := filepath.Join(t.TempDir(), "ChatGPT.app", "Contents", "Resources", "codex-cli", "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(bundle), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := findAppServer([]string{notExecutable, "/missing/codex", bundle})
	if err != nil || got != bundle {
		t.Fatalf("findAppServer = %q, %v; want %q", got, err, bundle)
	}
	if _, err := findAppServer([]string{notExecutable}); !errors.Is(err, errCodexNotFound) {
		t.Fatalf("findAppServer without an executable = %v, want errCodexNotFound", err)
	}
}

func TestAppServerCandidatesIncludeDesktopAppUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Skip("os.UserHomeDir reads USERPROFILE on Windows")
	}
	want := filepath.Join(home, "Applications", "ChatGPT.app", "Contents", "Resources", "codex-cli", "bin", "codex")
	if !slices.Contains(appServerCandidates(), want) {
		t.Fatalf("candidates do not include %q", want)
	}
}

func TestAppServerGolden(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	home := t.TempDir()
	writeAuth(t, filepath.Join(home, ".codex"))

	// The test binary itself plays codex app-server (see TestMain).
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	name := appServerBin
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(binDir, name), exe, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakeCodexEnv, "1")

	fixed := time.Date(2026, 3, 4, 10, 5, 0, 0, time.UTC)
	h := New(home)
	h.now = func() time.Time { return fixed }
	if got := h.PollInterval(); got != 5*time.Minute {
		t.Fatalf("Codex poll interval = %v, want five minutes", got)
	}

	got, err := h.Poll(context.Background(), agentlink.AgentConfig{Accounts: []agentlink.AccountConfig{{Ref: agentlink.AccountRef{ProviderID: providerID, ExternalID: testAccountID}, Status: "active"}}})
	if err != nil {
		t.Fatalf("Poll: %v", err)
	}
	compareGolden(t, got, "testdata/appserver_meters.golden.json")
}

func writeAuth(t *testing.T, codexHome string) string {
	t.Helper()
	if err := os.MkdirAll(codexHome, 0o755); err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]any{
		"email": "test@example.com",
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id":                testAccountID,
			"chatgpt_plan_type":                 "plus",
			"chatgpt_subscription_active_start": "2026-06-09T08:48:55+00:00",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.RawURLEncoding.EncodeToString([]byte("fake-signature"))
	token := header + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + signature

	auth, err := json.Marshal(map[string]any{
		"OPENAI_API_KEY": nil,
		"tokens": map[string]any{
			"id_token":      token,
			"access_token":  "secret-access-token",
			"refresh_token": "secret-refresh-token",
			"account_id":    testAccountID,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), auth, 0o600); err != nil {
		t.Fatal(err)
	}
	return token
}

func compareGolden(t *testing.T, got any, path string) {
	t.Helper()
	gotJSON, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("marshaling result: %v", err)
	}
	wantJSON, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden: %v", err)
	}
	var gotValue, wantValue any
	if err := json.Unmarshal(gotJSON, &gotValue); err != nil {
		t.Fatalf("decoding result: %v", err)
	}
	if err := json.Unmarshal(wantJSON, &wantValue); err != nil {
		t.Fatalf("decoding golden %s: %v", path, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("golden mismatch for %s\ngot:  %s\nwant: %s", path, gotJSON, wantJSON)
	}
}
