// SPDX-License-Identifier: SUL-1.0

package claudecode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/version"
)

// AccountDiagnosis is one account's local collection state. It carries no
// token and no capture content.
type AccountDiagnosis struct {
	Ref             agentlink.AccountRef
	Label           string
	ConfigDir       string
	DefaultDir      bool
	Credential      string // "keychain", "file" or "" when neither was found
	TokenExpiresAt  time.Time
	CapturedAt      time.Time
	PollLastAttempt time.Time
	PollRetryUntil  time.Time
	ProbeStatus     int
	ProbeWindows    int
	ProbeError      string
}

// Diagnose explains why each local account is or is not being collected. With
// probe it also makes one read-only usage request per account that has a
// usable token. The token itself is never returned.
func (h *Harness) Diagnose(ctx context.Context, probe bool) []AccountDiagnosis {
	accounts := h.accounts(ctx)
	cache, _ := h.loadUsagePollCache() // a corrupt cache only costs an attempt
	if cache == nil {
		cache = &usagePollCache{}
	}
	captures := h.newestCaptures()
	now := usagePollNow().UTC()
	out := make([]AccountDiagnosis, 0, len(accounts))
	for _, a := range accounts {
		state := h.credential(ctx, a.dir, now)
		d := AccountDiagnosis{
			Ref:            a.ref,
			Label:          a.label,
			ConfigDir:      a.dir.path,
			DefaultDir:     a.dir.defaultDir,
			Credential:     state.Source,
			TokenExpiresAt: state.ExpiresAt,
			CapturedAt:     captures[a.ref.ExternalID],
		}
		if entry := cache.Accounts[a.ref.ExternalID]; entry != nil {
			d.PollLastAttempt = entry.LastAttempt
			d.PollRetryUntil = entry.RetryAfterUntil
		}
		if probe && state.Token != "" {
			status, windows, err := usageProbe(ctx, state.Token)
			d.ProbeStatus, d.ProbeWindows = status, windows
			if err != nil {
				d.ProbeError = err.Error()
			}
		}
		out = append(out, d)
	}
	return out
}

// usageProbe performs one read-only usage request and reports the HTTP status
// and how many quota windows it carried.
func usageProbe(ctx context.Context, token string) (int, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, usagePollTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, usagePollURL, nil)
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", version.AgentBinary+"/"+version.Version)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, 0, nil
	}
	var body usageResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return resp.StatusCode, 0, err
	}
	return resp.StatusCode, len(usagePollReports(agentlink.AccountRef{}, body, time.Now())), nil
}
