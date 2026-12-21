// SPDX-License-Identifier: SUL-1.0

package quota

import (
	"testing"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/db"
	"github.com/B1F030/ai-usage-monitor/internal/dbtest"
	"github.com/B1F030/ai-usage-monitor/internal/meter"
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
	h := summarizeWindows(rows, 30*24*time.Hour, zone, false)[0]
	if h.Days != 2 || len(h.Points) != 2 || h.Points[0].Remaining != 0 || h.Latest.Remaining != 70 || h.EmptyDays != 1 || len(h.Resets) != 1 || len(h.Cycles) != 2 || h.Cycles[0].Peak != 100 || h.Cycles[0].Empty == nil || h.Uncertain {
		t.Fatalf("unexpected history: %+v", h)
	}
	rows[3].ResetsAt = new(now.Add(7 * time.Hour))
	h = summarizeWindows(rows, 24*time.Hour, zone, true)[0]
	if !h.Uncertain || len(h.Points) != 0 || len(h.Resets) != 1 || !h.Cycles[1].Uncertain || !h.Cycles[2].Uncertain {
		t.Fatalf("unexpected shifted cycle: %+v", h)
	}
}

func TestHistoryCodexWindows(t *testing.T) {
	const week = 7 * 24 * time.Hour
	sample := func(at time.Duration, used float64, reset time.Duration) db.ReportingHistoryRow {
		return db.ReportingHistoryRow{ProviderID: "chatgpt", Key: "primary", Unit: "percent", LegacyWindowMinutes: new(int32(10080)),
			CapturedAt: now.Add(at), Used: &used, ResetsAt: new(now.Add(reset))}
	}
	rows := []db.ReportingHistoryRow{sample(0, 0, week), sample(time.Hour, 0, week+time.Hour+time.Second)}
	h := summarizeWindows(rows, 24*time.Hour, time.UTC, false)[0]
	if !h.Latest.Pending || len(h.Points) != 2 || len(h.Cycles) != 0 || len(h.Resets) != 0 || h.Uncertain {
		t.Fatalf("idle estimates: %+v", h)
	}
	start := 2 * time.Hour
	due := start + week
	rows = append(rows, sample(start, 1, due), sample(due-time.Hour, 95, due), sample(due, 0, due+week), sample(due+time.Hour, 3, due+week+time.Hour))
	h = summarizeWindows(rows, 2*week, time.UTC, true)[0]
	if h.Latest.Pending || len(h.Cycles) != 2 || h.Cycles[0].Peak != 95 || !h.Cycles[0].First.Equal(now.Add(start)) ||
		len(h.Resets) != 1 || !h.Resets[0].Equal(now.Add(due)) || h.Uncertain || len(h.Points) != 0 {
		t.Fatalf("normal boundary: %+v", h)
	}
	recovery := due + 2*time.Hour
	rows = append(rows, sample(recovery, 0, recovery+week), sample(recovery+time.Hour, 0, recovery+week+time.Hour))
	h = summarizeWindows(rows, 2*week, time.UTC, false)[0]
	if !h.Uncertain || len(h.EarlyResets) != 1 || !h.EarlyResets[0].Equal(now.Add(recovery)) || len(h.Resets) != 1 ||
		len(h.Cycles) != 2 || !h.Cycles[1].Uncertain || h.Cycles[1].Peak != 3 || !h.Latest.Pending {
		t.Fatalf("early recovery: %+v", h)
	}
	rows = []db.ReportingHistoryRow{sample(0, 90, week), sample(time.Hour, 5, week+time.Hour)}
	h = summarizeWindows(rows, week, time.UTC, true)[0]
	if len(h.EarlyResets) != 1 || len(h.Resets) != 0 || len(h.Cycles) != 2 || h.Cycles[0].Peak != 90 || !h.Cycles[0].Uncertain || h.Cycles[1].Uncertain {
		t.Fatalf("partial recovery: %+v", h)
	}
	rows[1] = sample(week+time.Hour, 5, 2*week)
	h = summarizeWindows(rows, 2*week, time.UTC, true)[0]
	if !h.Uncertain || len(h.Resets) != 0 || len(h.EarlyResets) != 0 {
		t.Fatalf("unobserved boundary: %+v", h)
	}
	rows[1] = sample(time.Hour, 99, 4*week)
	rows = append(rows, sample(2*time.Hour, 0, week+time.Hour))
	groups := summarizeWindows(rows, week, time.UTC, true)
	if len(groups) != 2 || groups[0].Minutes != 10080 || groups[0].Cycles[0].Peak != 90 || groups[1].Minutes != 0 ||
		len(groups[0].EarlyResets) != 0 || len(groups[0].Cycles) != 2 || !groups[0].Cycles[0].Uncertain ||
		!groups[1].Uncertain || len(groups[1].Cycles) != 0 || groups[1].Latest.Remaining != 1 {
		t.Fatalf("ambiguous legacy duration: %+v", groups)
	}
	rows = []db.ReportingHistoryRow{sample(0, 0, week-time.Hour), sample(time.Hour, 0, week-time.Hour)}
	h = summarizeWindows(rows, week, time.UTC, true)[0]
	if h.Latest.Pending || len(h.Cycles) != 1 || h.Uncertain {
		t.Fatalf("fixed zero-use deadline: %+v", h)
	}
	rows[1].ResetsAt = nil
	h = summarizeWindows(rows, week, time.UTC, true)[0]
	if !h.Uncertain || !h.Cycles[0].Uncertain || h.Latest.Pending || len(h.Resets) != 0 {
		t.Fatalf("unknown deadline: %+v", h)
	}
}

