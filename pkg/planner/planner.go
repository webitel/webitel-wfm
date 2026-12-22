package planner

import (
	"context"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
)

var ErrEmptyForecast = errors.New("the forecast is empty for the whole period")

// Plan places shifts so that ShortWeight × shortage + overstaffing, in agent-slots, is as low as it can find, keeping
// every rule: one shift a day, at most Quota, none on a Blocked day, apart from Busy and from each other by a rest of
// twice the shift, and WeeklyRest in every calendar week inside the period.
//
// It is simulated annealing from no shifts: random moves, each kept if it does not raise the cost, and a worse one
// with a chance that falls as the walk cools. The budget is moves, not time, and the seed is fixed, so a problem
// always gets the same plan. A done ctx stops it with ctx.Err(). It only reads p, so goroutines may plan one Problem
// at once. The pauses come last, over the shifts it placed.
func Plan(ctx context.Context, p *Problem) ([]Shift, error) {
	g, err := newGrid(p)
	if err != nil {
		return nil, err
	}

	if !slices.ContainsFunc(p.Demand, func(v int) bool { return v > 0 }) {
		return nil, ErrEmptyForecast
	}

	n := len(p.Agents)
	if n == 0 {
		return nil, nil
	}

	def := slices.Clone(p.Demand) // demand minus cover per slot
	plan := make([][]Span, n)     // agent → day → shift; zero = none
	used := make([]int, n)

	for a := range plan {
		plan[a] = make([]Span, p.Days)
	}

	cost := func(x int) int { return p.ShortWeight*max(x, 0) + max(-x, 0) }

	type change struct {
		a, d int
		c    Span
	}

	var undo []change

	// set puts c on agent a's day d and returns how the cost changes.
	set := func(a, d int, c Span) int {
		o, delta := plan[a][d], 0
		undo = append(undo, change{a, d, o})

		for t := o.From; t < o.To; t++ {
			delta += cost(def[t]+1) - cost(def[t])
			def[t]++
		}

		for t := c.From; t < c.To; t++ {
			delta += cost(def[t]-1) - cost(def[t])
			def[t]--
		}

		used[a] += count(c) - count(o)
		plan[a][d] = c

		return delta
	}

	rng := rand.New(rand.NewPCG(1, 2)) // #nosec G404 -- a fixed seed keeps the plan repeatable; nothing secret depends on it

	// pick is a candidate of agent a on day d other than not that keeps every rule: a random one, or every other time
	// the one that adds the least cost; zero if none.
	pick := func(a, d int, not Span) Span {
		cs := g.cands[a][d]
		if len(cs) == 0 || p.Agents[a].Blocked != nil && p.Agents[a].Blocked[d] {
			return Span{}
		}

		if rng.IntN(2) == 0 {
			if c := cs[rng.IntN(len(cs))]; c != not && g.fits(a, plan[a], d, c) {
				return c
			}

			return Span{}
		}

		var best Span

		least := math.MaxInt

		for _, c := range cs {
			gain := 0
			for t := c.From; t < c.To; t++ {
				gain += cost(def[t]-1) - cost(def[t])
			}

			if gain < least && c != not && g.fits(a, plan[a], d, c) {
				least, best = gain, c
			}
		}

		return best
	}

	hot, cold := 7*float64(p.ShortWeight), 0.05 // in cost units; cold ends the walk as a plain descent
	moves := min(1<<24, max(1<<20, 10000*n*p.Days))

	for m := range moves {
		if m&1023 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		undo = undo[:0]
		a, d := rng.IntN(n), rng.IntN(p.Days)
		o := plan[a][d]
		delta, ok := 0, true
		give := func(b, e int) {
			if c := pick(b, e, o); ok && c.To != 0 {
				delta += set(b, e, c)
			} else {
				ok = false
			}
		}

		switch r := rng.IntN(5); {
		case o.To == 0: // add
			if ok = used[a] < p.Agents[a].Quota; ok {
				give(a, d)
			}
		case r == 0: // drop
			delta += set(a, d, Span{})
		case r == 1: // another time
			delta += set(a, d, Span{})
			give(a, d)
		case r == 2: // another day
			e := rng.IntN(p.Days)
			if ok = plan[a][e].To == 0; ok {
				delta += set(a, d, Span{})
				give(a, e)
			}
		default: // another agent; one with no quota left gives a shift of another day back
			b, e := rng.IntN(n), rng.IntN(p.Days)
			swap := used[b] >= p.Agents[b].Quota

			if ok = b != a && plan[b][d].To == 0 && (!swap || plan[b][e].To != 0 && plan[a][e].To == 0); !ok {
				break
			}

			delta += set(a, d, Span{})
			if swap {
				delta += set(b, e, Span{})
			}

			give(b, d)

			if swap {
				give(a, e)
			}
		}

		temp := hot * math.Pow(cold/hot, float64(m)/float64(moves))
		if ok && (delta <= 0 || rng.Float64() < math.Exp(-float64(delta)/temp)) {
			continue
		}

		for k := len(undo) - 1; k >= 0; k-- {
			set(undo[k].a, undo[k].d, undo[k].c)
		}
	}

	var out []Shift

	for a, days := range plan {
		for d, c := range days {
			if c.To != 0 {
				out = append(out, Shift{Agent: a, Day: d, Span: c})
			}
		}
	}

	g.pause(out, def)

	return out, nil
}

