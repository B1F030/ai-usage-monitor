// SPDX-License-Identifier: SUL-1.0

package quota

import (
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/db"
	"github.com/B1F030/ai-usage-monitor/internal/dbtest"
)

func TestHistoryWindows(t *testing.T) {
	sample := func(delta time.Duration, used float64, reset time.Duration) db.ReportingHistoryRow {
		return db.ReportingHistoryRow{Key: "gemini-5h", Unit: "percent", CapturedAt: now.Add(delta), Used: &used, ResetsAt: new(now.Add(reset))}
	}
	rows := []db.ReportingHistoryRow{
		sample(0, 20, time.Hour), sample(10*time.Minute, 100, time.Hour+time.Second),
		sample(10*time.Minute, 100, time.Hour), sample(2*time.Hour, 3, 6*time.Hour),
		sample(3*time.Hour, 200, 6*time.Hour), sample(5*time.Hour, 30, 6*time.Hour),
	}
	zone := time.FixedZone("", 8*3600)
	h := summarize(rows, 30*24*time.Hour, zone, false)
	if h.Days != 2 || len(h.Points) != 2 || h.Points[0].Remaining != 0 || h.Latest.Remaining != 70 || h.EmptyDays != 1 || len(h.Resets) != 1 || len(h.Cycles) != 2 || h.Cycles[0].Peak != 100 || h.Cycles[0].Empty == nil || h.Uncertain {
		t.Fatalf("unexpected history: %+v", h)
	}
	rows[3].ResetsAt = new(now.Add(7 * time.Hour))
	h = summarize(rows, 24*time.Hour, zone, true)
	if !h.Uncertain || len(h.Points) != 0 || len(h.Resets) != 1 || !h.Cycles[1].Uncertain || !h.Cycles[2].Uncertain {
		t.Fatalf("unexpected shifted cycle: %+v", h)
	}
}

func TestHistoryGrants(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.New(t)
	org := dbtest.DefaultOrgID(t, pool)
	_, err := pool.Exec(ctx, `
WITH a AS (INSERT INTO accounts(org_id,provider_id,name,auth_kind,currency) VALUES ($1,'chatgpt','private','agent_capture','USD') RETURNING id),
d AS (INSERT INTO machines(org_id,name,hostname,fingerprint,os,arch,agent_version,token_hash) VALUES ($1,'a','a','a','a','a','a','a') RETURNING id),
link AS (INSERT INTO account_machines(org_id,account_id,machine_id,harness) SELECT $1,a.id,d.id,'codex' FROM a,d),
m AS (INSERT INTO quota_meters(org_id,account_id,key,label,unit,reset_kind) SELECT $1,a.id,'primary','Weekly limit','percent','fixed' FROM a RETURNING id)
INSERT INTO quota_readings(org_id,meter_id,machine_id,captured_at,used,source)
SELECT $1,m.id,d.id,now()-interval '1 hour',25,'app_server' FROM m,d`, org)
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(pool, nil, nil, nil)
	p := auth.Principal{OrgID: org, Role: auth.RoleAdmin}
	check := func(want int) {
		t.Helper()
		end := time.Now()
		h, err := s.History(ctx, p, nil, end.Add(-24*time.Hour), end, time.UTC, false)
		if err != nil || len(h) != want || len(h) > 0 && (h[0].Email != "" || h[0].Points[0].Remaining != 75) {
			t.Fatalf("history = %+v, err = %v", h, err)
		}
	}
	check(1)
	p.Role = auth.RoleViewer
	check(0)
	p.Role = auth.RoleAdmin
	if _, err = pool.Exec(ctx, "UPDATE machines SET revoked_at=now() WHERE org_id=$1", org); err != nil {
		t.Fatal(err)
	}
	check(0)
}
