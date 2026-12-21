// SPDX-License-Identifier: SUL-1.0

package agenthub

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agent"
	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/harness"
	"github.com/B1F030/ai-usage-monitor/internal/harness/antigravity"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

func TestDeviceCannotReadOrReportOtherDeviceAccounts(t *testing.T) {
	f := newHubFixture(t)
	a, aw := f.connect(t, "a", "a")
	b, bw := f.connect(t, "b", "b")
	for i, result := range []string{"cli_login", "arbitrary command output"} {
		status := agentlink.Status{Harnesses: []agentlink.HarnessStatus{{ID: antigravity.ID, Poll: &agentlink.PollStatus{At: time.Now(), Result: result}}}}
		if ack := sendAck(t, a, agentlink.TypeStatus, []string{"status-1", "status-2"}[i], status); ack.Error != "" {
			t.Fatal(ack.Error)
		}
		if online, poll := f.hub.Probe(aw.MachineID, antigravity.ID); !online || (i == 0 && (poll == nil || poll.Result != result)) || (i == 1 && poll != nil) {
			t.Fatal("unexpected diagnostic", online, poll)
		}
		if _, poll := f.hub.Probe(bw.MachineID, antigravity.ID); poll != nil {
			t.Fatal("device diagnostics crossed sessions")
		}
	}
	ref := agentlink.AccountRef{ProviderID: "claude", ExternalID: "private-login-a"}
	snapshot := agentlink.Accounts{Accounts: []agentlink.DiscoveredAccount{{Ref: ref, Harness: "claudecode", AuthKind: "agent_capture"}}}
	if ack := sendAck(t, a, agentlink.TypeAccounts, "grant-a", snapshot); ack.Error != "" {
		t.Fatal(ack.Error)
	}
	ctx := context.Background()
	for _, device := range []struct {
		id string
		n  int
	}{{aw.MachineID, 1}, {bw.MachineID, 0}} {
		cfg, err := f.hub.Config(ctx, f.orgID, device.id)
		if err != nil || len(cfg.Accounts) != device.n {
			t.Fatalf("config disclosed another device's accounts: %v %v", cfg, err)
		}
	}
	used := 12.
	report := agentlink.Meters{Reports: []agentlink.MeterReport{{Account: ref, Def: meter.Def{Key: "five_hour", Label: "5h", Unit: meter.UnitPercent, ResetKind: meter.ResetFixed}, Reading: meter.Reading{Key: "five_hour", Used: &used, CapturedAt: time.Now(), Source: meter.SourceStatusline}}}}
	if ack := sendAck(t, b, agentlink.TypeMeters, "other", report); ack.Error != "" {
		t.Fatal(ack.Error)
	}
	if ack := sendAck(t, a, agentlink.TypeAccounts, "revoke", agentlink.Accounts{Accounts: []agentlink.DiscoveredAccount{}}); ack.Error != "" {
		t.Fatal(ack.Error)
	}
	if ack := sendAck(t, a, agentlink.TypeMeters, "revoked", report); ack.Error != "" {
		t.Fatal(ack.Error)
	}
	if n := f.accountCount(t, "SELECT count(*) FROM quota_readings WHERE org_id=$1", f.orgID); n != 0 {
		t.Fatal("unauthorized measurements saved", n)
	}
}
func TestAntigravityThroughPairedAgentAndQuotaDashboard(t *testing.T) {
	f := newHubFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	t.Setenv("AICM_AGENT_DATA", dir)
	ref := agentlink.AccountRef{ProviderID: "antigravity", ExternalID: "operator@example.org"}
	if err := sharing.Allow(dir, ref, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	capture := antigravity.New(dir)
	if n, err := capture.Capture(strings.NewReader(`{"product":"antigravity","email":"operator@example.org","quota":{"gemini-weekly":{"remaining_fraction":0.625}}}`), time.Now()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	a, err := agent.New(dir, []harness.Harness{capture}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Enroll(ctx, f.srv.URL, f.orgID, base64.StdEncoding.EncodeToString(f.pub), f.enroll); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("agent did not stop")
		}
	}()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for f.accountCount(t, "SELECT count(*) FROM quota_readings WHERE org_id=$1", f.orgID) == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("quota not delivered")
		case <-ticker.C:
		}
	}
	var id string
	if err = f.pool.QueryRow(ctx, "SELECT id FROM accounts WHERE org_id=$1 AND external_id=$2", f.orgID, ref.ExternalID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err = f.hub.Confirm(ctx, f.p, id, nil, false); err != nil {
		t.Fatal(err)
	}
	cards, err := f.hub.quota.Overview(ctx, f.p, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range cards {
		if card.Account.ID == id {
			for _, m := range card.Meters {
				if m.Def.Key == "gemini-weekly" && m.Score.Remaining != nil && *m.Score.Remaining == 62.5 {
					return
				}
			}
		}
	}
	t.Fatalf("dashboard missing the paired account's 62.5%% reading")
}
