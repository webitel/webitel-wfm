package service

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/pkg/planner"
)

// Friday the 13th to Monday the 16th, a holiday: only Friday has hours, from the first range's start to the last's end.
// Agent 10 is absent on the 14th and on the day after the period, which blocks a last night; the 18th is beyond it.
func TestPlanningProblem(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}

	date := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	local := func(d, h int) time.Time { return time.Date(2026, 11, d, h, 0, 0, 0, kyiv) }

	in := &model.PlanningInput{
		Start: date(13), End: date(16),
		Calendar: &model.ScheduleCalendar{TimeZone: "Europe/Kyiv"},
		Holidays: []time.Time{date(16)},
		Agents: []*model.PlanningAgent{
			{
				ID: 10, WorkdayHours: new(8.0), WorkdaysPerMonth: new(int32(22)), Absences: []time.Time{date(14), date(17), date(18)},
				Pauses: []model.PauseTemplateCause{{Duration: 15}, {Duration: 60}},
			},
			{
				ID: 20, Template: []model.ShiftTemplateTime{{Start: 960, End: 1440}},
				Busy: []model.BusyShift{
					{Date: pgtype.Date{Time: date(12), Valid: true}, Start: local(12, 22), End: local(13, 6)},
					{Date: pgtype.Date{Time: date(15), Valid: true}, Start: local(15, 9), End: local(15, 17).Add(-10 * time.Minute)},
				},
			},
		},
	}
	for _, d := range []time.Weekday{time.Friday, time.Monday} {
		in.Calendar.Week[d].Ranges = []model.CalendarRange{{Start: 545, End: 780}, {Start: 840, End: 1080}}
	}

	agents := int32(5)

	p, err := planningProblem(in, []*model.ForecastCalculationResult{{Timestamp: pgtype.Timestamptz{Time: local(13, 10), Valid: true}, Agents: &agents}}, kyiv, 12*time.Hour, 42*time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if p.Days != 4 || len(p.Demand) != 4*96 || p.DailyRest != 720 || p.WeeklyRest != 2520 || p.ShortWeight != 3 {
		t.Errorf("problem: %d days, %d slots, daily rest %d, weekly rest %d, weight %d", p.Days, len(p.Demand), p.DailyRest, p.WeeklyRest, p.ShortWeight)
	}

	var demand []int

	for s, v := range p.Demand {
		if v != 0 {
			demand = append(demand, s, v)
		}
	}

	if want := []int{40, 5, 41, 5, 42, 5, 43, 5}; !slices.Equal(demand, want) {
		t.Errorf("demand at %v, want %v", demand, want)
	}

	if want := []planner.Window{{Start: 555, End: 1080}, {}, {}, {}}; !slices.Equal(p.Windows, want) {
		t.Errorf("windows %v, want %v", p.Windows, want)
	}

	a, b := p.Agents[0], p.Agents[1]
	if a.Minutes != 480 || a.Quota != 3 || a.Template != nil || !slices.Equal(a.Blocked, []bool{false, true, false, false, true}) || a.Busy != nil ||
		!slices.Equal(a.Pauses, []int{15, 60}) {
		t.Errorf("agent 10: %+v, want 480 minutes, 22 of 30 days for 4 days, absent on the 14th and 17th, pauses of 15 and 60", a)
	}

	if b.Minutes != 0 || b.Quota != 1 || !slices.Equal(b.Template, []planner.Interval{{Start: 960, End: 0}}) ||
		!slices.Equal(b.Blocked, []bool{false, false, true, false, false}) || !slices.Equal(b.Busy, []planner.Span{{From: -8, To: 24}, {From: 228, To: 260}}) {
		t.Errorf("agent 20: %+v, want the working Friday, a template to midnight and the 15th taken", b)
	}

	in.Agents[0].WorkdayHours = new(7.33)
	if _, err := planningProblem(in, nil, kyiv, 0, 0); !errors.Is(err, ErrPlanningConditions) {
		t.Errorf("a workday off the steps: %v, want %v", err, ErrPlanningConditions)
	}
}
