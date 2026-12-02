// SPDX-License-Identifier: SUL-1.0

// Package agentinstall serves locally provisioned release bundles. The Hub
// handles neither GitHub credentials nor requests to GitHub.
package agentinstall

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

const (
	ShellPath      = "/api/agent/install.sh"
	PowerShellPath = "/api/agent/install.ps1"
	ReleasePath    = "/api/agent/release/"
)

const maxArchiveSize = agentupdate.MaxArchive

//go:embed install-agent.sh
var shell []byte

//go:embed install-agent.ps1
var powerShell []byte

var platforms = []string{"darwin-amd64.tar.gz", "darwin-arm64.tar.gz", "linux-amd64.tar.gz",
	"linux-arm64.tar.gz", "windows-amd64.zip", "windows-arm64.zip"}

type download struct {
	file     *os.File
	size     int64
	modified time.Time
	digest   string
}

// Authorize checks a token's current eligibility for the supplied organization.
type Authorize func(ctx context.Context, orgID, token string) (bool, error)

type Bundle struct {
	archives map[string]download
	manifest string
}

// Open verifies all six platform archives against the release manifest. The
// verified files stay open so swapping the directory cannot mix releases.
func Open(dir string) (*Bundle, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	manifest, err := root.Open("SHA256SUMS")
	if err != nil {
		return nil, err
	}
	defer manifest.Close()
	info, err := manifest.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8192 {
		return nil, errors.New("invalid Agent SHA256SUMS file")
	}
	scanner := bufio.NewScanner(manifest)
	digests := make(map[string]string, len(platforms))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			return nil, errors.New("invalid Agent SHA256SUMS entry")
		}
		bytes, err := hex.DecodeString(fields[0])
		if err != nil || len(bytes) != sha256.Size || digests[fields[1]] != "" {
			return nil, errors.New("invalid or duplicate Agent SHA256SUMS entry")
		}
		digests[fields[1]] = strings.ToLower(fields[0])
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	bundle := &Bundle{archives: make(map[string]download, len(platforms))}
	var lines strings.Builder
	for _, platform := range platforms {
		name := version.LegacyAgentBinary + "-" + platform
		file, err := openArchive(root, name, digests[name])
		if err != nil {
			_ = bundle.Close()
			return nil, fmt.Errorf("verifying Agent archive %s: %w", name, err)
		}
		bundle.archives[name] = file
		fmt.Fprintf(&lines, "%s  %s\n", file.digest, name)
	}
	bundle.manifest = lines.String()
	return bundle, nil
}

func openArchive(root *os.Root, name, expected string) (download, error) {
	if expected == "" {
		return download{}, errors.New("checksum missing")
	}
	file, err := root.Open(name)
	if err != nil {
		return download{}, err
	}
	info, err := file.Stat()
	if err == nil && (!info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxArchiveSize) {
		err = errors.New("invalid archive size or file type")
	}
	if err != nil {
		_ = file.Close()
		return download{}, err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, maxArchiveSize+1))
	if err != nil || n != info.Size() || hex.EncodeToString(hash.Sum(nil)) != expected {
		_ = file.Close()
		return download{}, errors.New("archive SHA-256 verification failed")
	}
	return download{file: file, size: info.Size(), modified: info.ModTime(), digest: expected}, nil
}

func (b *Bundle) Close() error {
	var errs []error
	for _, item := range b.archives {
		errs = append(errs, item.file.Close())
	}
	return errors.Join(errs...)
}

// Scheme permits HTTPS for normal use and loopback HTTP for local development.
func Scheme(hubURL string) (string, error) {
	u, err := url.Parse(hubURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("Agent installation requires a valid AICM_PUBLIC_URL with no credentials, query, or fragment")
	}
	host := u.Hostname()
	if u.Scheme == "https" || (u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return u.Scheme, nil
	}
	return "", errors.New("Agent installation requires an HTTPS AICM_PUBLIC_URL (HTTP is allowed on loopback)")
}

func (b *Bundle) Handler(authorize Authorize) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch r.URL.Path {
		case ShellPath:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write(shell)
			return
		case PowerShellPath:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write(powerShell)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, ReleasePath)
		item, ok := b.archives[name]
		if !ok && name != "SHA256SUMS" {
			http.NotFound(w, r)
			return
		}
		token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found {
			http.Error(w, "Enrollment credential required", http.StatusUnauthorized)
			return
		}
		allowed, err := authorize(r.Context(), r.Header.Get("X-AI-Monitor-Org"), token)
		if err != nil {
			http.Error(w, "Unable to check enrollment credential", http.StatusServiceUnavailable)
			return
		}
		if !allowed {
			http.Error(w, "Invalid, expired, or revoked enrollment credential", http.StatusUnauthorized)
			return
		}
		if name == "SHA256SUMS" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, b.manifest)
			return
		}
		serveArchive(w, r, name, item)
	})
}

func serveArchive(w http.ResponseWriter, r *http.Request, name string, item download) {
	info, err := item.file.Stat()
	if err != nil || info.Size() != item.size || !info.ModTime().Equal(item.modified) {
		http.Error(w, "Agent bundle changed. Reload it on the Hub before retrying.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, name, time.Time{}, io.NewSectionReader(item.file, 0, item.size))
}
