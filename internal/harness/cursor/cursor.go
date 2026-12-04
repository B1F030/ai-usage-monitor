// SPDX-License-Identifier: SUL-1.0

// Package cursor collects subscription quota via a locally installed CodexBar CLI.
package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os/exec"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

const ID = "cursor"

const (
	pollInterval = agentlink.DefaultScanInterval
	retryDelay   = 15 * time.Minute
	maxSampleAge = 15 * time.Minute
)

type Harness struct {
	dir      string
	nextPoll time.Time
	account  agentlink.DiscoveredAccount
	reports  []agentlink.MeterReport
}

func New(dir string) *Harness { return &Harness{dir: dir} }
func (*Harness) ID() string   { return ID }

func (h *Harness) Discover(ctx context.Context) ([]agentlink.DiscoveredAccount, error) {
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return nil, err
	}
	if !hasGrant(grants) {
		return nil, nil
	}
	settings, err := loadSettings(h.dir)
	if err != nil {
		return nil, err
	}
	if settings.HookConfig != "" {
		account, reports, err := loadAppUsage(h.dir, time.Now())
		if err != nil {
			return nil, err
		}
		h.account, h.reports = account, reports
	} else if !time.Now().Before(h.nextPoll) {
		account, reports, err := readUsage(ctx, h.dir)
		if err == nil {
			h.account, h.reports = account, reports
			h.nextPoll = time.Now().Truncate(pollInterval).Add(pollInterval)
		} else {
			h.nextPoll = time.Now().Add(retryDelay)
			if h.account.Ref.ExternalID == "" {
				return nil, err
			}
		}
	}
	if !grants.Allows(h.account.Ref, time.Time{}) {
		return nil, nil
	}
	return []agentlink.DiscoveredAccount{h.account}, nil
}

func hasGrant(grants sharing.Set) bool {
	for ref := range grants {
		if ref.ProviderID == ID {
			return true
		}
	}
	return false
}

func (h *Harness) Scan(_ context.Context, cursors harness.Cursors) (harness.Batch, error) {
	batch := harness.Batch{Cursors: cursors}
	if len(h.reports) == 0 {
		return batch, nil
	}
	captured := h.reports[0].Reading.CapturedAt
	key := h.account.Ref.ExternalID
	if captured.After(time.Now().Add(time.Minute)) || !captured.After(cursors[key].ModTime) {
		return batch, nil
	}
	grants, err := sharing.Load(h.dir)
	if err != nil {
		return harness.Batch{}, err
	}
	if !grants.Allows(h.account.Ref, captured) {
		return batch, nil
	}
	if batch.Cursors == nil {
		batch.Cursors = make(harness.Cursors)
	}
	batch.Cursors[key] = harness.Cursor{ModTime: captured}
	batch.Meters = h.reports
	return batch, nil
}

func readUsage(ctx context.Context, dataDir string) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	binary, err := ReportingCLI(ctx, dataDir)
	if err != nil {
		return agentlink.DiscoveredAccount{}, nil, err
	}
	return readCLIUsage(ctx, binary)
}

func readCLIUsage(ctx context.Context, binary string) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "usage", "--provider", ID, "--source", "auto", "--format", "json") //nolint:gosec // executable is selected from the user's installation or the verified release
	var output usageOutput
	cmd.Stdout = &output
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return agentlink.DiscoveredAccount{}, nil, errors.New("CodexBar could not read Cursor usage; sign in to Cursor on this device and confirm Cursor usage is available in CodexBar")
	}
	return decode(output.buf.Bytes())
}

// CheckCLI verifies actual subscription readings using the executable that the service will use.
func CheckCLI(ctx context.Context, binary string) error {
	_, reports, err := readCLIUsage(ctx, binary)
	if err != nil {
		return fmt.Errorf("reading Cursor quota: %w", err)
	}
	if len(reports) == 0 || reports[0].Reading.CapturedAt.After(time.Now().Add(time.Minute)) ||
		time.Since(reports[0].Reading.CapturedAt) > maxSampleAge {
		return errors.New("CodexBar returned no recent Cursor quota readings")
	}
	return nil
}

