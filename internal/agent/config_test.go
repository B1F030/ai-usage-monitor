// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/B1F030/ai-usage-monitor/internal/version"
)

func TestDefaultDataDirKeepsExistingPairing(t *testing.T) {
	base := t.TempDir()
	legacy := filepath.Join(base, version.LegacyAgentBinary)
	existing := Config{HubURL: "https://hub.example.test", OrgID: "fixture-org", HubPublicKey: "fixture-key"}
	if err := existing.Save(legacy); err != nil {
		t.Fatal(err)
	}
	got, err := defaultDataDir(base)
	if err != nil || got != legacy {
		t.Fatalf("existing configuration directory = %q, %v", got, err)
	}
	newDir := filepath.Join(base, version.AgentDataDir)
	if _, err := os.Stat(newDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("upgrade created a second data directory: %v", err)
	}
	newBase := t.TempDir()
	got, err = defaultDataDir(newBase)
	if err != nil || got != filepath.Join(newBase, version.AgentDataDir) {
		t.Fatalf("new configuration directory = %q, %v", got, err)
	}
}
