// SPDX-License-Identifier: SUL-1.0

package syncer

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/account"
	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/dbtest"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
	"github.com/B1F030/ai-usage-monitor/internal/provider"
	"github.com/B1F030/ai-usage-monitor/internal/provider/openai"
	"github.com/B1F030/ai-usage-monitor/internal/quota"
	"github.com/B1F030/ai-usage-monitor/internal/secrets"
	"github.com/B1F030/ai-usage-monitor/internal/usage"
)

type reportFixture func(*http.Request) (*http.Response, error)

func (r reportFixture) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func TestOpenAIKeyObservationsSurvivePartialReportingFailure(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	orgID := dbtest.DefaultOrgID(t, pool)
	principal := auth.Principal{OrgID: orgID, Role: auth.RoleAdmin, Kind: auth.ActorSystem, Label: "test"}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	var testKey [32]byte
	testKey[0] = 1
	store, err := secrets.NewBuiltin(pool, testKey[:])
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	expiry := now.Add(15 * 24 * time.Hour).Unix()
	costFails := false
	client := provider.NewReportingHTTPClient(log, reportFixture(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" {
			t.Fatalf("unexpected request method %q", req.Method)
		}
		status, body := 200, ""
		switch req.URL.Path {
		case "/v1/organization/usage/completions":
			body = `{"data":[],"has_more":false}`
		case "/v1/organization/projects/proj_fixture/api_keys/key_fixture":
			body = fmt.Sprintf(`{"id":"key_fixture","expires_at":%d}`, expiry)
		case "/v1/organization/costs":
			if costFails {
				status, body = 400, `{"error":{"message":"fixture report unavailable"}}`
			} else {
				body = fmt.Sprintf(`{"data":[{"start_time":%d,"results":[{"api_key_id":"key_fixture","amount":{"value":12.5,"currency":"usd"}}]}],"has_more":false}`, month.Unix())
			}
		default:
			t.Fatalf("unexpected request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}))
	client.Now = func() time.Time { return now }
	vendor := openai.New(client)
	providers := []provider.Provider{vendor}
	accounts := account.NewService(pool, store, providers, log)
	quotas := quota.NewService(pool, log, func(id string) (provider.Info, bool) { return vendor.Info(), id == "openai" }, nil)
	monitor := NewService(pool, log, providers, store, quotas, usage.NewService(pool, nil, log), nil)
	monitor.now = func() time.Time { return now }
	a, err := accounts.Create(ctx, principal, account.CreateInput{
		ProviderID: "openai", Name: "OpenAI fixture", Secret: new("fixture-only"),
		Config: new(map[string]string{"api_key_id": "key_fixture", "project_id": "proj_fixture", "monthly_key_budget_usd": "100"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := monitor.Sync(ctx, orgID, a.ID); err != nil {
		t.Fatal(err)
	}
	costFails = true
	now = now.Add(time.Minute)
	expiry += 3600
	if err := monitor.Sync(ctx, orgID, a.ID); err == nil {
		t.Fatal("failed Costs report marked as successful")
	}
	cards, err := quotas.Overview(ctx, principal, &a.ID)
	if err != nil || len(cards) != 1 {
		t.Fatal(cards, err)
	}
	seen := map[string]bool{}
	for _, m := range cards[0].Meters {
		switch m.Def.Key {
		case openai.ProjectKeyExpiry:
			if m.Latest == nil || m.Latest.ResetsAt == nil || m.Latest.ResetsAt.Unix() != expiry || !m.Latest.CapturedAt.Equal(now) {
				t.Fatal("valid metadata discarded", m.Latest)
			}
		case openai.KeyBudget:
			if m.Latest == nil || m.Latest.Remaining == nil || *m.Latest.Remaining != 8750 || m.Latest.CapturedAt.Equal(now) {
				t.Fatal("failed report replaced valid balance", m.Latest)
			}
		default:
			continue
		}
		seen[m.Def.Key] = true
	}
	if len(seen) != 2 {
		t.Fatal("missing dashboard metrics", seen)
	}
	if _, err := quotas.RecordManualReading(ctx, principal, a.ID, openai.KeyBudget, meter.Reading{Remaining: new(0.0)}); err != quota.ErrManualConflict {
		t.Fatal("manual input overwrote provider reading", err)
	}
}