type usageOutput struct{ buf bytes.Buffer }

func (out *usageOutput) Write(p []byte) (int, error) {
	if len(p) > (128<<10)-out.buf.Len() {
		return 0, errors.New("Cursor usage response exceeds limit")
	}
	return out.buf.Write(p)
}

type window struct {
	UsedPercent   *float64   `json:"usedPercent"`
	WindowMinutes int        `json:"windowMinutes"`
	ResetsAt      *time.Time `json:"resetsAt"`
}

type response struct {
	Provider string          `json:"provider"`
	Error    json.RawMessage `json:"error"`
	Usage    *struct {
		Primary, Secondary, Tertiary *window
		UpdatedAt                    time.Time
		AccountEmail                 string
		Identity                     *struct {
			ProviderID, AccountEmail string
		}
	}
}

func decode(data []byte) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	var result []response
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '{' {
		result = make([]response, 1)
		if json.Unmarshal(data, &result[0]) != nil {
			result = nil
		}
	} else if json.Unmarshal(data, &result) != nil {
		result = nil
	}
	if len(result) != 1 || result[0].Provider != ID || result[0].Usage == nil ||
		(len(result[0].Error) != 0 && string(result[0].Error) != "null") {
		return agentlink.DiscoveredAccount{}, nil, errors.New("invalid Cursor usage response")
	}
	u := result[0].Usage
	email := strings.TrimSpace(u.AccountEmail)
	if u.Identity != nil {
		if u.Identity.ProviderID != ID || (email != "" && !strings.EqualFold(email, strings.TrimSpace(u.Identity.AccountEmail))) {
			return agentlink.DiscoveredAccount{}, nil, errors.New("conflicting Cursor account identity")
		}
		email = strings.TrimSpace(u.Identity.AccountEmail)
	}
	return cursorUsage(email, u.UpdatedAt, u.Primary, u.Secondary, u.Tertiary)
}

func cursorUsage(email string, observedAt time.Time, primary, secondary, tertiary *window) (agentlink.DiscoveredAccount, []agentlink.MeterReport, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 || observedAt.IsZero() {
		return agentlink.DiscoveredAccount{}, nil, errors.New("Cursor usage is missing account identity or time")
	}
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: email}
	account := agentlink.DiscoveredAccount{Ref: ref, Harness: ID, Label: email, AuthKind: "agent_capture"}
	key, label := "included", "Included usage"
	if primary != nil && primary.WindowMinutes == 10080 {
		key, label = "weekly", "Weekly limit"
	}
	var reports []agentlink.MeterReport
	for _, bucket := range []struct {
		key, label string
		*window
	}{{key, label, primary}, {"cursor_models", "Cursor models", secondary}, {"third_party", "Third-party models", tertiary}} {
		if bucket.window == nil || bucket.UsedPercent == nil || (bucket.ResetsAt != nil && !bucket.ResetsAt.After(observedAt)) {
			continue
		}
		limit := 100.0
		remaining := limit - *bucket.UsedPercent
		def := meter.Def{Key: bucket.key, Label: bucket.label, Unit: meter.UnitPercent, ResetKind: meter.ResetFixed, WindowMinutes: bucket.WindowMinutes}
		reading := meter.Reading{Key: bucket.key, Used: bucket.UsedPercent, Remaining: &remaining, Limit: &limit,
			CapturedAt: observedAt.UTC(), ResetsAt: bucket.ResetsAt, Source: meter.SourceAPI}
		if def.Validate() == nil && reading.Validate(def) == nil {
			reports = append(reports, agentlink.MeterReport{Account: ref, Def: def, Reading: reading})
		}
	}
	return account, reports, nil
}
