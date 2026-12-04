// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const email = "subscriber@example.org"

func TestSetupChecksAndPinsTheCursorExecutable(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("CodexBar CLI is supported on macOS and Linux")
	}
	dir := t.TempDir()
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	executable := filepath.Join(bin, "codexbar-checked")
	alias := filepath.Join(bin, "codexbar")
	now := time.Now().UTC()
	script := func(observed time.Time, quota string) {
		t.Helper()
		data := fmt.Sprintf(`{"provider":"cursor","usage":{"updatedAt":%q,"accountEmail":%q%s}}`,
			observed.Format(time.RFC3339), email, quota)
		if err := os.WriteFile(executable, []byte("#!/bin/sh\n[ \"$1\" != --version ] || exit 0\nprintf %s '"+data+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(executable, alias); err != nil {
		t.Fatal(err)
	}
	const quota = `,"primary":{"usedPercent":23}`
	script(now, "")
	selected, err := SetupCLI(t.Context(), dir, io.Discard)
	resolved, resolveErr := filepath.EvalSymlinks(executable)
	if err != nil || resolveErr != nil || selected != resolved {
		t.Fatalf("selected executable %q, expected %q: %v %v", selected, resolved, err, resolveErr)
	}
	if err := CheckCLI(t.Context(), selected); err == nil {
		t.Fatal("accepted an account without quota")
	}
	script(now.Add(-2*maxSampleAge), quota)
	if err := CheckCLI(t.Context(), selected); err == nil {
		t.Fatal("accepted stale quota")
	}
	script(now, quota)
	if err := CheckCLI(t.Context(), selected); err != nil {
		t.Fatal(err)
	}
	if err := UseCLI(dir, selected); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	_, reports, err := readUsage(t.Context(), dir)
	if err != nil || len(reports) != 1 || *reports[0].Reading.Used != 23 {
		t.Fatalf("background read did not use the checked executable: %v %v", reports, err)
	}
}

func TestDiscoverAndScanOnlyAfterLocalConsent(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("CodexBar CLI is supported on macOS and Linux")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	now := time.Now().UTC().Truncate(time.Second)
	data := fmt.Sprintf(`[{"provider":"cursor","usage":{"updatedAt":%q,"identity":{"providerID":"cursor","accountEmail":%q},
		"primary":{"usedPercent":16,"resetsAt":%q,"windowMinutes":10080},
		"secondary":{"usedPercent":0},"tertiary":{"usedPercent":101}}}]`,
		now.Format(time.RFC3339), email, now.Add(time.Hour).Format(time.RFC3339))
	calls := filepath.Join(dir, "calls")
	t.Setenv("CURSOR_TEST_CALLS", calls)
	script := "#!/bin/sh\n[ \"$1\" != --version ] || exit 0\n[ \"$*\" = 'usage --provider cursor --source auto --format json' ] || exit 2\n" +
		"printf 'query\\n' >> \"$CURSOR_TEST_CALLS\"\nprintf %s '" + data + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "codexbar"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	h := New(dir)
	if accounts, err := h.Discover(ctx); err != nil || len(accounts) != 0 {
		t.Fatalf("ungranted provider discovered: %v %v", accounts, err)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatalf("queried without consent: %v", err)
	}
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: email}
	if err := sharing.Allow(dir, ref, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	accounts, err := h.Discover(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Label != email || accounts[0].HasAPIKey {
		t.Fatalf("incorrect Cursor account: %v %v", accounts, err)
	}
	if next := h.nextPoll; next.IsZero() || !next.Equal(next.Truncate(5*time.Minute)) || time.Until(next) > 5*time.Minute {
		t.Fatalf("Cursor poll is not scheduled at the next five-minute boundary: %v", next)
	}
	batch, err := h.Scan(ctx, nil)
	if err != nil || len(batch.Meters) != 2 || len(batch.Usage) != 0 {
		t.Fatalf("incorrect Cursor readings: %v %v", batch, err)
	}
	first, second := batch.Meters[0], batch.Meters[1]
	if first.Def.Key != "weekly" || *first.Reading.Remaining != 84 ||
		!first.Reading.ResetsAt.Equal(now.Add(time.Hour)) || !first.Reading.CapturedAt.Equal(now) ||
		*second.Reading.Remaining != 100 || second.Reading.ResetsAt != nil {
		t.Fatalf("incorrect used/remaining or window semantics: %v", batch.Meters)
	}
	if _, err := h.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	repeated, err := h.Scan(ctx, batch.Cursors)
	if err != nil || len(repeated.Meters) != 0 {
		t.Fatalf("duplicate quota reading: %v %v", repeated, err)
	}
	if err := sharing.Revoke(dir, ref); err != nil {
		t.Fatal(err)
	}
	repeated, err = h.Scan(ctx, nil)
	if err != nil || len(repeated.Meters) != 0 {
		t.Fatalf("revoked account still reported: %v %v", repeated, err)
	}
	if queries, err := os.ReadFile(calls); err != nil || string(queries) != "query\n" {
		t.Fatalf("expected one quota query: %q %v", queries, err)
	}
}

func TestDecodeRejectsAmbiguousIdentityAndExpiredWindows(t *testing.T) {
	withUsage := `{"provider":"cursor","usage":{"accountEmail":"subscriber@example.org","updatedAt":"2026-12-02T12:00:00Z",
		"primary":{"usedPercent":100,"resetsAt":"2026-12-01T12:00:00Z"},"secondary":{"usedPercent":100},"tertiary":{}}}`
	account, reports, err := decode([]byte(withUsage))
	if err != nil || account.Ref.ExternalID != email || len(reports) != 1 ||
		reports[0].Def.Key != "cursor_models" || *reports[0].Reading.Remaining != 0 {
		t.Fatalf("expected one exhausted, unexpired bucket: %v %v %v", account, reports, err)
	}
	for _, input := range []string{
		strings.Replace(withUsage, email, "", 1),
		strings.Replace(withUsage, `"usage":{`, `"usage":{"identity":{"providerID":"cursor","accountEmail":"different@example.org"},`, 1),
		strings.Replace(withUsage, `"provider":"cursor"`, `"provider":"codex"`, 1),
		"[" + withUsage + "," + withUsage + "]",
		`{"provider":"cursor","error":{"message":"fixture-private-value"}}`,
	} {
		if _, _, err := decode([]byte(input)); err == nil || strings.Contains(err.Error(), "fixture-private-value") {
			t.Errorf("response was accepted or details were leaked: %v", err)
		}
	}
}
