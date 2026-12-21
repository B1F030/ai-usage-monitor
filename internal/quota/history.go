// SPDX-License-Identifier: SUL-1.0

package quota

import (
	"context"
	"fmt"
	"math"
	"net/mail"
	"time"

	"github.com/B1F030/ai-usage-monitor/internal/auth"
	"github.com/B1F030/ai-usage-monitor/internal/db"
)

type HistoryPoint struct {
	At        time.Time  `json:"at"`
	Remaining float64    `json:"remaining"`
	Reset     *time.Time `json:"reset,omitempty"`
}

type Cycle struct {
	First     time.Time  `json:"first"`
	Last      time.Time  `json:"last"`
	Reset     time.Time  `json:"reset"`
	Days      int        `json:"days"`
	Peak      float64    `json:"peak"`
	Empty     *time.Time `json:"empty,omitempty"`
	Uncertain bool       `json:"uncertain,omitempty"`
}

type History struct {
	Account   string         `json:"account"`
	Provider  string         `json:"provider"`
	Email     string         `json:"email,omitempty"`
	Key       string         `json:"key"`
	Label     string         `json:"label"`
	Unit      string         `json:"unit"`
	Minutes   int            `json:"minutes"`
	StepHours int            `json:"stepHours"`
	Days      int            `json:"days"`
	EmptyDays int            `json:"emptyDays"`
	First     time.Time      `json:"first"`
	Latest    HistoryPoint   `json:"latest"`
	Points    []HistoryPoint `json:"points,omitempty"`
	Cycles    []Cycle        `json:"cycles,omitempty"`
	Resets    []time.Time    `json:"resets,omitempty"`
	Uncertain bool           `json:"uncertain,omitempty"`
}

// History scopes both the account and the contributing devices before grouping.
func (s *Service) History(ctx context.Context, p auth.Principal, account *string, from, to time.Time, zone *time.Location, summary bool) ([]History, error) {
	rows, err := s.q.ReportingHistory(ctx, db.ReportingHistoryParams{OrgID: p.OrgID, UserID: userIDOf(p), IsAdmin: p.IsAdmin(), AccountID: account, FromTime: from, ToTime: to})
	if err != nil {
		return nil, fmt.Errorf("reading quota history: %w", err)
	}
	out := make([]History, 0)
	for len(rows) > 0 {
		n := 1
		for n < len(rows) && rows[n].AccountID == rows[0].AccountID && rows[n].Key == rows[0].Key {
			n++
		}
		h := summarize(rows[:n], to.Sub(from), zone, summary)
		if h.Days > 0 {
			out = append(out, h)
		}
		rows = rows[n:]
	}
	return out, nil
}

func historyStep(span time.Duration, minutes int) time.Duration {
	switch {
	case span <= 24*time.Hour:
		return time.Hour
	case span <= 7*24*time.Hour:
		return 3 * time.Hour
	case minutes == 300 || span > 30*24*time.Hour:
		return 24 * time.Hour
	default:
		return 12 * time.Hour
	}
}

// Samples are ordered by capture time, including delayed device uploads.
// Bucket by wall time, but find peaks and exhaustion before downsampling.
func summarize(rows []db.ReportingHistoryRow, span time.Duration, zone *time.Location, summary bool) History {
	m := rows[0]
	h := History{Account: m.AccountID, Provider: m.ProviderID, Key: m.Key, Label: m.Label, Unit: m.Unit}
	if address, err := mail.ParseAddress(m.Name); err == nil && address.Name == "" && address.Address == m.Name {
		h.Email = address.Address
	}
	if m.WindowMinutes != nil {
		h.Minutes = int(*m.WindowMinutes)
	} else {
		switch m.Key {
		case "gemini-5h", "3p-5h":
			h.Minutes = 300
		case "gemini-weekly", "3p-weekly":
			h.Minutes = 10080
		}
	}
	step := historyStep(span, h.Minutes)
	h.StepHours = int(step / time.Hour)
	var bucket int64
	var prevDay, emptyDay string
	var cycle *Cycle
	for _, r := range rows {
		t := r.CapturedAt.UTC()
		if t.Equal(h.Latest.At) {
			continue
		}
		var left float64
		switch {
		case r.Remaining != nil:
			left = *r.Remaining
		case h.Unit == "percent" && r.Used != nil:
			left = 100 - *r.Used
		default:
			continue
		}
		if math.IsNaN(left) || math.IsInf(left, 0) || left < 0 || (h.Unit == "percent" && (left > 100 || r.Used != nil && math.Abs(*r.Used+left-100) > 0.01)) {
			continue
		}
		point := HistoryPoint{At: t, Remaining: left, Reset: r.ResetsAt}
		local := t.In(zone)
		day := local.Format(time.DateOnly)
		if h.Days == 0 {
			h.First = t
		}
		if day != prevDay {
			h.Days++
		}
		if left == 0 && day != emptyDay {
			h.EmptyDays++
			emptyDay = day
		}
		if !summary {
			_, offset := local.Zone()
			slot := (t.Unix() + int64(offset)) / int64(step/time.Second)
			if len(h.Points) == 0 || bucket != slot {
				h.Points = append(h.Points, point)
				bucket = slot
			} else if h.Minutes != 300 || left <= h.Points[len(h.Points)-1].Remaining {
				h.Points[len(h.Points)-1] = point
			}
		}
		if h.Unit == "percent" {
			if point.Reset == nil {
				h.Uncertain = true
				if cycle != nil {
					cycle.Uncertain = true
				}
				cycle = nil
			} else {
				reset := point.Reset.UTC()
				if cycle != nil && !t.Before(cycle.Reset) && reset.Sub(cycle.Reset) >= 2*time.Minute {
					h.Resets = append(h.Resets, cycle.Reset)
					cycle = nil
				}
				if cycle == nil || reset.Sub(cycle.Reset).Abs() >= 2*time.Minute {
					// A revised deadline before expiry is not proof of a reset.
					shift := cycle != nil
					if shift {
						cycle.Uncertain = true
						h.Uncertain = true
					}
					h.Cycles = append(h.Cycles, Cycle{First: t, Reset: reset, Days: 1, Uncertain: shift})
					cycle = &h.Cycles[len(h.Cycles)-1]
				} else {
					if reset.After(cycle.Reset) {
						cycle.Reset = reset
					}
					if day != prevDay {
						cycle.Days++
					}
					if left > h.Latest.Remaining+0.01 {
						cycle.Uncertain = true
						h.Uncertain = true
					}
				}
				if h.Minutes > 0 && reset.Sub(t) > time.Duration(h.Minutes)*time.Minute+2*time.Minute {
					cycle.Uncertain = true
					h.Uncertain = true
				}
				cycle.Last = t
				cycle.Peak = math.Max(cycle.Peak, 100-left)
				if left == 0 && cycle.Empty == nil {
					cycle.Empty = &t
				}
			}
		}
		h.Latest = point
		prevDay = day
	}
	return h
}