// pause places the template pauses of every shift in order, each starting on a slot: an hour or more after the shift
// starts, two hours or more after the pause before, ending an hour or more before the shift ends. Of those slots it
// takes the one where taking the agent off costs least, so pauses go first where the plan overstaffs, then where the
// forecast is lowest. Only a pause covering a whole slot takes the agent off it. A shift too short for the whole
// template gets the first pauses that fit. def is demand minus cover per slot.
func (g *grid) pause(shifts []Shift, def []int) {
	const hour = 60 / slotMinutes

	touched := func(m int) int { return (m + slotMinutes - 1) / slotMinutes } // slots m minutes from a slot start touch

	for k, s := range shifts {
		minutes := g.Agents[s.Agent].Pauses

		// last[i] is the latest start of pause i that leaves room for the rest of the first n.
		n, last := len(minutes), make([]int, len(minutes))
		for ; n > 0; n-- {
			last[n-1] = s.To - hour - touched(minutes[n-1])
			for i := n - 2; i >= 0; i-- {
				last[i] = last[i+1] - touched(minutes[i]+2*60)
			}

			if last[0] >= s.From+hour {
				break
			}
		}

		for i, at := 0, s.From+hour; i < n; i++ {
			whole := minutes[i] / slotMinutes
			best, least, low := at, math.MaxInt, math.MaxInt

			for t := at; t <= last[i]; t++ {
				cost, load := 0, 0

				for u := t; u < t+whole; u++ {
					if def[u] >= 0 {
						cost += g.ShortWeight
					} else {
						cost--
					}
				}

				for u := t; u < t+touched(minutes[i]); u++ {
					load += g.Demand[u]
				}

				if cost < least || cost == least && load < low {
					best, least, low = t, cost, load
				}
			}

			for u := best; u < best+whole; u++ {
				def[u]++
			}

			shifts[k].Pauses = append(shifts[k].Pauses, best)
			at = best + touched(minutes[i]+2*60)
		}
	}
}

// fits reports whether agent a may add c on day d to their shifts in plan: rest from Busy and from every shift, and
// the weekly rest of every week c touches.
func (g *grid) fits(a int, plan []Span, d int, c Span) bool {
	for _, b := range g.Agents[a].Busy {
		if !g.apart(c, b) {
			return false
		}
	}

	for e, o := range plan {
		if e != d && o.To != 0 && !g.apart(c, o) {
			return false
		}
	}

	shift := func(e int) Span {
		if e == d {
			return c
		}

		return plan[e]
	}

	lo, hi := g.weeksAround(c)
	for w := lo; w <= hi; w++ {
		if g.need[a][w] && !g.rested(a, w, shift) {
			return false
		}
	}

	return true
}

func count(c Span) int {
	if c.To == 0 {
		return 0
	}

	return 1
}
