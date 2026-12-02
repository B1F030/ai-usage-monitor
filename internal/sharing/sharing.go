// SPDX-License-Identifier: SUL-1.0

// Package sharing keeps device-local consent, independent of the hub.
package sharing

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
)

type Grant struct {
	Ref   agentlink.AccountRef `json:"ref"`
	Since time.Time            `json:"since"`
}
type Set map[agentlink.AccountRef]time.Time

const AllLocalAccounts = "*"

func (s Set) Allows(ref agentlink.AccountRef, at time.Time) bool {
	if ref.ExternalID == AllLocalAccounts {
		return false
	}
	since, ok := s[ref]
	if !ok {
		since, ok = s[agentlink.AccountRef{ProviderID: ref.ProviderID, ExternalID: AllLocalAccounts}]
	}
	return ok && (at.IsZero() || !at.Before(since))
}

func Load(dir string) (Set, error) {
	path := filepath.Join(dir, "sharing")
	entries, err := os.ReadDir(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	result := Set{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(path, entry.Name()))
		if err != nil {
			return nil, err
		}
		var g Grant
		if json.Unmarshal(data, &g) != nil || g.Ref.ExternalID == "" || g.Since.IsZero() || entry.Name() != filename(g.Ref) {
			return nil, errors.New("invalid local consent record")
		}
		result[g.Ref] = g.Since
	}
	return result, nil
}
func filename(ref agentlink.AccountRef) string {
	return fmt.Sprintf("%x.json", sha256.Sum256([]byte(ref.ProviderID+"\x00"+ref.ExternalID)))
}

// Allow is idempotent. A new grant starts a new observation period.
func Allow(dir string, ref agentlink.AccountRef, since time.Time) error {
	if ref.ProviderID == "" || ref.ExternalID == "" || since.IsZero() {
		return errors.New("account and start time are required")
	}
	path := filepath.Join(dir, "sharing")
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(path, ".grant-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(Grant{ref, since.UTC()}); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// Install a complete file without replacing a concurrent or existing grant.
	err = os.Link(f.Name(), filepath.Join(path, filename(ref)))
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}
func Revoke(dir string, ref agentlink.AccountRef) error {
	err := os.Remove(filepath.Join(dir, "sharing", filename(ref)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
