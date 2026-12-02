// SPDX-License-Identifier: SUL-1.0

package agenthub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/account"
	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/audit"
	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/db"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/provider"
)

// errUnknownProvider marks a ref whose provider is not in the catalog.
var errUnknownProvider = errors.New("unknown provider")

// ingestAccounts stores a full snapshot: one account per external id and one
// account_machines row per (account, machine, harness).
func (h *Hub) ingestAccounts(ctx context.Context, s *session, e agentlink.Envelope) string {
	snapshot, err := agentlink.Decode[agentlink.Accounts](e)
	if err != nil {
		return err.Error()
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting account ingest: %w", err).Error()
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := h.q.WithTx(tx)

	skipped := 0
	reported := make([]string, 0, len(snapshot.Accounts))
	actor := auth.Principal{OrgID: s.orgID, Kind: auth.ActorSystem, Label: s.machineName}.Actor()
	for _, item := range snapshot.Accounts {
		if item.Ref.ExternalID == "" {
			skipped++
			continue
		}
		if _, ok := h.providerInfo(item.Ref.ProviderID); !ok {
			skipped++
			continue
		}
		if s.reporting && (item.HasAPIKey || item.AuthKind != "agent_capture" ||
			(item.Ref.ProviderID != "chatgpt" && item.Ref.ProviderID != "claude" &&
				item.Ref.ProviderID != "antigravity" && item.Ref.ProviderID != "cursor")) {
			skipped++
			continue
		}

		a, err := h.resolveAccount(ctx, q, s.orgID, item, s.reporting)
		if err != nil {
			return fmt.Errorf("resolving account %s/%s: %w", item.Ref.ProviderID, item.Ref.ExternalID, err).Error()
		}
		details, err := discoveredDetails(item)
		if err != nil {
			return err.Error()
		}
		if err := q.UpsertAccountMachine(ctx, db.UpsertAccountMachineParams{
			OrgID:     s.orgID,
			AccountID: a.ID,
			MachineID: s.machineID,
			Harness:   item.Harness,
			Details:   details,
		}); err != nil {
			return fmt.Errorf("recording account machine: %w", err).Error()
		}
		reported = append(reported, a.ID)
		if a.Status == "active" {
			if _, err := h.fillDetectedPlan(ctx, q, actor, s.orgID, a.ID, a.ProviderID, item.Details); err != nil {
				return err.Error()
			}
		}
		if a.Inserted {
			if err := audit.Write(ctx, q, actor, audit.Entry{
				Action:     "account.discover",
				TargetKind: "account",
				TargetID:   a.ID,
				After: map[string]any{
					"provider_id": a.ProviderID,
					"external_id": item.Ref.ExternalID,
					"status":      a.Status,
					"harness":     item.Harness,
					"machine":     s.machineName,
				},
			}); err != nil {
				return err.Error()
			}
		}
	}
	if err := q.RemoveUnreportedMachineAccounts(ctx, db.RemoveUnreportedMachineAccountsParams{OrgID: s.orgID, MachineID: s.machineID, ReportedIds: reported}); err != nil {
		return err.Error()
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing account ingest: %w", err).Error()
	}
	if skipped > 0 {
		return fmt.Sprintf("%d accounts skipped: unknown provider or missing external id", skipped)
	}
	return ""
}

// ingestUsage stores a batch of usage events, dropping dismissed accounts.
func (h *Hub) ingestUsage(ctx context.Context, s *session, e agentlink.Envelope) string {
	batch, err := agentlink.Decode[agentlink.Usage](e)
	if err != nil {
		return err.Error()
	}
	if len(batch.Events) > agentlink.MaxBatchItems {
		return fmt.Sprintf("usage batch has %d events, limit %d", len(batch.Events), agentlink.MaxBatchItems)
	}

	accountIDs := make(map[agentlink.AccountRef]string, len(batch.Events))
	events := make([]agentlink.UsageEvent, 0, len(batch.Events))
	for _, ev := range batch.Events {
		id, err := h.q.GetMachineReportedAccount(ctx, db.GetMachineReportedAccountParams{OrgID: s.orgID, MachineID: s.machineID, ProviderID: ev.Account.ProviderID, ExternalID: ev.Account.ExternalID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err.Error()
		}
		accountIDs[ev.Account] = id
		events = append(events, ev)
	}
	if len(events) == 0 {
		return ""
	}
	if _, err := h.usage.RecordAgentEvents(ctx, s.orgID, s.machineID, accountIDs, events); err != nil {
		return fmt.Errorf("storing usage: %w", err).Error()
	}
	if s.reporting {
		ids := make([]string, 0, len(accountIDs))
		for _, id := range accountIDs {
			ids = append(ids, id)
		}
		return h.touchReports(ctx, s, ids)
	}
	return ""
}

// ingestMeters stores a batch of meter readings, dropping dismissed accounts.
func (h *Hub) ingestMeters(ctx context.Context, s *session, e agentlink.Envelope) string {
	batch, err := agentlink.Decode[agentlink.Meters](e)
	if err != nil {
		return err.Error()
	}
	if len(batch.Reports) > agentlink.MaxBatchItems {
		return fmt.Sprintf("meters batch has %d reports, limit %d", len(batch.Reports), agentlink.MaxBatchItems)
	}

	machineID := s.machineID
	var reported []string
	for _, report := range batch.Reports {
		id, err := h.q.GetMachineReportedAccount(ctx, db.GetMachineReportedAccountParams{OrgID: s.orgID, MachineID: s.machineID, ProviderID: report.Account.ProviderID, ExternalID: report.Account.ExternalID})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err.Error()
		}
		count, err := h.quota.RecordReadings(ctx, s.orgID, id, report.Def, []meter.Reading{report.Reading}, &machineID)
		if err != nil {
			return fmt.Errorf("storing meter reading: %w", err).Error()
		}
		if s.reporting && count > 0 {
			reported = append(reported, id)
		}
	}
	return h.touchReports(ctx, s, reported)
}

func (h *Hub) touchReports(ctx context.Context, s *session, ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	if err := h.q.TouchAccountReports(ctx, db.TouchAccountReportsParams{OrgID: s.orgID, MachineID: s.machineID, AccountIds: ids}); err != nil {
		return fmt.Errorf("recording account report time: %w", err).Error()
	}
	return ""
}

// resolveAccount finds or creates the account for a ref. The upsert makes
// concurrent reports from several machines converge on one row.
func (h *Hub) resolveAccount(ctx context.Context, q *db.Queries, orgID string, item agentlink.DiscoveredAccount, reporting bool) (db.UpsertDiscoveredAccountRow, error) {
	info, ok := h.providerInfo(item.Ref.ProviderID)
	if !ok {
		return db.UpsertDiscoveredAccountRow{}, fmt.Errorf("%w %q", errUnknownProvider, item.Ref.ProviderID)
	}
	if item.Ref.ExternalID == "" {
		return db.UpsertDiscoveredAccountRow{}, errors.New("account external_id is required")
	}

	name := strings.TrimSpace(item.Label)
	if name == "" {
		name = info.Name
	}
	// Agents label keys "<provider id> key …1234"; show the catalog name.
	if rest, ok := strings.CutPrefix(name, item.Ref.ProviderID+" key "); ok {
		name = info.Name + " " + rest
	}
	kind := item.AuthKind
	if kind == "" {
		kind = string(provider.AuthAgentCapture)
	}
	externalID := item.Ref.ExternalID

	a, err := q.UpsertDiscoveredAccount(ctx, db.UpsertDiscoveredAccountParams{
		OrgID:      orgID,
		ProviderID: item.Ref.ProviderID,
		Name:       name,
		ExternalID: &externalID,
		AuthKind:   kind,
		Currency:   info.Currency,
		PlanName:   strings.TrimSpace(item.Plan),
		AutoAccept: reporting,
		// Providers whose only data source is undocumented work out of the
		// box; the account page can turn it off (Decision 9, revised).
		AllowUnofficial: !reporting && info.Unofficial,
	})
	if err != nil {
		return db.UpsertDiscoveredAccountRow{}, fmt.Errorf("upserting account: %w", err)
	}
	return a, nil
}

// discoveredDetails encodes the non-secret extras stored on account_machines.
func discoveredDetails(item agentlink.DiscoveredAccount) (json.RawMessage, error) {
	details := make(map[string]string, len(item.Details)+3)
	for k, v := range item.Details {
		details[k] = v
	}
	details["has_api_key"] = "false"
	if item.AuthKind != "" {
		details["auth_kind"] = item.AuthKind
	}
	if item.Plan != "" {
		details["plan"] = item.Plan
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return nil, fmt.Errorf("encoding account details: %w", err)
	}
	return raw, nil
}

// providerInfo finds a compiled-in catalog entry.
func (h *Hub) providerInfo(id string) (provider.Info, bool) {
	for _, p := range h.providers {
		if p.Info().ID == id {
			return p.Info(), true
		}
	}
	return provider.Info{}, false
}

// fillDetectedPlan prices an active subscription the agent identified (plan
// tier and start date in details) when the user has not entered a plan yet.
// It reports whether the plan was filled.
func (h *Hub) fillDetectedPlan(ctx context.Context, q *db.Queries, actor audit.Actor, orgID, accountID, providerID string, details map[string]string) (bool, error) {
	info, ok := h.providerInfo(providerID)
	if !ok {
		return false, nil
	}
	plan, ok := account.DetectPlan(info, details[agentlink.DetailPlanTier], details[agentlink.DetailSubscriptionStarted])
	if !ok {
		return false, nil
	}
	filled, err := account.FillDetected(ctx, q, actor, orgID, accountID, plan, time.Now())
	if err != nil {
		return false, fmt.Errorf("filling detected plan for %s: %w", accountID, err)
	}
	return filled, nil
}

// fillStoredPlan applies the plan from the details the agents already
// reported for the account, taking the most recently seen machine that
// reported both a plan tier and a subscription start.
func (h *Hub) fillStoredPlan(ctx context.Context, q *db.Queries, actor audit.Actor, orgID string, a db.Account) (bool, error) {
	rows, err := q.ListAccountMachineDetails(ctx, db.ListAccountMachineDetailsParams{OrgID: orgID, AccountID: a.ID})
	if err != nil {
		return false, fmt.Errorf("listing account machine details: %w", err)
	}
	for _, raw := range rows {
		var details map[string]string
		if err := json.Unmarshal(raw, &details); err != nil {
			continue // not written by discoveredDetails: nothing to price
		}
		if details[agentlink.DetailPlanTier] != "" && details[agentlink.DetailSubscriptionStarted] != "" {
			return h.fillDetectedPlan(ctx, q, actor, orgID, a.ID, a.ProviderID, details)
		}
	}
	return false, nil
}
