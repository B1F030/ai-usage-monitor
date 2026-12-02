// SPDX-License-Identifier: SUL-1.0

package provider

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
)

var errRouteDenied = errors.New("outbound route is not a monitoring endpoint")

var getReports = map[string][]string{
	"api.openai.com":    {"/v1/organization/usage/completions", "/v1/organization/costs"},
	"api.anthropic.com": {"/v1/organizations/usage_report/messages", "/v1/organizations/cost_report"},
	"api.deepseek.com":  {"/user/balance"},
	"api.moonshot.ai":   {"/v1/users/me/balance"}, "api.moonshot.cn": {"/v1/users/me/balance"},
	"openrouter.ai":                     {"/api/v1/key", "/api/v1/credits", "/api/v1/activity"},
	"generativelanguage.googleapis.com": {"/v1beta/models"}, "api.typesafe.ai": {"/v1/models"},
	"api.z.ai":                  {"/api/monitor/usage/quota/limit", "/api/biz/account/query-customer-account-report"},
	"open.bigmodel.cn":          {"/api/monitor/usage/quota/limit", "/api/biz/account/query-customer-account-report"},
	"management-api.x.ai":       {"/auth/management-keys/validation"},
	"raw.githubusercontent.com": {"/BerriAI/litellm/main/model_prices_and_context_window.json"},
	"www.ecb.europa.eu":         {"/stats/eurofxref/eurofxref-hist-90d.xml", "/stats/eurofxref/eurofxref-hist.xml"},
}
var openAIProjectKey = regexp.MustCompile(`^/v1/organization/projects/[A-Za-z0-9_][A-Za-z0-9_-]{0,127}/api_keys/[A-Za-z0-9_][A-Za-z0-9_-]{0,127}$`)
var githubBilling = regexp.MustCompile(`^/users/[A-Za-z0-9-]+/settings/billing/ai_credit/usage$`)
var xBilling = regexp.MustCompile(`^/v1/billing/teams/[A-Za-z0-9_-]+/(invoices|prepaid/balance)$`)
var xUsage = regexp.MustCompile(`^/v1/billing/teams/[A-Za-z0-9_-]+/usage$`)
var fxRange = regexp.MustCompile(`^/v1/[0-9]{4}-[0-9]{2}-[0-9]{2}\.\.[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

type reportingTransport struct{ next http.RoundTripper }

func (t reportingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	u := r.URL
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.RawPath != "" || u.Host != u.Hostname() {
		return nil, errRouteDenied
	}
	allowed := false
	switch r.Method {
	case http.MethodGet:
		allowed = slices.Contains(getReports[u.Host], u.Path) ||
			(u.Host == "api.openai.com" && openAIProjectKey.MatchString(u.Path)) ||
			(u.Host == "management-api.x.ai" && xBilling.MatchString(u.Path)) ||
			(u.Host == "api.github.com" && githubBilling.MatchString(u.Path)) ||
			(u.Host == "api.frankfurter.dev" && fxRange.MatchString(u.Path))
	case http.MethodPost:
		allowed = u.Host == "management-api.x.ai" && xUsage.MatchString(u.Path)
	}
	if !allowed {
		return nil, errRouteDenied
	}
	return t.next.RoundTrip(r)
}

// NewReportingHTTPClient enforces a default-deny route policy before every
// native provider request, including pagination, validation and retries.
func NewReportingHTTPClient(log *slog.Logger, rt http.RoundTripper) *HTTPClient {
	if rt == nil {
		rt = http.DefaultTransport
	}
	return NewHTTPClient(log, reportingTransport{rt})
}
