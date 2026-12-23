package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	enginepb "buf.build/gen/go/webitel/engine/protocolbuffers/go"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/webitel/engine"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/storage"
)

// versionedStore holds one schedule at version 2 and records every write.
type versionedStore struct {
	storage.WorkingScheduleManager

	state  model.WorkingScheduleState
	writes []string
}

func (s *versionedStore) ReadWorkingSchedule(_ context.Context, read *options.Read) (*model.WorkingSchedule, error) {
	return &model.WorkingSchedule{
		DomainRecord: model.DomainRecord{ID: read.ID()},
		State:        s.state,
		Team:         model.LookupItem{ID: 5},
		Calendar:     model.LookupItem{ID: 6},
		Ver:          2,
	}, nil
}

func (s *versionedStore) UpdateWorkingSchedule(_ context.Context, _ *model.SignedInUser, in *model.WorkingSchedule) (*model.WorkingSchedule, error) {
	s.writes = append(s.writes, "update")

	return in, nil
}

// A save made against an older version is refused before anything else looks at
// the row: before engine is asked for a new team's agents, and before the state
// check, so the client rereads first and then sees the true state.
func TestUpdateWorkingScheduleRefusesAStaleVersion(t *testing.T) {
	for name, state := range map[string]model.WorkingScheduleState{
		"draft with a changed team": model.WorkingScheduleStateDraft,
		"no longer a draft":         model.WorkingScheduleStateActive,
	} {
		t.Run(name, func(t *testing.T) {
			ctx, user := signedIn()
			store := &versionedStore{state: state}

			in := &model.WorkingSchedule{
				DomainRecord: model.DomainRecord{ID: 7},
				Name:         "schedule",
				Team:         model.LookupItem{ID: 9},
				Calendar:     model.LookupItem{ID: 6},
				StartDateAt:  model.DateFromMillis(1),
				EndDateAt:    model.DateFromMillis(1),
				Ver:          1,
			}

			_, err := NewWorkingSchedule(store, nil, nil, nil).UpdateWorkingSchedule(ctx, user, in)
			if !errors.Is(err, storage.ErrWorkingScheduleVersionConflict) {
				t.Errorf("err = %v, want %v", err, storage.ErrWorkingScheduleVersionConflict)
			}

			if len(store.writes) > 0 {
				t.Errorf("a stale save wrote: %v", store.writes)
			}
		})
	}
}

// forecastStore returns the rows a forecast procedure produced.
type forecastStore struct {
	storage.ForecastCalculationManager

	rows   []*model.ForecastCalculationResult
	period *model.FilterBetween
	item   *model.ForecastCalculation
}

func (f forecastStore) ExecuteForecastCalculation(_ context.Context, _ *model.SignedInUser, item *model.ForecastCalculation, _ int64, period *model.FilterBetween, _ *time.Location) ([]*model.ForecastCalculationResult, error) {
	if f.period != nil {
		*f.period = *period
	}

	if f.item != nil {
		*f.item = *item
	}

	return f.rows, nil
}

func forecastRow(agents *int32) *model.ForecastCalculationResult {
	return &model.ForecastCalculationResult{Timestamp: pgtype.Timestamptz{Time: periodStart, Valid: true}, Agents: agents}
}

func readWorkingScheduleForecast(t *testing.T, rows ...*model.ForecastCalculationResult) ([]*model.ForecastCalculationResult, error) {
	t.Helper()

	ctx, _ := signedIn()

	read, err := options.NewRead(ctx, options.WithID(7))
	if err != nil {
		t.Fatal(err)
	}

	eng := newEngine(t, &fakeEngine{team: &enginepb.AgentTeam{Id: 5, Name: "team", ForecastCalculation: &enginepb.Lookup{Id: 3}}})
	svc := NewWorkingSchedule(scheduleStore{}, eng, NewForecastCalculation(forecastStore{rows: rows}, nil), nil)

	return svc.ReadWorkingScheduleForecast(ctx, read, &model.FilterBetween{})
}

