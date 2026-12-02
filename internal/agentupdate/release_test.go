// SPDX-License-Identifier: SUL-1.0

package agentupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testRelease(at time.Time) Release {
	release := Release{Sequence: 12, Version: "test-12", ExpiresAt: at, Archives: make(map[string]string)}
	for _, system := range []string{"darwin", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			release.Archives[ArchiveName(system, arch)] = strings.Repeat("a", 64)
		}
	}
	return release
}

func TestReleaseSignatureAndExpiration(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1234, 0)
	body, err := Sign(testRelease(now.Add(time.Hour)), private)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := Verify(body, public, now); err != nil || release.Sequence != 12 {
		t.Fatalf("valid release was rejected: %v", err)
	}
	tampered := bytes.Replace(body, []byte(`"sequence":12`), []byte(`"sequence":13`), 1)
	if _, err := Verify(tampered, public, now); err == nil {
		t.Fatal("accepted tampered release sequence")
	}
	untrusted := make(ed25519.PublicKey, ed25519.PublicKeySize)
	if _, err := Verify(body, untrusted, now); err == nil {
		t.Fatal("accepted untrusted signing key")
	}
	if _, err := Verify(body, public, now.Add(time.Hour)); err == nil {
		t.Fatal("accepted expired metadata")
	}
}

func TestStageChecksDigestAndExtractsOnlyAgent(t *testing.T) {
	archive := testArchive(t, runtime.GOOS == "windows", ExecutableName())
	hash, err := HashArchive(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	release := testRelease(time.Now().Add(time.Hour))
	name := ArchiveName(runtime.GOOS, runtime.GOARCH)
	release.Archives[name] = hash
	var tampered atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != Path+hash+"/"+name || r.Header.Get("Authorization") != "Bearer test-device" ||
			r.Header.Get("X-AI-Monitor-Org") != "test-org" {
			http.Error(w, "unexpected device request", http.StatusForbidden)
			return
		}
		if tampered.Load() {
			_, _ = w.Write([]byte("changed archive"))
			return
		}
		_, _ = w.Write(archive)
	}))
	defer hub.Close()
	client, err := NewClient(hub.URL, "test-org", "test-device", make(ed25519.PublicKey, ed25519.PublicKeySize))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe, err := client.Stage(t.Context(), release, dir)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(exe); err != nil || string(data) != "expected Agent" {
		t.Fatalf("extracted binary: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "outside")); !os.IsNotExist(err) {
		t.Fatal("archive wrote an unrelated path")
	}
	tampered.Store(true)
	if _, err := client.Stage(t.Context(), release, t.TempDir()); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected hash verification failure, got %v", err)
	}
}

func TestAgentUpdateDoesNotFollowRedirect(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("Agent followed a redirected update URL")
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer hub.Close()
	client, err := NewClient(hub.URL, "test-org", "test-device", make(ed25519.PublicKey, ed25519.PublicKeySize))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Latest(t.Context()); err == nil {
		t.Fatal("returned an update from a redirect")
	}
}

func testArchive(t *testing.T, windows bool, binary string) []byte {
	t.Helper()
	var b bytes.Buffer
	if windows {
		writer := zip.NewWriter(&b)
		exe, err := writer.Create(binary)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fmt.Fprint(exe, "expected Agent"); err != nil {
			t.Fatal(err)
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	gzipWriter := gzip.NewWriter(&b)
	writer := tar.NewWriter(gzipWriter)
	for _, path := range []string{"../outside", binary} {
		body := []byte("expected Agent")
		if err := writer.WriteHeader(&tar.Header{Name: path, Mode: 0700, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
