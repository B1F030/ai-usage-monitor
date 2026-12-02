// SPDX-License-Identifier: SUL-1.0

package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func TestRestoreOnlyEachProfilesOwnStatusline(t *testing.T) {
	data := t.TempDir()
	a, b, c := t.TempDir(), t.TempDir(), t.TempDir()
	for dir, command := range map[string]string{a: "echo first", b: "echo second", c: "echo third"} {
		raw, _ := json.Marshal(map[string]any{"theme": "dark", "statusLine": map[string]string{"type": "command", "command": command}})
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", a+","+b+","+c)
	h := New(t.TempDir(), data)
	if err := h.Install(filepath.Join(data, "ai-monitor-agent")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c, "settings.json"), []byte(`{"statusLine":{"type":"command","command":"echo new"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.Uninstall(); err != nil {
		t.Fatal(err)
	}
	for dir, command := range map[string]string{a: "echo first", b: "echo second", c: "echo new"} {
		got := readJSONMap(t, filepath.Join(dir, "settings.json"))["statusLine"]
		if !reflect.DeepEqual(got, map[string]any{"type": "command", "command": command}) {
			t.Fatalf("profile restore: %v, expected %s", got, command)
		}
	}
}

func TestSwitchedLoginCannotClaimExistingClaudeSession(t *testing.T) {
	dir, data := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	changeLogin := func(id string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"oauthAccount": map[string]string{"accountUuid": id}})
		if err := os.WriteFile(filepath.Join(dir, ".claude.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := sharing.Allow(data, agentlink.AccountRef{ProviderID: "claude", ExternalID: id}, time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	capture := func(session string) bool {
		raw, _ := json.Marshal(map[string]any{"transcript_path": filepath.Join(dir, "projects", session+".jsonl"), "rate_limits": map[string]any{"five_hour": map[string]any{"used_percentage": 10, "resets_at": 2000000000}}})
		return captureStatusline(data, raw)
	}
	changeLogin("login-a")
	if !capture("first") {
		t.Fatal("no initial capture")
	}
	changeLogin("login-b")
	if capture("first") {
		t.Fatal("old session reattributed")
	}
	if !capture("second") {
		t.Fatal("new login cannot report new session")
	}
}
