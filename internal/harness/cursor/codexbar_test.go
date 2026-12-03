// SPDX-License-Identifier: SUL-1.0

package cursor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestPrepareCLIUsesExistingInstallation(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Cursor reporting is supported on macOS and Linux")
	}
	home := t.TempDir()
	pathDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", pathDir)
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(pathDir, "codexbar"), "#!/bin/sh\nexit 1\n")
	userCLI := filepath.Join(home, ".local", "lib", "codexbar-cli", codexBarBinary)
	if runtime.GOOS == "darwin" {
		userCLI = filepath.Join(home, "Applications", "CodexBar.app", "Contents", "Helpers", codexBarBinary)
	}
	write(userCLI, "#!/bin/sh\n[ \"$1\" = --version ]\n")
	got, err := findCLI(t.Context(), dataDir)
	if err != nil || got != userCLI {
		t.Fatalf("findCLI() = %q, %v; want %q", got, err, userCLI)
	}
	if err := PrepareCLI(t.Context(), dataDir, io.Discard); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(dataDir); err != nil || len(entries) != 0 {
		t.Fatalf("existing CLI should not trigger installation: %v, %v", entries, err)
	}
}

func TestCodexBarInstallLocations(t *testing.T) {
	home, dataDir := t.TempDir(), t.TempDir()
	for platform, want := range map[string][]string{
		"darwin": {
			"/Applications/CodexBar.app/Contents/Helpers/CodexBarCLI",
			"/opt/homebrew/bin/codexbar",
			filepath.Join(home, "Applications", "CodexBar.app", "Contents", "Helpers", codexBarBinary),
		},
		"linux": {
			"/home/linuxbrew/.linuxbrew/bin/codexbar",
			filepath.Join(home, ".local", "lib", "codexbar-cli", codexBarBinary),
		},
	} {
		got := cliCandidates(dataDir, home, platform)
		for _, name := range append(want, managedCLI(dataDir)) {
			if !slices.Contains(got, name) {
				t.Errorf("%s discovery omitted %s", platform, name)
			}
		}
	}
	if _, err := pinnedAsset("windows", "amd64"); err == nil {
		t.Fatal("Windows should not have a Cursor CLI bootstrap asset")
	}
}

func TestVerifiedCodexBarArchivePreservesResources(t *testing.T) {
	const resource = "CodexBar_CodexBarCore.bundle/Contents/Info.plist"
	const content = "resource contents"
	data := codexBarTar(t, []tar.Header{
		{Name: codexBarBinary, Typeflag: tar.TypeReg, Size: 3},
		{Name: "codexbar", Typeflag: tar.TypeSymlink, Linkname: codexBarBinary},
		{Name: resource, Typeflag: tar.TypeReg, Size: int64(len(content))},
	}, []string{"exe", "", content})
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := verifyCLIArchive(bytes.NewReader(data), io.Discard, digest); err != nil {
		t.Fatal(err)
	}
	if err := verifyCLIArchive(bytes.NewReader(data), io.Discard, "wrong"); err == nil {
		t.Fatal("accepted a mismatched archive")
	}
	dir := t.TempDir()
	if err := extractCLI(bytes.NewReader(data), dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, resource))
	if err != nil || string(got) != content {
		t.Fatalf("resource contents = %q, %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dir, codexBarBinary)); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0100 == 0) {
		t.Fatalf("executable missing or not runnable: %v", err)
	}
	for _, entry := range []tar.Header{
		{Name: "../outside", Typeflag: tar.TypeReg},
		{Name: "codexbar", Typeflag: tar.TypeSymlink, Linkname: "../outside"},
	} {
		data := codexBarTar(t, []tar.Header{entry}, []string{""})
		if err := extractCLI(bytes.NewReader(data), dir); err == nil {
			t.Errorf("accepted unsafe %q", entry.Name)
		}
	}
}

func codexBarTar(t *testing.T, headers []tar.Header, contents []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for i, header := range headers {
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if contents[i] != "" {
			if _, err := io.WriteString(tw, contents[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