func TestHistoryStoredDuration(t *testing.T) {
	ctx := t.Context()
	pool := dbtest.New(t)
	org := dbtest.DefaultOrgID(t, pool)
	var account, device string
	err := pool.QueryRow(ctx, `
WITH a AS (INSERT INTO accounts(org_id,provider_id,name,auth_kind,currency) VALUES ($1,'chatgpt','private','agent_capture','USD') RETURNING id),
d AS (INSERT INTO machines(org_id,name,hostname,fingerprint,os,arch,agent_version,token_hash) VALUES ($1,'a','a','a','a','a','a','a') RETURNING id)
INSERT INTO account_machines(org_id,account_id,machine_id,harness) SELECT $1,a.id,d.id,'codex' FROM a,d RETURNING account_id,machine_id`, org).Scan(&account, &device)
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(pool, nil, nil, nil)
	for i, minutes := range []int{10080, 43200, 300} {
		at := now.Add(time.Duration(i) * time.Hour)
		r := meter.Reading{Key: "primary", CapturedAt: at, Used: new(float64(i + 1)), ResetsAt: new(at.Add(time.Duration(minutes) * time.Minute)), Source: meter.SourceAppServer}
		if n, err := s.RecordReadings(ctx, org, account, pct(r.Key, minutes), []meter.Reading{r}, &device); err != nil || n != 1 {
			t.Fatalf("inserted %d: %v", n, err)
		}
	}
	h, err := s.History(ctx, auth.Principal{OrgID: org, Role: auth.RoleAdmin}, &account, now, now.Add(3*time.Hour), time.UTC, true)
	if err != nil || len(h) != 3 || h[0].Minutes != 10080 || h[0].Label != "Weekly limit" || h[1].Minutes != 43200 || h[2].Minutes != 300 ||
		len(h[0].Cycles) != 1 || h[0].Cycles[0].Peak != 1 {
		t.Fatalf("reused key: %+v, err = %v", h, err)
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
	if _, err = pool.Exec(ctx, "UPDATE quota_readings SET source='api' WHERE org_id=$1", org); err != nil {
		t.Fatal(err)
	}
	check(0) // API readings are not a permitted source for this provider.
	if _, err = pool.Exec(ctx, "UPDATE accounts SET provider_id='antigravity' WHERE org_id=$1", org); err != nil {
		t.Fatal(err)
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
