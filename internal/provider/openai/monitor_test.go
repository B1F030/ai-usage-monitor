// SPDX-License-Identifier: SUL-1.0

package openai

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/provider"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func fixtureResponse(req *http.Request, body string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestProjectKeyExpiryPreservesNullAndMissing(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		known         bool
		expiry        int64
		wantError     bool
	}{
		{"dated", `{"id":"key_a","expires_at":1796083200}`, true, 1796083200, false},
		{"explicit null", `{"id":"key_a","expires_at":null}`, true, 0, false},
		{"missing", `{"id":"key_a"}`, false, 0, false},
		{"wrong key", `{"id":"key_b","expires_at":null}`, false, 0, true},
		{"bad date", `{"id":"key_a","expires_at":-12}`, false, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := provider.NewReportingHTTPClient(slog.Default(), fixtureTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != "GET" || req.URL.Path != "/v1/organization/projects/proj_a/api_keys/key_a" {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
				}
				return fixtureResponse(req, tc.payload)
			}))
			rows, err := New(client).FetchQuota(context.Background(), provider.Credentials{Config: map[string]string{"api_key_id": "key_a", "project_id": "proj_a"}})
			if tc.wantError {
				if err == nil || len(rows) != 0 {
					t.Fatal("invalid key metadata produced a reading")
				}
				return
			}
			if err != nil || len(rows) != 1 {
				t.Fatal(rows, err)
			}
			r := rows[0]
			if r.Key != ProjectKeyExpiry || r.Used == nil || (*r.Used == 1) != tc.known {
				t.Fatal(r)
			}
			if tc.expiry == 0 && r.ResetsAt != nil || tc.expiry > 0 && (r.ResetsAt == nil || r.ResetsAt.Unix() != tc.expiry) {
				t.Fatal(r)
			}
		})
	}
}

func TestMonthlyKeyBudgetReadsOnlyKeyAttributedCosts(t *testing.T) {
	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	month := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, secondKey string
		more, wantError bool
	}{
		{"two scoped pages", "key_a", false, false}, {"mixed key", "key_b", false, true}, {"repeated cursor", "key_a", true, true}, {"missing attribution", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := provider.NewReportingHTTPClient(slog.Default(), fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				q := req.URL.Query()
				if req.Method != "GET" || req.URL.Path != "/v1/organization/costs" || q.Get("api_key_ids[]") != "key_a" || q.Get("group_by[]") != "api_key_id" || q.Get("start_time") != fmt.Sprint(month.Unix()) {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL)
				}
				if calls == 1 {
					return fixtureResponse(req, fmt.Sprintf(`{"data":[{"start_time":%d,"results":[{"api_key_id":"key_a","amount":{"value":10.001,"currency":"usd"}}]}],"has_more":true,"next_page":"next"}`, month.Unix()))
				}
				if q.Get("page") != "next" {
					t.Fatal("missing page cursor")
				}
				return fixtureResponse(req, fmt.Sprintf(`{"data":[{"start_time":%d,"results":[{"api_key_id":%q,"amount":{"value":12.344,"currency":"usd"}}]}],"has_more":%t,"next_page":"next"}`, month.AddDate(0, 0, 1).Unix(), tc.secondKey, tc.more))
			}))
			client.Now = func() time.Time { return now }
			rows, err := New(client).FetchQuota(context.Background(), provider.Credentials{Config: map[string]string{"api_key_id": "key_a", "monthly_key_budget_usd": "100"}})
			if calls != 2 || (err != nil) != tc.wantError {
				t.Fatalf("calls=%v rows=%v error=%v", calls, rows, err)
			}
			if tc.wantError {
				if len(rows) != 0 {
					t.Fatal("rejected report produced a reading")
				}
				return
			}
			if len(rows) != 1 || rows[0].Key != KeyBudget || *rows[0].Used != 2235 || *rows[0].Remaining != 7765 || !rows[0].ResetsAt.Equal(month.AddDate(0, 1, 0)) {
				t.Fatal(rows)
			}
		})
	}
}
