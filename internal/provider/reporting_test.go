// SPDX-License-Identifier: SUL-1.0

package provider

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOnlyReportingRoutesReachNetwork(t *testing.T) {
	calls := 0
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})
	client := NewReportingHTTPClient(slog.Default(), next)
	client.MaxRetries = 0
	for _, tc := range []struct {
		method, url string
		allowed     bool
	}{
		{"GET", "https://api.openai.com/v1/organization/projects/proj_a/api_keys/key_a", true},
		{"POST", "https://api.openai.com/v1/organization/projects/proj_a/api_keys/key_a", false},
		{"DELETE", "https://api.openai.com/v1/organization/projects/proj_a/api_keys/key_a", false},
		{"GET", "https://api.openai.com/v1/organization/projects/proj_a/api_keys/key_a%2F..", false},
		{"GET", "https://api.openai.com/dashboard/billing/credit_grants", false},
		{"GET", "https://api.openai.com/v1/organization/usage/completions?start_time=1", true},
		{"GET", "https://api.anthropic.com/v1/organizations/usage_report/messages", true},
		{"GET", "https://openrouter.ai/api/v1/key", true},
		{"POST", "https://management-api.x.ai/v1/billing/teams/example/usage", true},
		{"POST", "https://api.openai.com/v1/responses", false},
		{"POST", "https://api.openai.com/v1/chat/completions", false},
		{"POST", "https://api.anthropic.com/v1/messages", false},
		{"POST", "https://api.anthropic.com/v1/messages/count_tokens", false},
		{"GET", "https://api.anthropic.com/api/oauth/usage", false},
		{"POST", "https://generativelanguage.googleapis.com/v1beta/models/example:generateContent", false},
		{"POST", "https://openrouter.ai/api/v1/chat/completions", false},
		{"GET", "https://openrouter.ai/api/v1/key/../chat/completions", false},
		{"GET", "https://api.openai.com:9999/v1/organization/costs", false},
		{"GET", "http://api.openai.com/v1/organization/costs", false},
		{"GET", "https://other.invalid/v1/organization/costs", false},
	} {
		before := calls
		err := client.SendJSON(context.Background(), tc.method, tc.url, nil, nil, &struct{}{})
		if (err == nil) != tc.allowed || (calls != before) != tc.allowed {
			t.Errorf("%s %s allowed=%v calls=%d err=%v", tc.method, tc.url, tc.allowed, calls-before, err)
		}
	}
}

func TestReportingRedirectDoesNotReachInference(t *testing.T) {
	calls := 0
	client := NewReportingHTTPClient(slog.Default(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 307, Header: http.Header{"Location": {"https://api.openai.com/v1/responses"}}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	}))
	err := client.GetJSON(context.Background(), "https://api.openai.com/v1/organization/costs", nil, &struct{}{})
	if err == nil || calls != 1 {
		t.Fatalf("redirect was followed or accepted: calls=%d err=%v", calls, err)
	}
}