// The schedule forecast runs the team's forecast procedure, which needs the
// forecast service wired into the schedule service.
func (s *versionedStore) DeactivatedAgents(context.Context, int64, []int64) ([]int64, error) {
	return []int64{7}, nil
}

// A header without a team, a calendar or dates is refused before engine or the storage is asked.
func TestWorkingScheduleHeaderIsValidatedFirst(t *testing.T) {
	ctx, user := signedIn()
	svc := NewWorkingSchedule(&versionedStore{state: model.WorkingScheduleStateDraft}, nil, nil, nil)
	in := &model.WorkingSchedule{DomainRecord: model.DomainRecord{ID: 7}, Calendar: model.LookupItem{ID: 6}, Ver: 2}

	if _, err := svc.CreateWorkingSchedule(ctx, user, in); !errors.Is(err, model.ErrWorkingScheduleHeader) {
		t.Errorf("create: %v, want %v", err, model.ErrWorkingScheduleHeader)
	}

	if _, err := svc.UpdateWorkingSchedule(ctx, user, in); !errors.Is(err, model.ErrWorkingScheduleHeader) {
		t.Errorf("update: %v, want %v", err, model.ErrWorkingScheduleHeader)
	}
}

// Only a new team asks engine for agents; the storage takes them in place of the old ones.
func TestUpdateWorkingScheduleTakesTheNewTeamsAgents(t *testing.T) {
	ctx, user := signedIn()
	day := model.DateFromMillis(86400000)

	for name, c := range map[string]struct {
		team   int64
		engine *fakeEngine
		want   []int64
	}{
		"same team, engine is not asked":      {team: 5, want: []int64{1}},
		"new team, without deactivated users": {team: 9, engine: &fakeEngine{agents: []int64{3, 7}}, want: []int64{3}},
	} {
		t.Run(name, func(t *testing.T) {
			var eng *engine.Client
			if c.engine != nil {
				eng = newEngine(t, c.engine)
			}

			in := &model.WorkingSchedule{
				DomainRecord: model.DomainRecord{ID: 7},
				Name:         "schedule",
				Team:         model.LookupItem{ID: c.team},
				Calendar:     model.LookupItem{ID: 6},
				StartDateAt:  day,
				EndDateAt:    day,
				Agents:       []*model.LookupItem{{ID: 1}},
				Ver:          2,
			}

			out, err := NewWorkingSchedule(&versionedStore{state: model.WorkingScheduleStateDraft}, eng, nil, nil).UpdateWorkingSchedule(ctx, user, in)
			if err != nil {
				t.Fatal(err)
			}

			got := make([]int64, 0, len(out.Agents))
			for _, a := range out.Agents {
				got = append(got, a.ID)
			}

			if !slices.Equal(got, c.want) {
				t.Errorf("agents %v, want %v", got, c.want)
			}
		})
	}
}

// The first hour of the schedule is still September in UTC; its day is the calendar's.
func TestReadWorkingScheduleForecast(t *testing.T) {
	agents := int32(4)
	first := &model.ForecastCalculationResult{Timestamp: pgtype.Timestamptz{Time: time.Date(2026, 9, 30, 21, 0, 0, 0, time.UTC), Valid: true}, Agents: &agents}

	out, err := readWorkingScheduleForecast(t, first)
	if err != nil {
		t.Fatal(err)
	}

	if len(out) != 1 || *out[0].Agents != agents || model.DateMillis(pgtype.Date{Time: out[0].Timestamp.Time, Valid: true}) != periodStart.UnixMilli() {
		t.Errorf("forecast = %v, want one hour of October 1 with %d agents", out, agents)
	}
}

