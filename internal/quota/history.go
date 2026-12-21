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
	Pending   bool       `json:"pending,omitempty"`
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
	Account     string         `json:"account"`
	Provider    string         `json:"provider"`
	Email       string         `json:"email,omitempty"`
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Unit        string         `json:"unit"`
	Minutes     int            `json:"minutes"`
	StepHours   int            `json:"stepHours"`
	Days        int            `json:"days"`
	EmptyDays   int            `json:"emptyDays"`
	First       time.Time      `json:"first"`
	Latest      HistoryPoint   `json:"latest"`
	Points      []HistoryPoint `json:"points,omitempty"`
	Cycles      []Cycle        `json:"cycles,omitempty"`
	Resets      []time.Time    `json:"resets,omitempty"`
	EarlyResets []time.Time    `json:"earlyResets,omitempty"`
	Uncertain   bool           `json:"uncertain,omitempty"`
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
		out = append(out, summarizeWindows(rows[:n], to.Sub(from), zone, summary)...)
		rows = rows[n:]
	}
	return out, nil
}

const resetTolerance = 2 * time.Minute

func historyMinutes(r db.ReportingHistoryRow) int {
	minutes := r.WindowMinutes
	if minutes == nil {
		minutes = r.LegacyWindowMinutes
		// A deadline beyond the old definition cannot safely be attributed to it.
		if minutes != nil && r.ResetsAt != nil && r.ResetsAt.Sub(r.CapturedAt) > time.Duration(*minutes)*time.Minute+resetTolerance {
			return 0
		}
	}
	if minutes != nil && *minutes > 0 {
		return int(*minutes)
	}
	switch r.Key {
	case "gemini-5h", "3p-5h":
		return 300
	case "gemini-weekly", "3p-weekly":
		return 10080
	}
	return 0
}

type historySeries struct {
	History
	cycle             *Cycle
	bucket            int64
	prevDay, emptyDay string
}

