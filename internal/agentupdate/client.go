// SPDX-License-Identifier: SUL-1.0

package agentupdate

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/version"
)

type Client struct {
	hub   *url.URL
	org   string
	token string
	key   ed25519.PublicKey
	http  *http.Client
}

func NewClient(hub, org, token string, key ed25519.PublicKey) (*Client, error) {
	base, err := url.Parse(hub)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" ||
		base.ForceQuery || base.Fragment != "" || !safeScheme(base) {
		return nil, errors.New("updates require a paired HTTPS Hub or loopback HTTP")
	}
	if org == "" || token == "" || len(key) != ed25519.PublicKeySize {
		return nil, errors.New("update credentials are incomplete")
	}
	return &Client{hub: base, org: org, token: token, key: key, http: &http.Client{
		Timeout:       3 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func safeScheme(u *url.URL) bool {
	return u.Scheme == "https" || (u.Scheme == "http" &&
		(u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

func (c *Client) Latest(ctx context.Context) (Release, error) {
	res, err := c.get(ctx, ManifestFile)
	if err != nil {
		return Release{}, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotFound {
		return Release{}, nil // disabled, out of cohort, or old Hub
	}
	if res.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("checking Agent release: Hub HTTP %d", res.StatusCode)
	}
	data, err := readLimited(res.Body, MaxManifest)
	if err != nil {
		return Release{}, err
	}
	return Verify(data, c.key, time.Now())
}

func (c *Client) get(ctx context.Context, parts ...string) (*http.Response, error) {
	route := c.hub.JoinPath(Path).JoinPath(parts...)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, route.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("preparing Agent update request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-AI-Monitor-Org", c.org)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("requesting Agent update: %w", err)
	}
	return res, nil
}

// Stage validates a release archive before extracting the one expected binary.
// dir is a private, temporary directory on the installation volume.
func (c *Client) Stage(ctx context.Context, release Release, dir string) (string, error) {
	if err := release.validate(); err != nil {
		return "", err
	}
	name := ArchiveName(runtime.GOOS, runtime.GOARCH)
	if name == "" {
		return "", errors.New("unsupported Agent update platform")
	}
	digest := release.Archives[name]
	res, err := c.get(ctx, digest, name)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading Agent update: Hub HTTP %d", res.StatusCode)
	}
	archive, err := os.CreateTemp(dir, ".agent-archive-*")
	if err != nil {
		return "", fmt.Errorf("creating temporary Agent archive: %w", err)
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash, err := HashArchive(io.TeeReader(res.Body, archive))
	if err != nil {
		return "", err
	}
	if hash != digest {
		return "", errors.New("update archive SHA-256 verification failed")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("rewinding Agent archive: %w", err)
	}
	binary := ExecutableName()
	target := filepath.Join(dir, binary)
	if err := extract(archive, name, binary, target); err != nil {
		return "", err
	}
	return target, nil
}

func ExecutableName() string {
	if runtime.GOOS == "windows" {
		return version.LegacyAgentBinary + ".exe"
	}
	return version.LegacyAgentBinary
}

func extract(archive *os.File, archiveName, binary, target string) error {
	if strings.HasSuffix(archiveName, ".zip") {
		info, err := archive.Stat()
		if err != nil {
			return fmt.Errorf("inspecting Agent ZIP: %w", err)
		}
		reader, err := zip.NewReader(archive, info.Size())
		if err != nil {
			return fmt.Errorf("opening Agent ZIP: %w", err)
		}
		for _, item := range reader.File {
			if item.Name != binary || !item.Mode().IsRegular() {
				continue
			}
			data, err := item.Open()
			if err != nil {
				return fmt.Errorf("opening Agent binary in ZIP: %w", err)
			}
			defer data.Close()
			return writeExecutable(data, target)
		}
	} else {
		gz, err := gzip.NewReader(archive)
		if err != nil {
			return fmt.Errorf("opening Agent tarball: %w", err)
		}
		defer gz.Close()
		reader := tar.NewReader(io.LimitReader(gz, MaxArchive))
		for {
			item, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("reading Agent tarball: %w", err)
			}
			if item.Name == binary && item.Typeflag == tar.TypeReg {
				return writeExecutable(reader, target)
			}
		}
	}
	return errors.New("archive has no usable Agent binary")
}

func writeExecutable(data io.Reader, name string) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700) //nolint:gosec // fixed executable name within the private staging directory
	if err != nil {
		return fmt.Errorf("creating staged Agent: %w", err)
	}
	n, err := io.Copy(f, io.LimitReader(data, MaxArchive+1))
	if err == nil && (n == 0 || n > MaxArchive) {
		err = errors.New("invalid Agent executable size")
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
