// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func TestAppHookReadsOnlyGrantedFreshCursorQuota(t *testing.T) {
	data, err := os.ReadFile("testdata/codexbar-usage-updated.json")
	if err != nil {
		t.Fatal(err)
	}
	var payload appUsage
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := saveSettings(dir, settings{HookConfig: filepath.Join(dir, "codexbar.json")}); err != nil {
		t.Fatal(err)
	}
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: email}
	now := payload.Timestamp.Add(time.Second)
	if err := AcceptAppUsage(dir, bytes.NewReader(data), now); err == nil {
		t.Fatal("stored quota without Cursor consent")
	}
	if err := sharing.Allow(dir, ref, payload.Timestamp); err != nil {
		t.Fatal(err)
	}
	for _, input := range [][]byte{
		bytes.ReplaceAll(data, []byte(`"cursor"`), []byte(`"claude"`)),
		bytes.ReplaceAll(data, []byte(email), []byte("")),
		append([]byte{}, make([]byte, maxHookEvent+1)...),
	} {
		if err := AcceptAppUsage(dir, bytes.NewReader(input), now); err == nil {
			t.Fatal("stored an invalid callback")
		}
	}
	if err := AcceptAppUsage(dir, bytes.NewReader(data), payload.Timestamp.Add(appEventMaxAge+time.Second)); err == nil {
		t.Fatal("stored an expired callback")
	}
	data = bytes.Replace(data, []byte(`"event":`), []byte(`"ignored":"fixture-not-for-storage","event":`), 1)
	if err := AcceptAppUsage(dir, bytes.NewReader(data), now); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, appUsageFile))
	if err != nil || bytes.Contains(stored, []byte("fixture-not-for-storage")) {
		t.Fatalf("stored unexpected callback data: %v", err)
	}
	account, reports, err := loadAppUsage(dir, now)
	if err != nil || account.Ref != ref || len(reports) != 2 || reports[0].Def.Key != "weekly" ||
		*reports[0].Reading.Remaining != 75 || reports[1].Def.Key != "cursor_models" || *reports[1].Reading.Used != 80 {
		t.Fatalf("incorrect Cursor App quota: %v %v %v", account, reports, err)
	}
	if err := sharing.Revoke(dir, ref); err != nil {
		t.Fatal(err)
	}
	harness := New(dir)
	if accounts, err := harness.Discover(context.Background()); err != nil || len(accounts) != 0 {
		t.Fatalf("revoked App account rediscovered: %v %v", accounts, err)
	}
}

func TestAppHookOptInAndUninstallPreserveOtherRules(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "codexbar.json")
	t.Setenv("CODEXBAR_CONFIG", path)
	existing := []byte(`{"version":1,"providers":[{"id":"codex","enabled":false}],"hooks":{"enabled":false,"events":[{"id":"another","enabled":true}]}}`)
	if err := os.WriteFile(path, existing, 0600); err != nil {
		t.Fatal(err)
	}
	if err := EnableAppHook(dir, filepath.Join(dir, "aum-agent")); err == nil {
		t.Fatal("enabling the Cursor rule also enabled a paused unrelated hook")
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, existing) {
		t.Fatal("failed setup changed CodexBar settings")
	}
	existing = bytes.Replace(existing, []byte(`"enabled":false,"events"`), []byte(`"enabled":true,"events"`), 1)
	if err := os.WriteFile(path, existing, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := EnableAppHook(dir, filepath.Join(dir, "aum-agent")); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := os.ReadFile(path); bytes.Count(got, []byte(hookID(dir))) != 1 || !bytes.Contains(got, []byte(`"another"`)) {
		t.Fatal("setup duplicated the Cursor hook or removed an existing hook")
	}
	if err := RemoveAppHook(dir); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); bytes.Contains(got, []byte(hookID(dir))) || !bytes.Contains(got, []byte(`"another"`)) ||
		!bytes.Contains(got, []byte(`"codex"`)) {
		t.Fatal("uninstall did not isolate the Cursor hook")
	}
}
