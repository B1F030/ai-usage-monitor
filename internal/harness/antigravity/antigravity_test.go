// SPDX-License-Identifier: SUL-1.0

package antigravity

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func TestPassiveSnapshotsRemainAccountBound(t *testing.T) {
	dir := t.TempDir()
	h := New(dir)
	now := time.Now().UTC()
	ref := agentlink.AccountRef{ProviderID: ID, ExternalID: "a@example.org"}
	input := func(email string) *strings.Reader {
		return strings.NewReader(fmt.Sprintf(`{"product":"antigravity","email":%q,"conversation_title":"private prompt","transcript_path":"/private/session","quota":{"gemini-weekly":{"remaining_fraction":0,"reset_time":"2027-01-01T00:00:00Z"},"amount":{"remaining_amount":12},"invalid":{"remaining_fraction":1.5},"absent":{},"disabled":{"disabled":true,"remaining_fraction":0.6}}}`, email))
	}
	if n, err := h.Capture(input(ref.ExternalID), now); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if err := sharing.Allow(dir, ref, now); err != nil {
		t.Fatal(err)
	}
	if n, err := h.Capture(input("b@example.org"), now); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := h.Capture(input("A@EXAMPLE.ORG"), now); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	data, err := os.ReadFile(h.snapshotPath(ref))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"private prompt", "/private/session", "b@example.org", "remaining_fraction", "conversation_title"} {
		if strings.Contains(string(data), s) {
			t.Fatal("unnecessary input persisted", s)
		}
	}
	batch, err := h.Scan(context.Background(), nil)
	if err != nil || len(batch.Meters) != 2 {
		t.Fatal(batch, err)
	}
	for _, r := range batch.Meters {
		if r.Account != ref {
			t.Fatal(r)
		}
	}
	if r := batch.Meters[1].Reading; r.Remaining == nil || *r.Remaining != 0 || r.ResetsAt == nil {
		t.Fatal("real zero or reset lost")
	}
	again, err := h.Scan(context.Background(), batch.Cursors)
	if err != nil || len(again.Meters) != 0 {
		t.Fatal(again, err)
	}
}
