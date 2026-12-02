// SPDX-License-Identifier: SUL-1.0

package machine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/B1F030/ai-usage-monitor/internal/audit"
	"github.com/B1F030/ai-usage-monitor/internal/auth"
)

var reportingSlug = regexp.MustCompile(`^employee-[0-9a-f]{64}$`)

func (s *Service) CreateReportingToken(ctx context.Context, subject string) (CreatedToken, error) {
	slug := "employee-" + subject
	if !reportingSlug.MatchString(slug) {
		return CreatedToken{}, errors.New("invalid reporting subject")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return CreatedToken{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.q.WithTx(tx)
	id, err := q.InsertReportingOrg(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		org, lookupErr := q.GetOrgBySlug(ctx, slug)
		id, err = org.ID, lookupErr
	} else if err == nil {
		if err = q.InsertReportingOrgSettings(ctx, id); err == nil {
			err = audit.Write(ctx, q, reportingPrincipal(id).Actor(), audit.Entry{
				Action: "reporting_org.create", TargetKind: "org", TargetID: id,
			})
		}
	}
	if err != nil {
		return CreatedToken{}, fmt.Errorf("initializing reporting org: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CreatedToken{}, err
	}
	return s.createEnrollToken(ctx, reportingPrincipal(id), nil, false, 15*time.Minute)
}

func reportingPrincipal(id string) auth.Principal {
	return auth.Principal{OrgID: id, Kind: auth.ActorSystem, Role: auth.RoleAdmin, Label: "cost platform"}
}

func (s *Service) ReportingPrincipal(ctx context.Context, subject string) (auth.Principal, error) {
	slug := "employee-" + subject
	if !reportingSlug.MatchString(slug) {
		return auth.Principal{}, errors.New("invalid reporting subject")
	}
	org, err := s.q.GetOrgBySlug(ctx, slug)
	if err != nil {
		return auth.Principal{}, err
	}
	return reportingPrincipal(org.ID), nil
}

func (s *Service) IsReportingOrg(ctx context.Context, orgID string) (bool, error) {
	org, err := s.q.GetOrg(ctx, orgID)
	return reportingSlug.MatchString(org.Slug), err
}
