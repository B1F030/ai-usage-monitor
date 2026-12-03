// SPDX-License-Identifier: SUL-1.0

//go:build darwin || linux

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/harness/cursor"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

func TestUninstallOwnsOnlyAgentFilesAndHooks(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(home, ".config")
	bin := filepath.Join(home, ".local", "bin")
	docs := filepath.Join(home, ".local", "share", "ai-monitor-agent")
	data := filepath.Join(config, "ai-monitor-agent")
	claude := filepath.Join(home, ".claude")
	anti := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
	legacy := filepath.Join(bin, "ai-monitor-agent")
	originalAgent := filepath.Join(bin, "aicm-agent")
	newAgent := filepath.Join(bin, version.AgentBinary)
	previousName := filepath.Join(bin, version.AgentDataDir)
	newData := filepath.Join(config, version.AgentDataDir)
	profile := filepath.Join(docs, "reporting", strings.Repeat("a", 64))
	gone := filepath.Join(docs, "reporting", strings.Repeat("b", 64), "ai-monitor-agent")
	custom := filepath.Join(home, "shared-app-data")
	t.Setenv("CLAUDE_CONFIG_DIR", "")

	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := func(exe, command string) string {
		out, err := json.Marshal(map[string]any{
			"statusLine": map[string]string{"type": "command", "command": "'" + exe + "' " + command},
			"unrelated":  "keep",
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	write(legacy, "old executable")
	write(originalAgent, "original executable")
	write(newAgent, "renamed executable")
	write(previousName, "previous standalone executable")
	write(filepath.Join(newData, "machine.token"), "fixture-token")
	write(filepath.Join(docs, "LICENSE"), "notice")
	write(filepath.Join(data, "machine.token"), "fixture-token")
	write(filepath.Join(profile, "spool", "events"), "pending fixture")
	write(filepath.Join(profile, cursor.ManagedCLIDirectory, "CodexBarCLI"), "managed Cursor helper")
	for _, version := range []string{"1", "2", ".stage-pending"} {
		write(filepath.Join(profile, updateDirectory, version, "ai-monitor-agent"), "managed worker")
	}
	write(filepath.Join(claude, "settings.json"), wrapper(legacy, "statusline"))
	write(filepath.Join(data, "claude-statuslines", fmt.Sprintf("%x.json", sha256.Sum256([]byte(claude)))), `{"type":"command","command":"original-statusline"}`)
	write(anti, wrapper(gone, "antigravity-statusline"))
	for _, path := range []string{
		filepath.Join(bin, "codex"), filepath.Join(bin, "codexbar"), filepath.Join(home, ".codex", "auth.json"),
		filepath.Join(claude, "credentials"), filepath.Join(docs, "notes"), filepath.Join(custom, "other-app"),
	} {
		write(path, "keep")
	}
	if err := (agent.Config{HubURL: "https://example.test", OrgID: "org", HubPublicKey: "test"}).Save(custom); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(custom, "machine.token"), "fixture-token")
	write(filepath.Join(custom, "claude-sessions", "session.json"), "fixture-session")
	write(filepath.Join(custom, "agent.log"), "fixture-log")
	write(filepath.Join(custom, cursor.ManagedCLIDirectory, "CodexBarCLI"), "managed Cursor helper")

	for pass := range 2 {
		paths, err := findInstallations(home, config, "", custom)
		if err != nil {
			t.Fatal(err)
		}
		if pass == 0 {
			for _, version := range []string{"1", "2", ".stage-pending"} {
				exe := filepath.Join(profile, updateDirectory, version, "ai-monitor-agent")
				if paths.executables[exe] != profile {
					t.Fatalf("managed updater worker was not discovered: %s", version)
				}
			}
		}
		if err := restoreStatuslines(paths, home, home); err != nil {
			t.Fatal(err)
		}
		if err := removeInstallations(paths); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{legacy, originalAgent, newAgent, previousName, newData, data, profile, filepath.Join(docs, "LICENSE"),
		filepath.Join(custom, "machine.token"), filepath.Join(custom, "claude-sessions"), filepath.Join(custom, "agent.log"), filepath.Join(custom, cursor.ManagedCLIDirectory)} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("agent artifact remains at %s: %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(bin, "codex"), filepath.Join(bin, "codexbar"), filepath.Join(home, ".codex", "auth.json"),
		filepath.Join(claude, "credentials"), filepath.Join(docs, "notes"), filepath.Join(custom, "other-app"),
	} {
		if content, err := os.ReadFile(path); err != nil || string(content) != "keep" {
			t.Fatalf("unrelated path changed: %s", path)
		}
	}
	if content, _ := os.ReadFile(filepath.Join(claude, "settings.json")); !strings.Contains(string(content), "original-statusline") ||
		!strings.Contains(string(content), "unrelated") {
		t.Fatal("Claude's original status line and other settings were not preserved")
	}
	if content, _ := os.ReadFile(anti); strings.Contains(string(content), "statusLine") || !strings.Contains(string(content), "unrelated") {
		t.Fatal("Antigravity's stale wrapper was not removed independently of package files")
	}
}

func TestUninstallRejectsRedirectedInstallationDirectory(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(home, ".local")
	if err := os.Mkdir(local, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(local, "share")); err != nil {
		t.Fatal(err)
	}
	if _, err := findInstallations(home, home, "", ""); err == nil {
		t.Fatal("uninstall should refuse a linked directory")
	}
}

func TestUninstallStopsOnlyOwnedProcesses(t *testing.T) {
	if os.Getenv("AICM_UNINSTALL_TEST_PROCESS") == "1" {
		time.Sleep(30 * time.Second)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := func(root string) (*exec.Cmd, <-chan error) {
		t.Helper()
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "ai-monitor-agent")
		if err := os.WriteFile(path, image, 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(path, "-test.run=^TestUninstallStopsOnlyOwnedProcesses$")
		cmd.Env = append(os.Environ(), "AICM_UNINSTALL_TEST_PROCESS=1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		t.Cleanup(func() { _ = cmd.Process.Kill() })
		return cmd, done
	}
	owned, done := start(filepath.Join(root, "official", "bin"))
	_, other := start(filepath.Join(root, "other"))
	if err := stopAgentProcesses(map[string]string{owned.Path: root}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("owned agent process was not stopped")
	}
	select {
	case err := <-other:
		t.Fatalf("the similarly named process was stopped: %v", err)
	default:
	}
}
