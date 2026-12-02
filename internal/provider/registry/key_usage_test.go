// SPDX-License-Identifier: SUL-1.0

package registry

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

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBusinessKeyReportsAreIsolated(t *testing.T) {
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, vendor := range []string{"openai", "anthropic"} {
		for _, returned := range []string{"key-a", "key-b", ""} {
			t.Run(vendor+"/"+returned, func(t *testing.T) {
				calls := 0
				client := provider.NewReportingHTTPClient(slog.Default(), roundTrip(func(r *http.Request) (*http.Response, error) {
					calls++
					id, group := "api_key_ids[]", "group_by[]"
					path := "/v1/organization/usage/completions"
					body := fmt.Sprintf(`{"data":[{"start_time":%d,"results":[{"api_key_id":%q,"model":"gpt-example","output_tokens":4}]}]}`, day.Unix(), returned)
					if vendor == "anthropic" {
						id, group = "api_key_ids[]", "group_by[]"
						path = "/v1/organizations/usage_report/messages"
						body = fmt.Sprintf(`{"data":[{"starting_at":"2026-01-01T00:00:00Z","results":[{"api_key_id":%q,"model":"claude-example","output_tokens":4}]}]}`, returned)
					}
					if r.Method != "GET" || r.URL.Path != path || r.URL.Query().Get(id) != "key-a" || !strings.Contains(strings.Join(r.URL.Query()[group], ","), "api_key_id") {
						t.Fatal("unexpected reporting scope", r.URL.Path, r.URL.RawQuery)
					}
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				}))
				p, _ := ByID(All(client), vendor)
				rows, err := p.(provider.UsageFetcher).FetchUsage(context.Background(), provider.Credentials{Config: map[string]string{"api_key_id": "key-a"}}, day, day.Add(24*time.Hour))
				if calls != 1 {
					t.Fatalf("made %d requests, expected one scoped usage report", calls)
				}
				if returned == "key-a" {
					if err != nil || len(rows) != 1 || rows[0].OutputTokens != 4 || rows[0].CostMicro != nil {
						t.Fatalf("unexpected scoped rows %v %v", rows, err)
					}
				} else if err == nil || len(rows) > 0 {
					t.Fatal("mixed or unidentified usage returned")
				}
			})
		}
	}
}
