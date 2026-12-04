// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness/cursor"
)

const cursorReceiptFile = "cursor-received-at"

func (a *Agent) trackCursorPending(envelope agentlink.Envelope, payload any) {
	if envelope.Type != agentlink.TypeMeters {
		return
	}
	report, ok := payload.(agentlink.Meters)
	if !ok {
		return
	}
	if slices.ContainsFunc(report.Reports, func(m agentlink.MeterReport) bool { return m.Account.ProviderID == cursor.ID }) {
		a.mu.Lock()
		a.cursorPending[envelope.ID] = struct{}{}
		a.mu.Unlock()
	}
}

func (a *Agent) takeCursorPending(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.cursorPending[id]
	delete(a.cursorPending, id)
	return ok
}

// CursorReceivedSince reports whether the paired Hub acknowledged a Cursor meter batch after start.
func CursorReceivedSince(dir string, start time.Time) bool {
	b, err := os.ReadFile(filepath.Join(dir, cursorReceiptFile)) //nolint:gosec // private Agent profile
	if err != nil {
		return false
	}
	acknowledged, err := time.Parse(time.RFC3339Nano, string(b))
	return err == nil && acknowledged.After(start)
}
