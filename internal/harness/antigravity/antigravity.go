// SPDX-License-Identifier: SUL-1.0

// Package antigravity reads the quota that the Antigravity client and its CLI
// expose locally. It never sends the account's credentials anywhere.
package antigravity

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const ID = "antigravity"
const maxInput = 1 << 20

type Harness struct {
	dir string

	probeMu   sync.Mutex
	probeAt   time.Time
	probeSnap localSnapshot
	probeErr  error
}

func New(dir string) *Harness   { return &Harness{dir: dir} }
func (*Harness) ID() string     { return ID }
func (h *Harness) path() string { return filepath.Join(h.dir, "antigravity-statusline.jsonl") }
func (h *Harness) snapshotPath(ref agentlink.AccountRef) string {
	return filepath.Join(h.dir, "antigravity-snapshots", fmt.Sprintf("%x.json", sha256.Sum256([]byte(ref.ExternalID))))
}
func (h *Harness) Discover(ctx context.Context) ([]agentlink.DiscoveredAccount, error) {
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return nil, err
	}
	var accounts []agentlink.DiscoveredAccount
	known := map[agentlink.AccountRef]bool{}
	for ref := range grants {
		if ref.ProviderID == ID && ref.ExternalID != sharing.AllLocalAccounts {
			accounts = append(accounts, agentlink.DiscoveredAccount{Ref: ref, Harness: ID, Label: ref.ExternalID, AuthKind: "agent_capture"})
			known[ref] = true
		}
	}
	// A reporting install allows every local account before any status line
	// has named one. Ask the running client which account it uses so the
	// account exists even when the CLI was never started.
	if grants.Allows(agentlink.AccountRef{ProviderID: ID, ExternalID: sharing.AllLocalAccounts}, time.Time{}) {
		if snap, err := h.localSnapshot(ctx); err == nil {
			ref := agentlink.AccountRef{ProviderID: ID, ExternalID: snap.Email}
			if snap.Email != "" && !known[ref] && grants.Allows(ref, time.Time{}) {
				accounts = append(accounts, agentlink.DiscoveredAccount{Ref: ref, Harness: ID, Label: ref.ExternalID, AuthKind: "agent_capture"})
			}
		}
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Label < accounts[j].Label })
	return accounts, nil
}

type bucket struct {
	Fraction *float64   `json:"remaining_fraction"`
	Amount   *float64   `json:"remaining_amount"`
	Reset    *time.Time `json:"reset_time"`
	Disabled bool       `json:"disabled"`
}

// Capture persists only the named account and the provider's quota readings.
// The incoming object can also contain paths, titles and session identifiers.
func (h *Harness) Capture(input io.Reader, now time.Time) (int, error) {
	raw, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil {
		return 0, err
	}
	if len(raw) > maxInput {
		return 0, errors.New("status line input exceeds limit")
	}
	var in struct {
		Product string            `json:"product"`
		Email   string            `json:"email"`
		Quota   map[string]bucket `json:"quota"`
	}
	if err = json.Unmarshal(raw, &in); err != nil {
		return 0, errors.New("invalid status line JSON")
	}
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: strings.ToLower(strings.TrimSpace(in.Email))}
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return 0, err
	}
	if in.Product != ID || ref.ExternalID == "" || !grants.Allows(ref, now) {
		return 0, nil
	}
	reports := make([]agentlink.MeterReport, 0, len(in.Quota))
	for key, b := range in.Quota {
		if b.Disabled {
			continue
		}
		def := meter.Def{Key: key, Label: key, ResetKind: meter.ResetFixed}
		reading := meter.Reading{Key: key, Source: meter.SourceStatusline, CapturedAt: now.UTC(), ResetsAt: b.Reset}
		switch {
		case b.Fraction != nil:
			def.Unit = meter.UnitPercent
			remaining, limit := *b.Fraction*100, 100.0
			reading.Remaining, reading.Limit = &remaining, &limit
		case b.Amount != nil && *b.Amount >= 0:
			def.Unit = meter.UnitCount
			reading.Remaining = b.Amount
		default:
			continue
		}
		if def.Validate() != nil || reading.Validate(def) != nil {
			continue
		}
		reports = append(reports, agentlink.MeterReport{Account: ref, Def: def, Reading: reading})
	}
	if len(reports) == 0 {
		return 0, nil
	}
	if err := sharing.Allow(h.dir, ref, now); err != nil {
		return 0, err
	}
	sort.Slice(reports, func(i, j int) bool { return reports[i].Def.Key < reports[j].Def.Key })
	// Status lines may run several times a second. Keep one atomic
	// snapshot per opted-in account; the agent's own outbox keeps scan history.
	path := h.snapshotPath(ref)
	root := filepath.Dir(path)
	if err := os.MkdirAll(root, 0700); err != nil {
		return 0, err
	}
	f, err := os.CreateTemp(root, ".quota-")
	if err != nil {
		return 0, err
	}
	defer os.Remove(f.Name())
	if err := json.NewEncoder(f).Encode(reports); err != nil {
		_ = f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return 0, err
	}
	return len(reports), nil
}

func (h *Harness) Scan(ctx context.Context, cursors harness.Cursors) (harness.Batch, error) {
	batch, err := h.scanLegacy(ctx, cursors)
	if err != nil {
		return batch, err
	}
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return batch, err
	}
	for ref := range grants {
		if err := ctx.Err(); err != nil {
			return batch, err
		}
		if ref.ProviderID != ID || ref.ExternalID == sharing.AllLocalAccounts {
			continue
		}
		path := h.snapshotPath(ref)
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return batch, err
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return batch, err
		}
		next := harness.Cursor{Inode: harness.Inode(info), Size: info.Size(), ModTime: info.ModTime()}
		if prev, ok := cursors[path]; ok && prev.Inode == next.Inode && prev.Size == next.Size && prev.ModTime.Equal(next.ModTime) {
			_ = f.Close()
			batch.Cursors[path] = next
			continue
		}
		var reports []agentlink.MeterReport
		err = json.NewDecoder(io.LimitReader(f, 4*maxInput)).Decode(&reports)
		_ = f.Close()
		if err != nil {
			return batch, fmt.Errorf("reading Antigravity quota snapshot: %w", err)
		}
		for _, report := range reports {
			if report.Account == ref {
				batch.Meters = append(batch.Meters, report)
			}
		}
		batch.Cursors[path] = next
	}
	return batch, nil
}

// Keep importing the previous append-only format for upgraded devices.
func (h *Harness) scanLegacy(ctx context.Context, cursors harness.Cursors) (harness.Batch, error) {
	path := h.path()
	next := harness.Cursors{}
	if prev, ok := cursors[path]; ok {
		next[path] = prev
	}
	batch := harness.Batch{Cursors: next}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return batch, nil
	}
	if err != nil {
		return batch, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return batch, err
	}
	pos := next[path]
	if pos.Inode != harness.Inode(info) || pos.Offset > info.Size() {
		pos = harness.Cursor{Inode: harness.Inode(info)}
	}
	if _, err = f.Seek(pos.Offset, io.SeekStart); err != nil {
		return batch, err
	}
	reader := bufio.NewReader(f)
	for {
		if err = ctx.Err(); err != nil {
			return batch, err
		}
		line, readErr := reader.ReadBytes('\n')
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return batch, readErr
		}
		var reports []agentlink.MeterReport
		if json.Unmarshal(line, &reports) == nil {
			batch.Meters = append(batch.Meters, reports...)
		}
		pos.Offset += int64(len(line))
		next[path] = pos
		if len(batch.Meters) >= agentlink.MaxBatchItems {
			break
		}
	}
	return batch, nil
}
