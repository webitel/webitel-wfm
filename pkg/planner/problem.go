// Package planner places the shifts of a working schedule's team so that they cover the forecast.
//
// Time is a grid of 15-minute slots counted from local midnight of the first day in the calendar's zone. A day of a
// clock change has 92 or 100 slots, so every local time goes through at, never through day*96.
package planner

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

const slotMinutes = 15

// Problem is one working schedule: a team over a period.
type Problem struct {
	Zone  *time.Location `json:"-"`
	First time.Time      `json:"first"` // the first day; only its date counts
	Days  int            `json:"days"`

	// Demand is the forecast: agents needed per slot. The forecast is hourly, so four equal slots.
	Demand []int `json:"demand"`
	// Windows are the calendar's working hours per day, len = Days; a zero Window means none.
	Windows []Window `json:"windows"`
	Agents  []Agent  `json:"agents"`

	// ShortWeight is how many slots of overstaffing one slot of shortage is worth, >= 1.
	ShortWeight int `json:"short_weight"`
	// DailyRest is the least minutes between the end of an agent's shift and the start of their next.
	DailyRest int `json:"daily_rest"`
	// WeeklyRest is the least minutes of rest without a break that every calendar week gives an agent; 0 = none.
	WeeklyRest int `json:"weekly_rest"`
}

// grid is a Problem on the slot grid, with what every move looks up worked out once; the Problem itself is only read.
type grid struct {
	*Problem

	from  time.Time
	slots int
	cands [][][]Span // agent → day → allowed spans
	dayOf []int      // slot → day
	weeks []Span     // calendar weeks, Monday to Monday, that touch the period; the first may start before 0
	need  [][]bool   // agent → week → the weekly rest applies: a week inside the period that Busy alone leaves rested
}

// Window is a day's working hours in minutes from local midnight, Start < End.
type Window struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Interval is a shift template interval in minutes from local midnight; End <= Start crosses midnight.
type Interval struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// Agent is an agent of the team with their working conditions.
type Agent struct {
	Minutes  int        `json:"minutes"`  // workday duration; 0 = not set
	Quota    int        `json:"quota"`    // most days with a shift in the period
	Template []Interval `json:"template"` // nil: a shift Minutes long, starting every hour inside the day's hours
	Blocked  []bool     `json:"blocked"`  // per day and the day after: an absence or another active schedule's shift; nil = none
	Busy     []Span     `json:"busy"`     // spans already taken, e.g. another schedule's night shift from the eve
	Pauses   []int      `json:"pauses"`   // the pause template: minutes of each pause, in order
}

// Span is a half-open range of slots.
type Span struct {
	From int `json:"from"`
	To   int `json:"to"`
}

func (s Span) Len() int { return s.To - s.From }

// Shift is a planned shift: an index into Problem.Agents, the day it starts on and its slots.
type Shift struct {
	Span

	Agent int
	Day   int
	// Pauses are the slots the agent's first template pauses start at; a shift too short for all gets fewer.
	Pauses []int
}

// newGrid validates the problem and builds the candidate table.
func newGrid(p *Problem) (*grid, error) {
	if p.Zone == nil {
		return nil, errors.New("no zone")
	}

	y, m, d := p.First.Date()
	g := &grid{Problem: p, from: time.Date(y, m, d, 0, 0, 0, 0, p.Zone)}
	g.slots = g.at(p.Days, 0)

	switch {
	case p.Days < 1:
		return nil, fmt.Errorf("days %d", p.Days)
	case len(p.Demand) != g.slots:
		return nil, fmt.Errorf("demand has %d slots, the period %d", len(p.Demand), g.slots)
	case len(p.Windows) != p.Days:
		return nil, fmt.Errorf("windows for %d days, the period has %d", len(p.Windows), p.Days)
	case p.ShortWeight < 1:
		return nil, fmt.Errorf("short weight %d", p.ShortWeight)
	case p.DailyRest < 0 || p.DailyRest%slotMinutes != 0 || p.DailyRest > 1440:
		return nil, fmt.Errorf("daily rest %d", p.DailyRest)
	case p.WeeklyRest < 0 || p.WeeklyRest%slotMinutes != 0 || p.WeeklyRest > 6*1440:
		return nil, fmt.Errorf("weekly rest %d", p.WeeklyRest)
	}

	for d, w := range p.Windows {
		if w != (Window{}) && (w.Start < 0 || w.End > 1440 || w.Start >= w.End || w.Start%slotMinutes != 0 || w.End%slotMinutes != 0) {
			return nil, fmt.Errorf("day %d: window %v", d, w)
		}
	}

	for i, a := range p.Agents {
		if a.Minutes < 0 || a.Minutes%slotMinutes != 0 || a.Minutes > 1440 || a.Quota < 0 || (a.Blocked != nil && len(a.Blocked) != p.Days+1) {
			return nil, fmt.Errorf("agent %d: %+v", i, a)
		}

		for _, m := range a.Pauses {
			if m <= 0 || m > 1440 {
				return nil, fmt.Errorf("agent %d: pause %d", i, m)
			}
		}

		for _, t := range a.Template {
			if t.Start < 0 || t.Start >= 1440 || t.End < 0 || t.End >= 1440 || t.Start%slotMinutes != 0 || t.End%slotMinutes != 0 {
				return nil, fmt.Errorf("agent %d: template %v", i, t)
			}
		}
	}

	g.cands = make([][][]Span, len(p.Agents))
	for a := range p.Agents {
		g.cands[a] = make([][]Span, p.Days)
		for d := range p.Days {
			g.cands[a][d] = g.candidates(a, d)
		}
	}

	g.dayOf = make([]int, g.slots)
	for d := range p.Days {
		for t, end := g.at(d, 0), g.at(d+1, 0); t < end; t++ {
			g.dayOf[t] = d
		}
	}

	for d := -((int(p.First.Weekday()) + 6) % 7); d < p.Days; d += 7 { // from the Monday on or before First
		g.weeks = append(g.weeks, Span{g.at(d, 0), g.at(d+7, 0)})
	}

	g.need = make([][]bool, len(p.Agents))
	for a := range p.Agents {
		g.need[a] = make([]bool, len(g.weeks))
		for w, wk := range g.weeks {
			g.need[a][w] = p.WeeklyRest > 0 && wk.From >= 0 && wk.To <= g.slots && g.rested(a, w, func(int) Span { return Span{} })
		}
	}

	return g, nil
}

