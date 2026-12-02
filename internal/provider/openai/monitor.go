// SPDX-License-Identifier: SUL-1.0

package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/money"
	"github.com/B1F030/ai-usage-monitor/internal/provider"
)

const (
	ProjectKeyExpiry = "openai_project_key_expiry"
	KeyBudget        = "openai_key_monthly_budget"
)

var providerID = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_-]{0,127}$")

var monitorMeters = []meter.Def{
	{Key: ProjectKeyExpiry, Label: "Project API key expiry", Unit: meter.UnitCount, ResetKind: meter.ResetFixed, Supplemental: true},
	{Key: KeyBudget, Label: "Monthly key budget remaining (monitor)", Unit: meter.UnitCurrency, UnitCurrency: "USD", ResetKind: meter.ResetCalendarMonth, Supplemental: true},
}

type monitoringConfig struct {
	keyID       string
	projectID   string
	budgetCents int64
}

func parseMonitoringConfig(config map[string]string) (monitoringConfig, error) {
	out := monitoringConfig{
		keyID:     strings.TrimSpace(config["api_key_id"]),
		projectID: strings.TrimSpace(config["project_id"]),
	}
	for _, id := range []string{out.keyID, out.projectID} {
		if id != "" && (!providerID.MatchString(id) || strings.HasPrefix(id, "sk-")) {
			return out, errors.New("use a public project or key ID; enter the secret separately")
		}
	}
	budget := strings.TrimSpace(config["monthly_key_budget_usd"])
	if (budget != "" || out.projectID != "") && out.keyID == "" {
		return out, errors.New("key ID is required to monitor project key expiry or a key budget")
	}
	if budget != "" {
		amount, err := money.ParseDecimal(budget, "USD")
		if err != nil || amount.Minor <= 0 || amount.Minor > 100_000_000 {
			return out, errors.New("monthly key budget must be between 0.01 and 1000000 USD")
		}
		out.budgetCents = amount.Minor
	}
	return out, nil
}

// ValidateMonitorConfig verifies the monitoring options before storing the account.
func (p *Provider) ValidateMonitorConfig(config map[string]string) error {
	_, err := parseMonitoringConfig(config)
	return err
}

func (p *Provider) FetchQuota(ctx context.Context, c provider.Credentials) ([]meter.Reading, error) {
	config, err := parseMonitoringConfig(c.Config)
	if err != nil {
		return nil, err
	}
	now := p.c.Now().UTC()
	var readings []meter.Reading
	var expiryErr, budgetErr error
	if config.projectID != "" {
		var reading meter.Reading
		reading, expiryErr = p.readKeyExpiry(ctx, c, config, now)
		if expiryErr == nil {
			readings = append(readings, reading)
		}
	}
	if config.budgetCents > 0 {
		var reading meter.Reading
		reading, budgetErr = p.readBudget(ctx, c, config, now)
		if budgetErr == nil {
			readings = append(readings, reading)
		}
	}
	return readings, errors.Join(expiryErr, budgetErr)
}

// The count is one when the API reports an expiry policy, zero when the field
// is absent. An explicit null is a reported no-expiry policy.
func (p *Provider) readKeyExpiry(ctx context.Context, c provider.Credentials, config monitoringConfig, now time.Time) (meter.Reading, error) {
	route := baseURL + "/organization/projects/" + config.projectID + "/api_keys/" + config.keyID
	var key struct {
		ID     string          `json:"id"`
		Expiry json.RawMessage `json:"expires_at"`
	}
	if err := p.c.GetJSON(ctx, route, p.auth(c), &key); err != nil {
		return meter.Reading{}, fmt.Errorf("reading OpenAI project key metadata: %w", err)
	}
	if key.ID != config.keyID {
		return meter.Reading{}, errors.New("OpenAI returned metadata for a different key")
	}
	observed := 0.0
	reading := meter.Reading{Key: ProjectKeyExpiry, Used: &observed, CapturedAt: now, Source: meter.SourceAPI}
	if len(key.Expiry) == 0 {
		return reading, nil
	}
	observed = 1
	if bytes.Equal(key.Expiry, []byte("null")) {
		return reading, nil
	}
	var timestamp int64
	if err := json.Unmarshal(key.Expiry, &timestamp); err != nil || timestamp <= 0 || timestamp > 253402300799 {
		return meter.Reading{}, errors.New("OpenAI returned an invalid key expiration time")
	}
	reading.ResetsAt = new(time.Unix(timestamp, 0).UTC())
	return reading, nil
}

func (p *Provider) readBudget(ctx context.Context, c provider.Credentials, config monitoringConfig, now time.Time) (meter.Reading, error) {
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	q := url.Values{
		"start_time":   {strconv.FormatInt(start.Unix(), 10)},
		"end_time":     {strconv.FormatInt(now.Add(time.Second).Unix(), 10)},
		"bucket_width": {"1d"}, "limit": {"31"},
		"api_key_ids[]": {config.keyID}, "group_by[]": {"api_key_id"},
	}
	if config.projectID != "" {
		q.Set("project_ids[]", config.projectID)
	}
	spentMicro := int64(0)
	pages := map[string]bool{}
	buckets := map[int64]bool{}
	for {
		var out struct {
			Data *[]struct {
				StartTime int64 `json:"start_time"`
				Results   *[]struct {
					KeyID  string `json:"api_key_id"`
					Amount struct {
						Value    json.Number `json:"value"`
						Currency string      `json:"currency"`
					} `json:"amount"`
				} `json:"results"`
			} `json:"data"`
			HasMore  *bool  `json:"has_more"`
			NextPage string `json:"next_page"`
		}
		if err := p.c.GetJSON(ctx, baseURL+"/organization/costs?"+q.Encode(), p.auth(c), &out); err != nil {
			return meter.Reading{}, fmt.Errorf("reading OpenAI key costs: %w", err)
		}
		if out.Data == nil || out.HasMore == nil {
			return meter.Reading{}, errors.New("OpenAI key costs report is incomplete")
		}
		for _, bucket := range *out.Data {
			if !inRange(bucket.StartTime, start, end) || bucket.Results == nil || buckets[bucket.StartTime] {
				return meter.Reading{}, errors.New("OpenAI key costs report returned an invalid bucket")
			}
			buckets[bucket.StartTime] = true
			for _, result := range *bucket.Results {
				if result.KeyID != config.keyID || !strings.EqualFold(result.Amount.Currency, "USD") {
					return meter.Reading{}, errors.New("OpenAI key costs could not be attributed to the selected key in USD")
				}
				micro, err := money.ParseMicro(result.Amount.Value.String())
				if err != nil || (micro > 0 && spentMicro > math.MaxInt64-micro) || (micro < 0 && spentMicro < math.MinInt64-micro) {
					return meter.Reading{}, errors.New("OpenAI key costs contained an invalid amount")
				}
				spentMicro += micro
			}
		}
		if !*out.HasMore {
			break
		}
		if out.NextPage == "" || pages[out.NextPage] || len(pages) >= 31 {
			return meter.Reading{}, errors.New("OpenAI key costs pagination is incomplete")
		}
		pages[out.NextPage] = true
		q.Set("page", out.NextPage)
	}
	used := math.Round(float64(spentMicro) / 10_000)
	limit := float64(config.budgetCents)
	return meter.Reading{
		Key: KeyBudget, Used: &used, Remaining: new(limit - used), Limit: &limit,
		ResetsAt: &end, CapturedAt: now, Source: meter.SourceAPI,
	}, nil
}
