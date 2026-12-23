package service

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/config"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/storage"
	"github.com/webitel/webitel-wfm/pkg/planner"
)

var (
	ErrPlanningEmptyForecast = errors.FailedPrecondition("the forecast is empty for the whole period", errors.WithID("service.planning.empty_forecast"))
	ErrPlanningConditions    = errors.FailedPrecondition("an agent's workday or shift template is off the 15-minute steps planning works in", errors.WithID("service.planning.conditions"))
)

// An hour short weighs as much as three hours over.
const planningShortWeight = 3

const slot = 15 * time.Minute

// Planning runs the planning jobs Plan queues: it places the shifts and writes them over the schedule's.
type Planning struct {
	storage    storage.PlanningManager
	forecast   ForecastCalculationManager
	owner      string
	dailyRest  time.Duration
	weeklyRest time.Duration
	audit      *Audit
}

func NewPlanning(storage storage.PlanningManager, forecast ForecastCalculationManager, cfg *config.Config, audit *Audit) *Planning {
	return &Planning{storage: storage, forecast: forecast, owner: cfg.Service.NodeID, dailyRest: cfg.DailyRest, weeklyRest: cfg.WeeklyRest, audit: audit}
}

func (*Planning) Kind() model.JobKind { return model.JobKindPlanning }

func (p *Planning) Run(ctx context.Context, job *model.Job) error {
	user := &model.SignedInUser{DomainID: *job.DomainID}
	if job.CreatedBy != nil {
		user.ID = *job.CreatedBy
	}

	if job.CreatedIP != nil {
		user.IP = *job.CreatedIP
	}

	in, err := p.storage.PlanningInput(ctx, user.DomainID, *job.WorkingScheduleID)
	if err != nil {
		return err
	}

	if in.Forecast == 0 {
		return ErrEmptyForecastCalculation
	}

	zone, err := time.LoadLocation(in.Calendar.TimeZone)
	if err != nil {
		return err
	}

	period := &model.FilterBetween{From: pgtype.Timestamp{Time: in.Start, Valid: true}, To: pgtype.Timestamp{Time: in.End, Valid: true}}

	forecast, err := p.forecast.ExecuteForecastCalculation(ctx, user, &model.ForecastCalculation{DomainRecord: model.DomainRecord{ID: in.Forecast}},
		in.Team, dayBounds(period, zone), zone)
	if err != nil {
		return err
	}

	problem, err := planningProblem(in, forecast, zone, p.dailyRest, p.weeklyRest)
	if err != nil {
		return err
	}

	placed, err := planner.Plan(ctx, problem)
	if errors.Is(err, planner.ErrEmptyForecast) {
		return ErrPlanningEmptyForecast
	} else if err != nil {
		return err
	}

	from := midnight(in.Start, 0, zone)

	shifts := make([]*model.Shift, 0, len(placed))
	for _, s := range placed {
		agent := in.Agents[s.Agent]
		shift := &model.Shift{AgentID: agent.ID, Start: from.Add(time.Duration(s.From) * slot), End: from.Add(time.Duration(s.To) * slot)}

		for i, at := range s.Pauses {
			start := from.Add(time.Duration(at) * slot)
			shift.Pauses = append(shift.Pauses, &model.ShiftPause{
				Start: start, End: start.Add(time.Duration(agent.Pauses[i].Duration) * time.Minute), Cause: agent.Pauses[i].Cause,
			})
		}

		shifts = append(shifts, shift)
	}

	if err := p.storage.WritePlanning(ctx, p.owner, job, user, shifts); err != nil {
		return err
	}

	p.audit.publish(ctx, user, auditSchedules, logger.UpdateAction,
		scheduleItemRecord(*job.WorkingScheduleID, "planning", job.ID, map[string]any{"state": model.JobStateDone, "shifts": len(shifts)}))

	return nil
}

