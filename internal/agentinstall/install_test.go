// SPDX-License-Identifier: SUL-1.0

package agentinstall

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleRequiresAuthenticChecksumsForEveryArchitecture(t *testing.T) {
	dir := t.TempDir()
	var manifest strings.Builder
	for _, platform := range platforms {
		name := "ai-monitor-agent-" + platform
		body := []byte("archive for " + platform)
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&manifest, "%x  %s\n", sha256.Sum256(body), name)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(manifest.String()), 0600); err != nil {
		t.Fatal(err)
	}
	bundle, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.manifest != manifest.String() {
		t.Fatal("the served checksum manifest differs from the verified source")
	}
	if err := bundle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ai-monitor-agent-"+platforms[0]), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if tampered, err := Open(dir); err == nil {
		_ = tampered.Close()
		t.Fatal("an archive with a mismatched checksum was accepted")
	}
}