// A key may switch limits and later switch back. Keep each duration's
// observations together, but never infer a transition across another limit.
func summarizeWindows(rows []db.ReportingHistoryRow, span time.Duration, zone *time.Location, summary bool) []History {
	var order []*historySeries
	groups := make(map[int]*historySeries)
	var previous *historySeries
	for _, row := range rows {
		minutes := historyMinutes(row)
		h := groups[minutes]
		if h == nil {
			h = newSeries(row, minutes, span)
			order = append(order, h)
			groups[minutes] = h
		}
		if previous != nil && previous != h {
			previous.Uncertain = true
			if previous.cycle != nil {
				previous.cycle.Uncertain = true
				previous.cycle = nil
			}
		}
		h.add(row, zone, summary)
		previous = h
	}
	out := make([]History, 0, len(order))
	for _, h := range order {
		if h.Days > 0 {
			out = append(out, h.History)
		}
	}
	return out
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

func newSeries(m db.ReportingHistoryRow, minutes int, span time.Duration) *historySeries {
	h := History{Account: m.AccountID, Provider: m.ProviderID, Key: m.Key, Label: m.Label, Unit: m.Unit}
	if address, err := mail.ParseAddress(m.Name); err == nil && address.Name == "" && address.Address == m.Name {
		h.Email = address.Address
	}
	h.Minutes = minutes
	if h.Provider == "chatgpt" && h.Unit == "percent" {
		switch h.Minutes {
		case 0:
			h.Label = "Unknown window"
		case 300:
			h.Label = "5-hour limit"
		case 10080:
			h.Label = "Weekly limit"
		default:
			h.Label = fmt.Sprintf("%d-minute window", h.Minutes)
		}
	}
	step := historyStep(span, h.Minutes)
	h.StepHours = int(step / time.Hour)
	return &historySeries{History: h}
}

// Samples arrive in capture order. Bucket by wall time but retain peaks
// and exhaustion from the full stream.
func (h *historySeries) add(r db.ReportingHistoryRow, zone *time.Location, summary bool) {
	t := r.CapturedAt.UTC()
	if t.Equal(h.Latest.At) {
		return
	}
	var left float64
	switch {
	case r.Remaining != nil:
		left = *r.Remaining
	case h.Unit == "percent" && r.Used != nil:
		left = 100 - *r.Used
	default:
		return
	}
	if math.IsNaN(left) || math.IsInf(left, 0) || left < 0 || (h.Unit == "percent" && (left > 100 || r.Used != nil && math.Abs(*r.Used+left-100) > 0.01)) {
		return
	}
	point := HistoryPoint{At: t, Remaining: left, Reset: r.ResetsAt}
	// Before first use Codex may report "now + window" on every poll.
	// Keep the observation, but don't turn that estimate into a cycle.
	point.Pending = h.Provider == "chatgpt" && h.Unit == "percent" && h.Minutes > 0 && left == 100 && point.Reset != nil &&
		(point.Reset.Sub(t)-time.Duration(h.Minutes)*time.Minute).Abs() <= resetTolerance
	local := t.In(zone)
	day := local.Format(time.DateOnly)
	if h.Days == 0 {
		h.First = t
	}
	if day != h.prevDay {
		h.Days++
	}
	if left == 0 && day != h.emptyDay {
		h.EmptyDays++
		h.emptyDay = day
	}
	if !summary {
		_, offset := local.Zone()
		slot := (t.Unix() + int64(offset)) / int64(h.StepHours*3600)
		if len(h.Points) == 0 || h.bucket != slot {
			h.Points = append(h.Points, point)
			h.bucket = slot
		} else if h.Minutes != 300 || left <= h.Points[len(h.Points)-1].Remaining {
			h.Points[len(h.Points)-1] = point
		}
	}
	if h.Unit == "percent" {
		h.cycle = h.observeCycle(h.cycle, point, day != h.prevDay)
	}
	h.Latest = point
	h.prevDay = day
}

func (h *History) observeCycle(cycle *Cycle, point HistoryPoint, newDay bool) *Cycle {
	codex := h.Provider == "chatgpt"
	window := time.Duration(h.Minutes) * time.Minute
	if point.Reset == nil || (codex && window == 0) {
		h.Uncertain = true
		if cycle != nil {
			cycle.Uncertain = true
		}
		return nil
	}

	t, reset := point.At, point.Reset.UTC()
	if codex && cycle != nil && t.Sub(cycle.Last) >= window {
		// A whole window may be missing. Do not infer a boundary across the gap.
		if window >= 24*time.Hour {
			h.Uncertain = true
		}
		cycle = nil
	}
	if cycle != nil && !t.Before(cycle.Reset) && reset.Sub(cycle.Reset) >= resetTolerance {
		h.Resets = append(h.Resets, cycle.Reset)
		cycle = nil
	}

	recovered := point.Remaining > h.Latest.Remaining+0.01
	shift := cycle != nil && reset.Sub(cycle.Reset).Abs() >= resetTolerance
	if codex && cycle != nil && t.Before(cycle.Reset) && recovered && (point.Pending || shift) {
		// Record when recovery was observed, without inferring its exact time.
		h.EarlyResets = append(h.EarlyResets, t)
		h.Uncertain = true
		cycle.Uncertain = true
		cycle = nil
		shift = false
	}
	if point.Pending {
		return nil
	}
	if cycle == nil || shift {
		// A revised deadline before expiry is not proof of a reset.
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
		if newDay {
			cycle.Days++
		}
		if recovered {
			cycle.Uncertain = true
			h.Uncertain = true
		}
	}
	if window > 0 && reset.Sub(t) > window+resetTolerance {
		cycle.Uncertain = true
		h.Uncertain = true
	}
	cycle.Last = t
	cycle.Peak = math.Max(cycle.Peak, 100-point.Remaining)
	if point.Remaining == 0 && cycle.Empty == nil {
		cycle.Empty = &t
	}
	return cycle
}
