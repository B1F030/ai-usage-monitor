// SPDX-License-Identifier: SUL-1.0

package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserServiceEscapesPathsAndStartsAgent(t *testing.T) {
	exe := "/home/QA & Engineering/User 50%/ai-monitor-agent"
	settings := []serviceSetting{{"CODEX_HOME", "/home/QA & Engineering/User 50%/.codex"}}
	label := userService + serviceProfile(filepath.Join("reporting", strings.Repeat("a", 64), "ai-monitor-agent"))
	plist := launchAgent(label, exe, "/data", settings)
	decoder := xml.NewDecoder(strings.NewReader(plist))
	var parsed struct {
		Dictionary struct {
			Strings  []string `xml:"string"`
			Programs []string `xml:"array>string"`
		} `xml:"dict"`
	}
	if err := decoder.Decode(&parsed); err != nil {
		t.Fatal(err)
	}
	if strings.Join(parsed.Dictionary.Programs, "|") != exe+"|run" || parsed.Dictionary.Strings[0] != userService+"-"+strings.Repeat("a", 64) {
		t.Fatal(parsed)
	}
	unit := systemdUnit(exe, settings)
	for _, want := range []string{`ExecStart=":/home/QA & Engineering/User 50%%/ai-monitor-agent" run`, `Environment="CODEX_HOME=/home/QA & Engineering/User 50%%/.codex"`, "Restart=always", "WantedBy=default.target"} {
		if !strings.Contains(unit, want) {
			t.Errorf("missing %s in service", want)
		}
	}
}

func TestAntigravityInstallerOwnsOnlyItsStatusLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".gemini", "antigravity-cli", "settings.json")
	if err := configureAntigravity(path, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected settings file", err)
	}
	if err := configureAntigravity(path, false); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := configureAntigravity(path, false); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(original, second) {
		t.Fatal("not idempotent", err)
	}
	if err := configureAntigravity(path, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if json.Unmarshal(raw, &saved) != nil || len(saved) != 0 {
		t.Fatal("agent status line was not removed")
	}
	custom := []byte(`{"theme":"dark","statusLine":{"command":"other"}}`)
	if err := os.WriteFile(path, custom, 0600); err != nil {
		t.Fatal(err)
	}
	if err := configureAntigravity(path, false); err == nil {
		t.Fatal("overwrote a custom status line")
	}
	if err := configureAntigravity(path, true); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, custom) {
		t.Fatal("custom settings changed", err)
	}
}
