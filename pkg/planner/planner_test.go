package planner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/webitel/webitel-wfm/pkg/planner"
)

// TestExample is the day of the example in the specification: 16 agents of 8, 6 and 4 hours. The plan is the optimum,
// one hour short at 10:00 and no overstaffing, where filling the rates in turn leaves 4 hours short and 11 over.
func TestExample(t *testing.T) {
	p := load(t, "example-day")

	shifts, err := planner.Plan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	if errs := validate(p, shifts); errs != nil {
		t.Fatal(errs)
	}

	if c := cost(p, shifts); c != 12 {
		t.Errorf("cost %d, the optimum is 12", c)
	}
}

// TestMonth is a month of 200 agents with both rest rules: within 6% of the lower bound the ILP proved.
func TestMonth(t *testing.T) {
	p := load(t, "month-200")

	shifts, err := planner.Plan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	if errs := validate(p, shifts); errs != nil {
		t.Fatal(errs[:min(len(errs), 5)])
	}

	const bound = 11296
	if c := cost(p, shifts); c > bound*106/100 {
		t.Errorf("cost %d, more than 6%% above the bound %d", c, bound)
	}
}

// BenchmarkMonth is TestMonth's month, against the five minutes a planning job has.
func BenchmarkMonth(b *testing.B) {
	p := load(b, "month-200")

	for b.Loop() {
		if _, err := planner.Plan(b.Context(), p); err != nil {
			b.Fatal(err)
		}
	}
}

// TestRandom: on random teams the plan keeps every rule and is the same twice, from two goroutines at once; a done ctx
// fails it.
func TestRandom(t *testing.T) {
	n := uint64(40)
	if testing.Short() {
		n = 10
	}

	done, cancel := context.WithCancel(t.Context())
	cancel()

	for seed := range n {
		p := random(seed)

		var (
			b  []planner.Shift
			wg sync.WaitGroup
		)

		wg.Go(func() { b, _ = planner.Plan(t.Context(), p) })

		a, err := planner.Plan(t.Context(), p)

		wg.Wait()

		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}

		if errs := validate(p, a); errs != nil {
			t.Fatalf("seed %d: %v", seed, errs)
		}

		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: two runs differ", seed)
		}

		if _, err := planner.Plan(done, p); !errors.Is(err, context.Canceled) {
			t.Fatalf("seed %d: cut short: %v", seed, err)
		}
	}
}

// TestPauses: two agents on 08:00-17:00 take their hour off where one of them is spare, at 13:00 and at 15:00, not
// both at 13:00.
func TestPauses(t *testing.T) {
	p := &planner.Problem{
		Zone: time.UTC, First: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC), Days: 1, Demand: make([]int, 96),
		Windows: make([]planner.Window, 1), ShortWeight: 3,
	}
	for s := 32; s < 68; s++ {
		p.Demand[s] = 2
		if s/4 == 13 || s/4 == 15 {
			p.Demand[s] = 1
		}
	}

	for range 2 {
		p.Agents = append(p.Agents, planner.Agent{Quota: 1, Template: []planner.Interval{{Start: 480, End: 1020}}, Pauses: []int{60}})
	}

	shifts, err := planner.Plan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	var got []int
	for _, s := range shifts {
		got = append(got, s.Pauses...)
	}

	slices.Sort(got)

	if want := []int{13 * 4, 15 * 4}; len(shifts) != 2 || !slices.Equal(got, want) {
		t.Errorf("%d shifts, pauses at %v, want slots %v", len(shifts), got, want)
	}
}

