// SPDX-License-Identifier: SUL-1.0

package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const usageFixture = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
 {"buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.43,"reset_time":"2099-01-02T00:00:00Z"},
 {"id":"gemini-5h","window":"5h","remaining_fraction":0}]},
 {"buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1},{"id":"3p-weekly","window":"weekly","remaining_fraction":1}]}
]}}}`

func TestUsageBuckets(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		count    int
	}{
		{"SUCCESS", "FAILED", 0}, {"usage", "login", 0}, {"2099-", "2001-", 3},
		{"0.43", "1.1", 3}, {"0.43", "null", 3}, {"0.43", "0.43,\"disabled\":true", 3},
		{"gemini-5h", "3p-5h", 0}, {"gemini-5h", "unknown", 3}, {`"window":"weekly"`, `"window":"5h"`, 0},
	} {
		raw := strings.Replace(usageFixture, tc.from, tc.to, 1)
		if n := len(cliBuckets([]byte(raw), time.Now())); n != tc.count {
			t.Errorf("replacing %q with %q returned %d buckets", tc.from, tc.to, n)
		}
	}
}

func TestCLIPoll(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX command fixture")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("GEMINI_API_KEY", "fixture")
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	put(".local/bin/agy", `#!/bin/sh
test -z "$GEMINI_API_KEY" || exit 2
echo "$*" >> "$HOME/calls"
case "$*" in
 --version) cat "$HOME/version" ;;
 "login --status") cat "$HOME/status" ;;
 "usage --json")
  if test -e "$HOME/switch"; then echo 'Signed in as switched@example.org (Google OAuth).' > "$HOME/status"; fi
  cat "$HOME/usage" ;;
 *) exit 3 ;;
esac
`)
	put("usage", usageFixture)
	put("version", "1.6.1")
	put("status", "Signed in as User@example.org (Google OAuth).\n")
	h := New(home)
	h.probeAt = time.Now()
	h.probeErr = errClientNotRunning
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: "user@example.org"}
	cfg := agentlink.AgentConfig{Accounts: []agentlink.AccountConfig{{Ref: ref, Status: "active"}}}
	ctx := context.Background()
	if r, err := h.Poll(ctx, cfg); err != nil || len(r) != 0 {
		t.Fatal("poll without consent")
	}
	if _, err := os.Stat(filepath.Join(home, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("CLI invoked without consent")
	}
	wildcard := agentlink.AccountRef{ProviderID: ID, ExternalID: sharing.AllLocalAccounts}
	if err := sharing.Allow(home, wildcard, time.Now()); err != nil {
		t.Fatal(err)
	}
	a, err := h.Discover(ctx)
	if err != nil || len(a) != 1 || a[0].Ref != ref {
		t.Fatal(a, err)
	}
	r, err := h.Poll(ctx, cfg)
	if err != nil || len(r) != 4 || h.LastPoll().Result != "cli" {
		t.Fatal(r, err)
	}
	for _, report := range r {
		if report.Account != ref || report.Reading.Source != "api" || !report.Reading.CapturedAt.Equal(h.LastPoll().At) {
			t.Fatal(report)
		}
	}
	if r[0].Reading.ResetsAt != nil || *r[2].Reading.Remaining != 0 || *r[3].Reading.Remaining != 43 || r[3].Reading.ResetsAt == nil {
		t.Fatal("incorrect values")
	}
	if err := sharing.Revoke(home, wildcard); err != nil {
		t.Fatal(err)
	}
	if err := sharing.Allow(home, ref, time.Now()); err != nil {
		t.Fatal(err)
	}
	put("calls", "")
	assertFailure := func(reason string) {
		t.Helper()
		reports, err := h.Poll(ctx, cfg)
		if err == nil || len(reports) != 0 || !h.LastPoll().Valid() || h.LastPoll().Result != reason || strings.Contains(err.Error(), "private") {
			t.Fatal(err, h.LastPoll())
		}
	}
	put("version", "1.5.21")
	assertFailure("cli_unsupported")
	put("version", "1.5.22")
	put("status", "private error")
	assertFailure("cli_login")
	put("status", "Signed in as another@example.org (Google OAuth).")
	assertFailure("account_unavailable")
	put("status", "Signed in as user@example.org (Google OAuth).")
	if reports, err := h.Poll(ctx, agentlink.AgentConfig{}); err != nil || len(reports) > 0 || h.LastPoll() != nil {
		t.Fatal("unexpected poll for a disabled account")
	}
	calls, err := os.ReadFile(filepath.Join(home, "calls"))
	if err != nil || strings.Contains(string(calls), "usage") {
		t.Fatal("unauthorized usage query", err)
	}
	put("switch", "")
	assertFailure("cli_changed")
	h.probeErr = nil
	h.probeSnap = localSnapshot{Email: ref.ExternalID, FetchedAt: time.Now(), Buckets: []localBucket{{Key: "gemini-5h", Remaining: new(0.4)}}}
	if reports, err := h.Poll(ctx, cfg); err != nil || len(reports) != 1 || h.LastPoll().Result != "desktop" {
		t.Fatal("fallback", err)
	}
	put("status", "Signed in as user@example.org (Google OAuth).")
	put("calls", "")
	put("version", "1.5.21")
	if _, err := h.Capture(strings.NewReader(`{"product":"antigravity","email":"user@example.org","quota":{"3p-weekly":{"remaining_fraction":1}}}`), time.Now()); err != nil {
		t.Fatal(err)
	}
	if reports, err := h.Poll(ctx, cfg); err != nil || len(reports) > 0 || h.LastPoll() != nil {
		t.Fatal("fresh status line ignored")
	}
	calls, err = os.ReadFile(filepath.Join(home, "calls"))
	if err != nil || len(calls) != 0 {
		t.Fatal("queried despite recent status line")
	}
}