// A team without a forecast calculation gets no hours and no error: the schedule page shows 0.
func TestReadWorkingScheduleForecastWithoutCalculation(t *testing.T) {
	ctx, _ := signedIn()

	read, err := options.NewRead(ctx, options.WithID(7))
	if err != nil {
		t.Fatal(err)
	}

	agents := int32(4)
	eng := newEngine(t, &fakeEngine{team: &enginepb.AgentTeam{Id: 5, Name: "team"}})
	svc := NewWorkingSchedule(scheduleStore{}, eng, NewForecastCalculation(forecastStore{rows: []*model.ForecastCalculationResult{forecastRow(&agents)}}, nil), nil)

	if out, err := svc.ReadWorkingScheduleForecast(ctx, read, &model.FilterBetween{}); err != nil || len(out) > 0 {
		t.Errorf("forecast = %v, %v; want no hours", out, err)
	}
}

// Plan refuses a team without a forecast calculation by the team's name, before the storage locks the schedule.
func TestPlanWorkingScheduleWithoutCalculation(t *testing.T) {
	ctx, _ := signedIn()

	read, err := options.NewRead(ctx, options.WithID(7))
	if err != nil {
		t.Fatal(err)
	}

	eng := newEngine(t, &fakeEngine{team: &enginepb.AgentTeam{Id: 5, Name: "team"}})

	_, err = NewWorkingSchedule(scheduleStore{}, eng, nil, nil).PlanWorkingSchedule(ctx, read, 1)
	if !errors.Is(err, ErrEmptyForecastCalculation) || errors.Value(err, "team") != "team" {
		t.Errorf("err = %v, want %v for team", err, ErrEmptyForecastCalculation)
	}
}

// Without a period the forecast covers the schedule's days in its calendar's zone, from the
// first midnight to the one after the last day.
func TestReadWorkingScheduleForecastDefaultPeriod(t *testing.T) {
	ctx, _ := signedIn()

	read, err := options.NewRead(ctx, options.WithID(7))
	if err != nil {
		t.Fatal(err)
	}

	var got model.FilterBetween

	eng := newEngine(t, &fakeEngine{team: &enginepb.AgentTeam{Id: 5, Name: "team", ForecastCalculation: &enginepb.Lookup{Id: 3}}})
	svc := NewWorkingSchedule(scheduleStore{}, eng, NewForecastCalculation(forecastStore{period: &got}, nil), nil)

	if _, err := svc.ReadWorkingScheduleForecast(ctx, read, &model.FilterBetween{}); err != nil {
		t.Fatal(err)
	}

	from, to := time.Date(2026, 9, 30, 21, 0, 0, 0, time.UTC), time.Date(2026, 10, 31, 22, 0, 0, 0, time.UTC)
	if !got.From.Time.Equal(from) || !got.To.Time.Equal(to) {
		t.Errorf("period sent as %s..%s, want %s..%s", got.From.Time, got.To.Time, from, to)
	}
}

// A forecast with an hour that has no number of agents is rejected whole, with
// an explanation, not taken in part (Core design §3.4).
func TestForecastWithEmptyAgentsIsRejected(t *testing.T) {
	agents := int32(4)

	if _, err := readWorkingScheduleForecast(t, forecastRow(&agents), forecastRow(nil)); !errors.Is(err, ErrForecastCalculationEmptyAgents) {
		t.Errorf("err = %v, want %v", err, ErrForecastCalculationEmptyAgents)
	}
}