// TestRules: a team of one keeps each rule between days and across midnight.
func TestRules(t *testing.T) {
	const night = 22 * 4 // 22:00

	for name, c := range map[string]struct {
		p    *planner.Problem
		want []planner.Span
	}{
		// 09:00-18:00 two days running: twelve hours of rest, not twice the shift.
		"rest": {team(2, planner.Window{Start: 540, End: 1080}, planner.Agent{Quota: 2, Template: []planner.Interval{{Start: 540, End: 1080}}},
			planner.Span{From: 36, To: 72}, planner.Span{From: 96 + 36, To: 96 + 72}), []planner.Span{{From: 36, To: 72}, {From: 96 + 36, To: 96 + 72}}},
		"the last night runs past the period": {team(1, planner.Window{}, planner.Agent{Quota: 1, Template: []planner.Interval{{Start: 1320, End: 360}}},
			planner.Span{From: night, To: 96}), []planner.Span{{From: night, To: 96 + 24}}},
		"nor into an absence after it": {team(1, planner.Window{}, planner.Agent{Quota: 1, Template: []planner.Interval{{Start: 1320, End: 360}}, Blocked: []bool{false, true}},
			planner.Span{From: night, To: 96}), nil},
		"nor into an absence inside it": {team(2, planner.Window{}, planner.Agent{Quota: 1, Template: []planner.Interval{{Start: 1320, End: 360}}, Blocked: []bool{false, true, false}},
			planner.Span{From: night, To: 96}), nil},
		"a flexible shift across midnight of a 24/7 calendar": {team(2, planner.Window{Start: 0, End: 1440}, planner.Agent{Quota: 1, Minutes: 480},
			planner.Span{From: 80, To: 112}), []planner.Span{{From: 80, To: 112}}},
		"not into a day that opens later": {team(2, planner.Window{Start: 480, End: 1440}, planner.Agent{Quota: 1, Minutes: 480},
			planner.Span{From: 80, To: 112}), []planner.Span{{From: 64, To: 96}}},
	} {
		t.Run(name, func(t *testing.T) {
			shifts, err := planner.Plan(t.Context(), c.p)
			if err != nil {
				t.Fatal(err)
			}

			if errs := validate(c.p, shifts); errs != nil {
				t.Fatal(errs)
			}

			got := make([]planner.Span, 0, len(shifts))
			for _, s := range shifts {
				got = append(got, s.Span)
			}

			if !slices.Equal(got, c.want) {
				t.Errorf("shifts %v, want %v", got, c.want)
			}
		})
	}
}

// TestEven: four agents share the eight shifts a surplus team needs, two each.
func TestEven(t *testing.T) {
	p := team(4, planner.Window{Start: 540, End: 1020}, planner.Agent{Quota: 4, Template: []planner.Interval{{Start: 540, End: 1020}}})
	p.Agents = append(p.Agents, p.Agents[0], p.Agents[0], p.Agents[0])

	for d := range 4 {
		for s := 96*d + 36; s < 96*d+68; s++ {
			p.Demand[s] = 2
		}
	}

	shifts, err := planner.Plan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	per := make([]int, len(p.Agents))
	for _, s := range shifts {
		per[s.Agent]++
	}

	if !slices.Equal(per, []int{2, 2, 2, 2}) {
		t.Errorf("shifts per agent %v, want two each", per)
	}
}

// TestPausesRaise: four agents cover the forecast of four, but their hour off leaves it short; the fifth covers it.
func TestPausesRaise(t *testing.T) {
	p := team(1, planner.Window{}, planner.Agent{Quota: 1, Template: []planner.Interval{{Start: 480, End: 1020}}, Pauses: []int{60}})
	for range 4 {
		p.Agents = append(p.Agents, p.Agents[0])
	}

	for s := 32; s < 68; s++ {
		p.Demand[s] = 4
	}

	shifts, err := planner.Plan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	if len(shifts) != 5 {
		t.Errorf("%d shifts, want 5", len(shifts))
	}
}

// team is one agent over days in UTC, every day with window w, 12 hours of rest and demand 1 in each of spans.
func team(days int, w planner.Window, ag planner.Agent, spans ...planner.Span) *planner.Problem {
	p := &planner.Problem{
		Zone: time.UTC, First: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC), Days: days, Demand: make([]int, 96*days),
		Windows: make([]planner.Window, days), Agents: []planner.Agent{ag}, ShortWeight: 3, DailyRest: 720,
	}
	for d := range p.Windows {
		p.Windows[d] = w
	}

	for _, s := range spans {
		for t := s.From; t < s.To; t++ {
			p.Demand[t] = 1
		}
	}

	return p
}

func TestEmptyForecast(t *testing.T) {
	p := load(t, "example-day")
	p.Demand = make([]int, len(p.Demand))

	if _, err := planner.Plan(t.Context(), p); !errors.Is(err, planner.ErrEmptyForecast) {
		t.Errorf("err %v", err)
	}
}

