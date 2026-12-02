// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"slices"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
)

// Re-check consent at delivery time. Offline messages can outlive a grant.
func (a *Agent) sharedPayload(e agentlink.Envelope) (any, bool, error) {
	grants, err := sharing.Load(a.dataDir)
	if err != nil {
		return nil, false, err
	}
	dismissed := dismissedSet(a.config())
	switch e.Type {
	case agentlink.TypeAccounts:
		v, err := agentlink.Decode[agentlink.Accounts](e)
		if err != nil {
			return nil, false, err
		}
		v.Accounts = slices.DeleteFunc(v.Accounts, func(a agentlink.DiscoveredAccount) bool { return !grants.Allows(a.Ref, time.Time{}) })
		for i := range v.Accounts {
			v.Accounts[i].HasAPIKey = false
		}
		return v, true, nil
	case agentlink.TypeMeters:
		v, err := agentlink.Decode[agentlink.Meters](e)
		if err != nil {
			return nil, false, err
		}
		v.Reports = slices.DeleteFunc(v.Reports, func(r agentlink.MeterReport) bool {
			return r.Reading.CapturedAt.IsZero() || !grants.Allows(r.Account, r.Reading.CapturedAt) || dismissed[refKey(r.Account)]
		})
		return v, len(v.Reports) > 0, nil
	case agentlink.TypeUsage:
		v, err := agentlink.Decode[agentlink.Usage](e)
		if err != nil {
			return nil, false, err
		}
		v.Events = slices.DeleteFunc(v.Events, func(r agentlink.UsageEvent) bool {
			return r.OccurredAt.IsZero() || !grants.Allows(r.Account, r.OccurredAt) || dismissed[refKey(r.Account)]
		})
		for i := range v.Events {
			v.Events[i].Project = ""
		}
		return v, len(v.Events) > 0, nil
	case agentlink.TypeStatus:
		return e.Payload, true, nil
	default:
		return nil, false, nil
	}
}