// planningProblem is the schedule as the planner takes it: the forecast hour by hour, the calendar's hours by day and
// each agent's conditions, with absences and dates of other active schedules blocked up to the day after the period.
func planningProblem(in *model.PlanningInput, forecast []*model.ForecastCalculationResult, zone *time.Location, dailyRest, weeklyRest time.Duration) (*planner.Problem, error) {
	days := int(in.End.Sub(in.Start)/(24*time.Hour)) + 1
	from := midnight(in.Start, 0, zone)
	slots := int(midnight(in.Start, days, zone).Sub(from) / slot)
	slotOf := func(t time.Time, round func(float64) float64) int {
		return int(round(float64(t.Sub(from)) / float64(slot)))
	}
	dayOf := func(date time.Time) int { return int(date.Sub(in.Start) / (24 * time.Hour)) }

	p := &planner.Problem{
		Zone: zone, First: in.Start, Days: days, Demand: make([]int, slots), Windows: make([]planner.Window, days),
		ShortWeight: planningShortWeight, DailyRest: int(dailyRest / time.Minute), WeeklyRest: int(weeklyRest / time.Minute),
	}

	for _, f := range forecast {
		for s := slotOf(f.Timestamp.Time, math.Floor); s < slotOf(f.Timestamp.Time.Add(time.Hour), math.Floor); s++ {
			if s >= 0 && s < slots {
				p.Demand[s] = int(*f.Agents)
			}
		}
	}

	holiday := make([]bool, days)
	for _, h := range in.Holidays {
		if d := dayOf(h); d >= 0 && d < days {
			holiday[d] = true
		}
	}

	// A day of several ranges works from the first start to the last end, inside the 15-minute steps.
	for d := range days {
		ranges := in.Calendar.Week[in.Start.AddDate(0, 0, d).Weekday()].Ranges
		if holiday[d] || len(ranges) == 0 {
			continue
		}

		w := planner.Window{Start: (int(ranges[0].Start) + 14) / 15 * 15}
		for _, r := range ranges {
			w.End = max(w.End, int(r.End)/15*15)
		}

		if w.Start < w.End {
			p.Windows[d] = w
		}
	}

	for _, a := range in.Agents {
		ag := planner.Agent{Blocked: make([]bool, days+1)}
		quota := 0.0

		for d := range days {
			if date := in.Start.AddDate(0, 0, d); a.WorkdaysPerMonth != nil {
				quota += float64(*a.WorkdaysPerMonth) / float64(time.Date(date.Year(), date.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day())
			} else if p.Windows[d] != (planner.Window{}) {
				quota++
			}
		}

		ag.Quota = int(math.Round(quota))

		if a.WorkdayHours != nil {
			ag.Minutes = int(math.Round(*a.WorkdayHours * 60))
		}

		ok := ag.Minutes%15 == 0 && ag.Minutes <= 1440
		for _, t := range a.Template {
			ok = ok && t.Start%15 == 0 && t.End%15 == 0 && t.Start >= 0 && t.Start < 1440 && t.End >= 0 && t.End <= 1440
			ag.Template = append(ag.Template, planner.Interval{Start: int(t.Start), End: int(t.End) % 1440}) // 24:00 is the next midnight
		}

		if !ok {
			return nil, errors.Wrap(ErrPlanningConditions, errors.WithValue("agent_id", a.ID))
		}

		for _, c := range a.Pauses {
			ag.Pauses = append(ag.Pauses, int(c.Duration))
		}

		for _, date := range a.Absences {
			if d := dayOf(date); d >= 0 && d <= days {
				ag.Blocked[d] = true
			}
		}

		for _, b := range a.Busy {
			if d := dayOf(b.Date.Time); d >= 0 && d <= days {
				ag.Blocked[d] = true
			}

			ag.Busy = append(ag.Busy, planner.Span{From: slotOf(b.Start, math.Floor), To: slotOf(b.End, math.Ceil)})
		}

		p.Agents = append(p.Agents, ag)
	}

	return p, nil
}

// midnight is the start of the day days after date, as the planner counts its slots from.
func midnight(date time.Time, days int, zone *time.Location) time.Time {
	return time.Date(date.Year(), date.Month(), date.Day()+days, 0, 0, 0, 0, zone)
}