func load(tb testing.TB, name string) *planner.Problem {
	tb.Helper()

	b, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		tb.Fatal(err)
	}

	var in struct {
		planner.Problem

		Zone string `json:"zone"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		tb.Fatal(err)
	}

	if in.Problem.Zone, err = time.LoadLocation(in.Zone); err != nil {
		tb.Fatal(err)
	}

	return &in.Problem
}

// random is a team of up to eight agents over up to a month around a clock change or not, with templates up to a day
// long, flexible shifts, round-the-clock days, absences up to the day after, busy spans, pause templates and the
// rests on or off.
func random(seed uint64) *planner.Problem {
	rng := rand.New(rand.NewPCG(seed, 121))
	zone := []string{"Europe/Kyiv", "UTC", "America/New_York", "America/Santiago"}[rng.IntN(4)]
	loc, _ := time.LoadLocation(zone)
	first := time.Date(2027, time.Month(1+rng.IntN(12)), 1+rng.IntN(28), 0, 0, 0, 0, time.UTC)
	days := 1 + rng.IntN(31)
	slots := slotOf(loc, first, days, 0)

	p := &planner.Problem{
		Zone: loc, First: first, Days: days, Demand: make([]int, slots), Windows: make([]planner.Window, days),
		ShortWeight: 1 + rng.IntN(5), DailyRest: []int{0, 660, 720}[rng.IntN(3)], WeeklyRest: []int{0, 1440, 2520}[rng.IntN(3)],
	}
	for h := range (slots + 3) / 4 {
		v := rng.IntN(4)
		for s := 4 * h; s < min(4*h+4, slots); s++ {
			p.Demand[s] = v
		}
	}

	for d := range p.Windows {
		switch rng.IntN(4) {
		case 0:
		case 1:
			p.Windows[d] = planner.Window{Start: 0, End: 1440}
		default:
			start := 60 * rng.IntN(12)
			p.Windows[d] = planner.Window{Start: start, End: min(1440, start+60*(4+rng.IntN(12)))}
		}
	}

	for range 1 + rng.IntN(8) {
		ag := planner.Agent{
			Quota: rng.IntN(days + 2), Minutes: []int{0, 240, 360, 480, 720}[rng.IntN(5)],
			Pauses: [][]int{nil, {15}, {15, 60, 15}, {10, 30}}[rng.IntN(4)],
		}
		if rng.IntN(2) == 0 {
			for range 1 + rng.IntN(3) {
				start := 60 * rng.IntN(24)
				ag.Template = append(ag.Template, planner.Interval{Start: start, End: (start + []int{240, 480, 720, 1440}[rng.IntN(4)]) % 1440})
			}
		}

		if rng.IntN(3) == 0 {
			ag.Blocked = make([]bool, days+1)
			ag.Blocked[rng.IntN(days+1)] = true
		}

		if rng.IntN(3) == 0 {
			from := rng.IntN(max(slots-48, 1))
			ag.Busy = append(ag.Busy, planner.Span{From: from, To: min(slots, from+8+rng.IntN(40))})
		}

		p.Agents = append(p.Agents, ag)
	}

	return p
}

// slotOf is the slot of minute m of local day d from First, by its own time math rather than the planner's.
func slotOf(loc *time.Location, first time.Time, d, m int) int {
	y, mo, dd := first.Date()

	return int(time.Date(y, mo, dd+d, m/60, m%60, 0, 0, loc).Sub(time.Date(y, mo, dd, 0, 0, 0, 0, loc)) / (15 * time.Minute))
}

func cost(p *planner.Problem, shifts []planner.Shift) int {
	cover := make([]int, len(p.Demand))

	for _, s := range shifts {
		for t := s.From; t < min(s.To, len(cover)); t++ {
			cover[t]++
		}
	}

	c := 0
	for t, d := range p.Demand {
		c += p.ShortWeight*max(d-cover[t], 0) + max(cover[t]-d, 0)
	}

	return c
}

// validate lists every rule a plan breaks, from the problem's fields alone.
func validate(p *planner.Problem, shifts []planner.Shift) []error {
	slot := func(d, m int) int { return slotOf(p.Zone, p.First, d, m) }

	// allowed are the spans agent a may work starting on day d, before Blocked.
	allowed := func(a, d int) []planner.Span {
		ag := p.Agents[a]

		var out []planner.Span

		keep := func(from, to int) {
			if from < to {
				out = append(out, planner.Span{From: from, To: to})
			}
		}

		if ag.Template != nil {
			for _, t := range ag.Template {
				to := slot(d, t.End)
				if t.End <= t.Start {
					to = slot(d+1, t.End)
				}

				keep(slot(d, t.Start), to)
			}

			return out
		}

		n := ag.Minutes / 15
		if n == 0 {
			return nil
		}

		if w := p.Windows[d]; w != (planner.Window{}) {
			end := w.End // a day open till midnight goes on into the next if that opens at midnight, or past the period

			switch {
			case w.End < 1440:
			case d+1 == p.Days:
				end = 2880
			case p.Windows[d+1].Start == 0:
				end = 1440 + p.Windows[d+1].End
			}

			for m := w.Start; m < w.End && m+ag.Minutes <= end; m += 60 {
				keep(slot(d, m), slot(d, m)+n)
			}

			return out
		}

		first, last := -1, -1

		for s := slot(d, 0); s < slot(d+1, 0); s++ {
			if p.Demand[s] > 0 {
				if first < 0 {
					first = s
				}

				last = s + 1
			}
		}

		for s := first; first >= 0 && s+n <= last; s += 4 {
			keep(s, s+n)
		}

		return out
	}

	near := func(x, y planner.Span) bool {
		if y.From < x.From {
			x, y = y, x
		}

		return y.From < x.To+p.DailyRest/15
	}

	r := p.WeeklyRest / 15
	// rested: r free slots start in week w; trying w.From and span ends is enough, as every free run starts at one.
	rested := func(w planner.Span, spans []planner.Span) bool {
		starts := make([]int, 0, 1+len(spans))

		starts = append(starts, w.From)
		for _, s := range spans {
			starts = append(starts, s.To)
		}

		return slices.ContainsFunc(starts, func(t int) bool {
			return w.From <= t && t < w.To && !slices.ContainsFunc(spans, func(s planner.Span) bool { return s.From < t+r && t < s.To })
		})
	}

	var weeks []planner.Span // calendar weeks inside the period

	for d := (8 - int(p.First.Weekday())) % 7; r > 0 && d+7 <= p.Days; d += 7 {
		weeks = append(weeks, planner.Span{From: slot(d, 0), To: slot(d+7, 0)})
	}

	var errs []error

	mine := make([][]planner.Shift, len(p.Agents))
	for _, s := range shifts {
		if s.Agent < 0 || s.Agent >= len(p.Agents) || s.Day < 0 || s.Day >= p.Days {
			errs = append(errs, fmt.Errorf("out of range: %+v", s))

			continue
		}

		if !slices.Contains(allowed(s.Agent, s.Day), s.Span) {
			errs = append(errs, fmt.Errorf("not a candidate: %+v", s))
		}

		for d, b := s.Day, p.Agents[s.Agent].Blocked; d < len(b) && slot(d, 0) < s.To; d++ {
			if b[d] {
				errs = append(errs, fmt.Errorf("on or into blocked day %d: %+v", d, s))
			}
		}

		errs = append(errs, pauseErrs(p.Agents[s.Agent].Pauses, s)...)

		mine[s.Agent] = append(mine[s.Agent], s)
	}

	for a, ss := range mine {
		ag := p.Agents[a]
		if len(ss) > ag.Quota {
			errs = append(errs, fmt.Errorf("agent %d: %d shifts, quota %d", a, len(ss), ag.Quota))
		}

		all := slices.Clone(ag.Busy)

		for k, s := range ss {
			for _, o := range ss[:k] {
				if o.Day == s.Day || near(o.Span, s.Span) {
					errs = append(errs, fmt.Errorf("agent %d: %+v and %+v share a day or a rest", a, o, s))
				}
			}

			for _, b := range ag.Busy {
				if near(b, s.Span) {
					errs = append(errs, fmt.Errorf("agent %d: %+v within the rest of busy %+v", a, s, b))
				}
			}

			all = append(all, s.Span)
		}

		for _, w := range weeks {
			if rested(w, ag.Busy) && !rested(w, all) {
				errs = append(errs, fmt.Errorf("agent %d: no weekly rest in %+v", a, w))
			}
		}
	}

	return errs
}

// pauseErrs lists the pause rules shift s breaks, in minutes from slot 0: each pause starts on a slot, inside the
// shift less an hour at each end, two hours after the one before; a pause of the template is left out only if it
// does not fit after the ones before, each placed as early as it may.
func pauseErrs(minutes []int, s planner.Shift) []error {
	if len(s.Pauses) > len(minutes) {
		return []error{fmt.Errorf("more pauses than the template %v: %+v", minutes, s)}
	}

	var errs []error

	from, to := (s.From+4)*15, (s.To-4)*15

	end := from - 120
	for i, at := range s.Pauses {
		if at*15 < end+120 || at*15+minutes[i] > to {
			errs = append(errs, fmt.Errorf("pause %d of %v breaks the rules: %+v", i, minutes, s))
		}

		end = at*15 + minutes[i]
	}

	at := from
	for _, m := range minutes[:min(len(s.Pauses)+1, len(minutes))] {
		at = (at + 14) / 15 * 15
		at += m + 120
	}

	if len(s.Pauses) < len(minutes) && at-120 <= to {
		errs = append(errs, fmt.Errorf("a pause of %v left out that fits: %+v", minutes, s))
	}

	return errs
}