// apart reports whether one agent may work both x and y: the earlier one, by start, ends DailyRest before the other
// starts.
func (p *Problem) apart(x, y Span) bool {
	if y.From < x.From {
		x, y = y, x
	}

	return x.To+p.DailyRest/slotMinutes <= y.From
}

// weekOf is the index of the week holding slot t, t clamped into the period.
func (g *grid) weekOf(t int) int {
	t = min(max(t, 0), g.slots-1)
	w, _ := slices.BinarySearchFunc(g.weeks, t, func(wk Span, t int) int {
		switch {
		case wk.To <= t:
			return -1
		case wk.From > t:
			return 1
		}

		return 0
	})

	return w
}

// weeksAround are the weeks a new shift s can take the weekly rest from: the rest it splits began at most WeeklyRest
// before s, and the rest after s rests every later week the old one did.
func (g *grid) weeksAround(s Span) (lo, hi int) {
	return g.weekOf(s.From - g.WeeklyRest/slotMinutes), g.weekOf(s.To)
}

// rested reports whether agent a rests WeeklyRest without a break starting in week w: shift(d) is their shift on day d
// (zero Span = none), Busy spans count as work, and time outside the period is rest. A rest may run into the next week;
// it counts for the week it starts in.
func (g *grid) rested(a, w int, shift func(d int) Span) bool {
	r, wk := g.WeeklyRest/slotMinutes, g.weeks[w]

	var buf [32]Span

	busy := buf[:0]

	if wk.From < g.slots && wk.To+r > 0 {
		lo, hi := g.dayOf[max(wk.From, 0)], g.dayOf[min(wk.To+r, g.slots)-1]
		for d := max(lo-2, 0); d <= hi; d++ { // a shift of an earlier day may run into the week
			if s := shift(d); s.To > s.From {
				busy = append(busy, s)
			}
		}
	}

	busy = append(busy, g.Agents[a].Busy...)
	slices.SortFunc(busy, func(x, y Span) int { return x.From - y.From })

	t := wk.From // the rest so far starts at t
	for _, b := range busy {
		if b.To <= t {
			continue
		}

		if t >= wk.To {
			return false
		}

		if b.From-t >= r {
			return true
		}

		t = max(t, b.To)
	}

	return t < wk.To
}

// at is the slot of a local time: day d, minute m from its midnight; m >= 1440 runs into the next days. A time inside
// a clock change gap moves forward, as time.Date does.
func (g *grid) at(d, m int) int {
	y, mo, dd := g.First.Date()
	t := time.Date(y, mo, dd+d+m/1440, 0, m%1440, 0, 0, g.Zone)

	return int(t.Sub(g.from) / (slotMinutes * time.Minute))
}

// candidates are the spans agent a may work when starting on day d, before the rules between shifts:
//   - with a template, each interval as is; End <= Start ends on the next day;
//   - without one, Minutes long, starting at the day's window start and every hour after, ending inside the window; a
//     window open till midnight runs on into the next day's if that opens at midnight, and past the period;
//     a day without a window uses the hours its forecast is above zero;
//   - neither a template nor Minutes: nothing.
//
// A span may end after the period. One that starts on or runs into a Blocked day, or is empty in a clock change gap,
// is dropped.
func (g *grid) candidates(a, d int) []Span {
	ag := g.Agents[a]
	if ag.Blocked != nil && ag.Blocked[d] {
		return nil
	}

	var out []Span

	add := func(s Span) {
		if s.From >= s.To {
			return
		}

		for e := d + 1; e < len(ag.Blocked) && g.at(e, 0) < s.To; e++ {
			if ag.Blocked[e] {
				return
			}
		}

		out = append(out, s)
	}

	if ag.Template != nil {
		for _, t := range ag.Template {
			end := t.End
			if end <= t.Start {
				end += 1440
			}

			add(Span{g.at(d, t.Start), g.at(d, end)})
		}

		return out
	}

	if ag.Minutes == 0 {
		return nil
	}

	w := g.Windows[d]
	if w == (Window{}) {
		first, last := -1, -1

		for s, end := g.at(d, 0), g.at(d+1, 0); s < end; s++ {
			if g.Demand[s] > 0 {
				if first < 0 {
					first = s
				}

				last = s + 1
			}
		}

		for s := first; first >= 0 && s+ag.Minutes/slotMinutes <= last; s += 60 / slotMinutes {
			add(Span{s, s + ag.Minutes/slotMinutes})
		}

		return out
	}

	end := w.End
	if w.End == 1440 {
		switch {
		case d+1 == g.Days:
			end += 1440
		case g.Windows[d+1].Start == 0:
			end += g.Windows[d+1].End
		}
	}

	for m := w.Start; m < w.End && m+ag.Minutes <= end; m += 60 {
		s := g.at(d, m)
		add(Span{s, s + ag.Minutes/slotMinutes})
	}

	return out
}
