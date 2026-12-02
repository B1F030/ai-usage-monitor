// SPDX-License-Identifier: SUL-1.0

package agentinstall

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
)

// Updates serves precisely the bundle named by the signed manifest. A URL
// from one release cannot accidentally download another during a rollout.
func (b *Bundle) Updates(dir string, authorize Authorize) (http.Handler, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening Agent bundle: %w", err)
	}
	defer root.Close()
	file, err := root.Open(agentupdate.ManifestFile)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", agentupdate.ManifestFile, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspecting signed Agent manifest: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > agentupdate.MaxManifest {
		return nil, errors.New("invalid signed Agent manifest file")
	}
	manifest, err := io.ReadAll(io.LimitReader(file, agentupdate.MaxManifest+1))
	if err != nil {
		return nil, fmt.Errorf("reading signed Agent manifest: %w", err)
	}
	release, err := agentupdate.Read(manifest)
	if err != nil {
		return nil, err
	}
	for name, item := range b.archives {
		if release.Archives[name] != item.digest {
			return nil, errors.New("signed Agent release does not match the installed archives")
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		path := strings.TrimPrefix(r.URL.Path, agentupdate.Path)
		hash, name, _ := strings.Cut(path, "/")
		item, archive := b.archives[name]
		if path != agentupdate.ManifestFile && (!archive || item.digest != hash) {
			http.NotFound(w, r)
			return
		}
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		allowed, err := authorize(r.Context(), r.Header.Get("X-AI-Monitor-Org"), token)
		if err != nil {
			http.Error(w, "Unable to check device eligibility", http.StatusServiceUnavailable)
			return
		}
		if !allowed || !time.Now().Before(release.ExpiresAt) {
			http.NotFound(w, r)
			return
		}
		if path == agentupdate.ManifestFile {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(manifest)
			return
		}
		serveArchive(w, r, name, item)
	}), nil
}
