// SPDX-License-Identifier: SUL-1.0

// Package agentupdate defines and verifies the signed Agent release metadata.
package agentupdate

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/version"
)

const (
	Path          = "/api/agent/update/"
	ManifestFile  = "agent-update.json"
	MaxManifest   = 16 << 10
	MaxArchive    = 100 << 20
	signingDomain = "ai-monitor-agent-release-v1\n"
)

var releaseVersion = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
var githubVersion = regexp.MustCompile(`^v(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

type Release struct {
	Sequence  uint64            `json:"sequence"`
	Version   string            `json:"version"`
	ExpiresAt time.Time         `json:"expires_at"`
	Archives  map[string]string `json:"archives"` // archive file name to SHA-256
}

type signedRelease struct {
	Release   json.RawMessage `json:"release"`
	Signature []byte          `json:"signature"`
}

func ArchiveName(goos, goarch string) string {
	switch goarch {
	case "amd64", "arm64":
	default:
		return ""
	}
	prefix := version.LegacyAgentBinary + "-" + goos + "-" + goarch
	switch goos {
	case "darwin", "linux":
		return prefix + ".tar.gz"
	case "windows":
		return prefix + ".zip"
	default:
		return ""
	}
}

func (r Release) validate() error {
	if r.Sequence == 0 || !releaseVersion.MatchString(r.Version) || r.ExpiresAt.IsZero() || len(r.Archives) != 6 {
		return errors.New("invalid Agent release metadata")
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			digest := r.Archives[ArchiveName(goos, arch)]
			decoded, err := hex.DecodeString(digest)
			if err != nil || len(decoded) != sha256.Size || digest != strings.ToLower(digest) {
				return errors.New("expected a SHA-256 for all six Agent platforms")
			}
		}
	}
	return nil
}

func Sign(release Release, key ed25519.PrivateKey) ([]byte, error) {
	if err := release.validate(); err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid Agent release signing key")
	}
	body, err := json.Marshal(release)
	if err != nil {
		return nil, fmt.Errorf("encoding Agent release: %w", err)
	}
	signed, err := json.Marshal(signedRelease{
		Release: body, Signature: ed25519.Sign(key, append([]byte(signingDomain), body...)),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding signed Agent release: %w", err)
	}
	return signed, nil
}

// Read checks the metadata structure so the Hub can match its local archives.
func Read(data []byte) (Release, error) {
	if release, err := readGitHubManifest(data); err == nil {
		return release, nil
	}
	_, release, err := parse(data)
	return release, err
}

// GitHubSequence converts the stable release tag's version into a monotonic
// number. The Agent checks this before using the rollback supervisor.
func GitHubSequence(version string) (uint64, error) {
	parts := githubVersion.FindStringSubmatch(version)
	if parts == nil {
		return 0, errors.New("expected a stable Agent version vMAJOR.MINOR.PATCH")
	}
	var sequence uint64
	for _, part := range parts[1:] {
		value, err := strconv.ParseUint(part, 10, 20)
		if err != nil {
			return 0, fmt.Errorf("parsing release version component: %w", err)
		}
		sequence = sequence<<20 | value
	}
	if sequence == 0 {
		return 0, errors.New("release sequence must be positive")
	}
	return sequence, nil
}

func readGitHubManifest(data []byte) (Release, error) {
	var release Release
	if len(data) > MaxManifest || json.Unmarshal(data, &release) != nil {
		return Release{}, errors.New("invalid GitHub Agent release metadata")
	}
	sequence, err := GitHubSequence(release.Version)
	if err != nil || release.Sequence != sequence {
		return Release{}, errors.New("GitHub Agent release version and sequence do not match")
	}
	return release, release.validate()
}

func GitHubManifest(release Release) ([]byte, error) {
	data, err := json.Marshal(release)
	if err != nil {
		return nil, fmt.Errorf("encoding GitHub Agent release: %w", err)
	}
	_, err = readGitHubManifest(data)
	return data, err
}

func Verify(data []byte, key ed25519.PublicKey, now time.Time) (Release, error) {
	signed, release, err := parse(data)
	if err != nil {
		return Release{}, err
	}
	if len(key) != ed25519.PublicKeySize ||
		!ed25519.Verify(key, append([]byte(signingDomain), signed.Release...), signed.Signature) {
		return Release{}, errors.New("release signature verification failed")
	}
	if !now.Before(release.ExpiresAt) {
		return Release{}, errors.New("release metadata expired")
	}
	return release, nil
}

func parse(data []byte) (signedRelease, Release, error) {
	var signed signedRelease
	var release Release
	if len(data) > MaxManifest || json.Unmarshal(data, &signed) != nil ||
		len(signed.Signature) != ed25519.SignatureSize || json.Unmarshal(signed.Release, &release) != nil {
		return signedRelease{}, Release{}, errors.New("invalid signed Agent release metadata")
	}
	return signed, release, release.validate()
}

// HashArchive computes the release hash with the same size limit used by
// clients and the Hub.
func HashArchive(r io.Reader) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, MaxArchive+1))
	if err != nil {
		return "", fmt.Errorf("reading Agent archive: %w", err)
	}
	if n <= 0 || n > MaxArchive {
		return "", errors.New("invalid Agent archive size")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func readLimited(r io.Reader, max int64) ([]byte, error) {
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(r, max+1))
	if err != nil {
		return nil, fmt.Errorf("reading Agent release: %w", err)
	}
	if n > max {
		return nil, errors.New("release exceeded size limit")
	}
	return buf.Bytes(), nil
}
