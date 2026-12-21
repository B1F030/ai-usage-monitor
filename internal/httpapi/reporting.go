// SPDX-License-Identifier: SUL-1.0

package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/quota"
)

var reportingSubject = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) mountReporting(mux *http.ServeMux, token string) {
	wanted := sha256.Sum256([]byte("Bearer " + token))
	protect := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
			if subtle.ConstantTimeCompare(got[:], wanted[:]) != 1 {
				WriteError(w, http.StatusUnauthorized, "unauthorized", "bridge authorization required")
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("POST /internal/reporting/enroll", protect(s.reportingEnroll))
	mux.HandleFunc("POST /internal/reporting/usage", protect(s.reportingUsage))
	mux.HandleFunc("POST /internal/reporting/history", protect(s.reportingHistory))
	mux.HandleFunc("POST /internal/reporting/account-history", s.viewerHistory)
}

func reportingRequest(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid reporting request")
		return false
	}
	return true
}

func (s *Server) reportingFailure(w http.ResponseWriter, r *http.Request, err error) {
	s.Log.ErrorContext(r.Context(), "employee reporting bridge", "err", err)
	WriteError(w, http.StatusServiceUnavailable, "unavailable", "reporting temporarily unavailable")
}

func (s *Server) reportingEnroll(w http.ResponseWriter, r *http.Request) {
	var body struct{ Subject string }
	if !reportingRequest(w, r, &body) {
		return
	}
	if !reportingSubject.MatchString(body.Subject) {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid subject")
		return
	}
	token, err := s.Machines.CreateReportingToken(r.Context(), body.Subject)
	if err != nil {
		s.reportingFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		HubURL       string     `json:"hub_url"`
		OrgID        string     `json:"org_id"`
		HubPublicKey string     `json:"hub_public_key"`
		Token        string     `json:"token"`
		Expires      *time.Time `json:"expires"`
	}{token.HubURL, token.OrgID, token.HubPublicKey, token.Raw, token.Token.ExpiresAt})
}

type reportingAccount struct {
	Account struct {
		ID         string `json:"id"`
		ProviderID string `json:"provider_id"`
		Email      string `json:"email,omitempty"`
	} `json:"account"`
	Meters  []MeterView       `json:"meters"`
	Reports []reportingDevice `json:"reports"`
}

type reportingDevice struct {
	MachineID     string                `json:"machine_id"`
	LastSeenAt    time.Time             `json:"last_seen_at"`
	MachineSeenAt *time.Time            `json:"machine_seen_at,omitempty"`
	Online        *bool                 `json:"online,omitempty"`
	Poll          *agentlink.PollStatus `json:"poll,omitempty"`
}

func (s *Server) reportingUsage(w http.ResponseWriter, r *http.Request) {
	var body struct{ Subjects []string }
	if !reportingRequest(w, r, &body) {
		return
	}
	if len(body.Subjects) == 0 || len(body.Subjects) > 12 {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid subject count")
		return
	}
	out := make(map[string][]reportingAccount, len(body.Subjects))
	for _, subject := range body.Subjects {
		if !reportingSubject.MatchString(subject) {
			WriteError(w, http.StatusBadRequest, "bad_request", "invalid subject")
			return
		}
		principal, err := s.Machines.ReportingPrincipal(r.Context(), subject)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			s.reportingFailure(w, r, err)
			return
		}
		ctx := auth.WithPrincipal(r.Context(), principal)
		quotas, err := s.ListQuotas(ctx, ListQuotasRequestObject{})
		if err != nil {
			s.reportingFailure(w, r, err)
			return
		}
		meters := make(map[string][]MeterView)
		for _, quota := range quotas.(ListQuotas200JSONResponse) {
			meters[quota.Account.Id] = quota.Meters
		}
		active, err := s.Accounts.List(ctx, principal, "active", false, "")
		if err != nil {
			s.reportingFailure(w, r, err)
			return
		}
		out[subject] = make([]reportingAccount, 0, len(active))
		for _, account := range active {
			reports, err := s.Accounts.Machines(ctx, principal, account.ID)
			if err != nil {
				s.reportingFailure(w, r, err)
				return
			}
			card := reportingAccount{Meters: meters[account.ID], Reports: make([]reportingDevice, 0, len(reports))}
			card.Account.ID = account.ID
			card.Account.ProviderID = account.ProviderID
			if address, err := mail.ParseAddress(account.Name); err == nil && address.Name == "" && address.Address == account.Name {
				card.Account.Email = address.Address
			}
			for _, report := range reports {
				if report.RevokedAt != nil {
					continue
				}
				device := reportingDevice{MachineID: report.MachineID, LastSeenAt: report.LastSeenAt, MachineSeenAt: report.MachineSeenAt}
				if s.AgentHub != nil {
					online, poll := s.AgentHub.Probe(report.MachineID, report.Harness)
					device.Online = &online
					device.Poll = poll
				}
				card.Reports = append(card.Reports, device)
			}
			out[subject] = append(out[subject], card)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

type historyRequest struct {
	Subject   string    `json:"subject"`
	AccountID string    `json:"account_id"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Offset    int       `json:"utc_offset_minutes"`
	Summary   bool      `json:"summary"`
}

func (s *Server) reportingHistory(w http.ResponseWriter, r *http.Request) {
	var body historyRequest
	if !reportingRequest(w, r, &body) {
		return
	}
	if !reportingSubject.MatchString(body.Subject) || body.AccountID != "" {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid subject")
		return
	}
	p, err := s.Machines.ReportingPrincipal(r.Context(), body.Subject)
	if errors.Is(err, pgx.ErrNoRows) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]quota.History{})
		return
	}
	if err != nil {
		s.reportingFailure(w, r, err)
		return
	}
	s.writeHistory(w, r, p, nil, body)
}

// An explicit account binding needs the viewer's grants. A bridge token
// must never authorize an arbitrary account outside a reporting org.
func (s *Server) viewerHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p, ok := auth.FromContext(r.Context())
	if !ok || p.Kind != auth.ActorAPIToken || !p.Role.AtLeast(auth.RoleViewer) {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "viewer authorization required")
		return
	}
	var body historyRequest
	if !reportingRequest(w, r, &body) {
		return
	}
	if body.Subject != "" || !historyAccount.MatchString(body.AccountID) {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid account")
		return
	}
	s.writeHistory(w, r, p, &body.AccountID, body)
}

var historyAccount = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

func (s *Server) writeHistory(w http.ResponseWriter, r *http.Request, p auth.Principal, account *string, b historyRequest) {
	if !b.From.Before(b.To) || b.To.Sub(b.From) > 90*24*time.Hour || b.To.After(time.Now().Add(time.Minute)) || b.Offset < -720 || b.Offset > 840 {
		WriteError(w, http.StatusBadRequest, "bad_request", "invalid time range")
		return
	}
	result, err := s.Quota.History(r.Context(), p, account, b.From, b.To, time.FixedZone("", b.Offset*60), b.Summary)
	if err != nil {
		s.reportingFailure(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