// One hour off the contract rejects the forecast, and the team's procedure, not the request, is at fault. The hours
// are whole in the zone of the call, which is half an hour off UTC.
func TestForecastOffTheContractIsRejected(t *testing.T) {
	zone, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}

	from := time.Date(2026, 10, 1, 0, 0, 0, 0, zone)
	period := &model.FilterBetween{From: pgtype.Timestamp{Time: from, Valid: true}, To: pgtype.Timestamp{Time: from.AddDate(0, 0, 1), Valid: true}}
	agents, negative := int32(2), int32(-1)

	row := func(at time.Time, agents *int32) *model.ForecastCalculationResult {
		return &model.ForecastCalculationResult{Timestamp: pgtype.Timestamptz{Time: at, Valid: true}, Agents: agents}
	}

	for name, c := range map[string]struct {
		rows []*model.ForecastCalculationResult
		want error
	}{
		"the first and the last hour":   {rows: []*model.ForecastCalculationResult{row(from, &agents), row(from.Add(23*time.Hour), &agents)}},
		"no number of agents":           {rows: []*model.ForecastCalculationResult{row(from, nil)}, want: ErrForecastCalculationEmptyAgents},
		"a negative number of agents":   {rows: []*model.ForecastCalculationResult{row(from, &negative)}, want: ErrForecastCalculationNegativeAgents},
		"an hour of UTC":                {rows: []*model.ForecastCalculationResult{row(time.Date(2026, 10, 1, 3, 0, 0, 0, time.UTC), &agents)}, want: ErrForecastCalculationHour},
		"an hour before the period":     {rows: []*model.ForecastCalculationResult{row(from.Add(-time.Hour), &agents)}, want: ErrForecastCalculationHour},
		"the hour the period ends at":   {rows: []*model.ForecastCalculationResult{row(from.Add(24*time.Hour), &agents)}, want: ErrForecastCalculationHour},
		"no time":                       {rows: []*model.ForecastCalculationResult{{Agents: &agents}}, want: ErrForecastCalculationEmptyTime},
		"an infinite time":              {rows: []*model.ForecastCalculationResult{{Timestamp: pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}, Agents: &agents}}, want: ErrForecastCalculationEmptyTime},
		"the same hour in another zone": {rows: []*model.ForecastCalculationResult{row(from, &agents), row(from.UTC(), &agents)}, want: ErrForecastCalculationDuplicateHour},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, user := signedIn()

			_, err := NewForecastCalculation(forecastStore{rows: c.rows}, nil).ExecuteForecastCalculation(ctx, user, &model.ForecastCalculation{Procedure: "wfm.fc"}, 5, period, zone)
			if !errors.Is(err, c.want) || errors.ID(err) != errors.ID(c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}

			if got := errors.Code(err); c.want != nil && got != codes.FailedPrecondition {
				t.Errorf("code = %s, want %s", got, codes.FailedPrecondition)
			}
		})
	}
}

// A day starts at its first moment in the zone, also where the clock skips midnight or passes it twice.
func TestDayStart(t *testing.T) {
	for name, c := range map[string]struct {
		zone string
		day  time.Time
		want string
	}{
		"midnight":                       {"Europe/Kyiv", time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC), "2026-10-24T21:00:00Z"},
		"a later time of the day":        {"Europe/Kyiv", time.Date(2026, 10, 25, 23, 59, 0, 0, time.UTC), "2026-10-24T21:00:00Z"},
		"skipped west of UTC":            {"America/Santiago", time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC), "2026-09-06T04:00:00Z"},
		"skipped east of UTC":            {"Africa/Cairo", time.Date(2026, 4, 24, 0, 0, 0, 0, time.UTC), "2026-04-23T22:00:00Z"},
		"passed twice, the first one":    {"America/Havana", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), "2026-11-01T04:00:00Z"},
		"the day after the month's last": {"America/Santiago", time.Date(2026, 8, 31, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1), "2026-09-01T04:00:00Z"},
		"the day after a skipped one":    {"America/Santiago", time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC), "2026-09-07T03:00:00Z"},
		"the eve of a skipped midnight":  {"America/Santiago", time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC), "2026-09-05T04:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			zone, err := time.LoadLocation(c.zone)
			if err != nil {
				t.Fatal(err)
			}

			if got := dayStart(c.day, zone).UTC().Format(time.RFC3339); got != c.want {
				t.Errorf("day starts at %s, want %s", got, c.want)
			}
		})
	}
}
