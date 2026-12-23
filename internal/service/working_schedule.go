package service

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/webitel/engine"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/storage"
	"github.com/webitel/webitel-wfm/pkg/compare"
	"github.com/webitel/webitel-wfm/pkg/timeutils"
)

var (
	ErrWorkingScheduleUpdateDraft = errors.InvalidArgument("working schedule can only be updated in a draft state", errors.WithID("service.working_schedule.state"))
	ErrAgentNotAllowed            = errors.Forbidden("you haven't read access to a desired set of agents")
	ErrAgentDeactivated           = errors.InvalidArgument("agents of deactivated users can't be added to a working schedule", errors.WithID("service.working_schedule.agent_deactivated"))
	ErrEmptyForecastCalculation   = errors.FailedPrecondition("the team has no forecast calculation to plan by", errors.WithID("service.working_schedule.empty_forecast_calculation"))
)

type WorkingScheduleManager interface {
	CreateWorkingSchedule(ctx context.Context, user *model.SignedInUser, in *model.WorkingSchedule) (*model.WorkingSchedule, error)
	ReadWorkingSchedule(ctx context.Context, read *options.Read) (*model.WorkingSchedule, error)

	ReadWorkingScheduleForecast(ctx context.Context, read *options.Read, date *model.FilterBetween) ([]*model.ForecastCalculationResult, error)
	ReadWorkingSchedulePlanned(ctx context.Context, read *options.Read, date *model.FilterBetween) ([]*model.PlannedSlot, []*model.PlannedDay, error)

	SearchWorkingSchedule(ctx context.Context, search *options.Search, teamIDs []int64, states []model.WorkingScheduleState) ([]*model.WorkingSchedule, bool, error)
	UpdateWorkingSchedule(ctx context.Context, user *model.SignedInUser, in *model.WorkingSchedule) (*model.WorkingSchedule, error)
	DeleteWorkingSchedule(ctx context.Context, read *options.Read) (int64, error)

	UpdateWorkingScheduleAddAgents(ctx context.Context, read *options.Read, agentIDs []int64) ([]*model.LookupItem, error)
	UpdateWorkingScheduleRemoveAgents(ctx context.Context, read *options.Read, agentIDs []int64) error
	UpdateWorkingScheduleBlockOutsideActivity(ctx context.Context, read *options.Read, ver int32, block bool) (*model.WorkingSchedule, error)
	UpdateWorkingScheduleState(ctx context.Context, read *options.Read, ver int32, state model.WorkingScheduleState, fillDaysOff *bool) (*model.WorkingSchedule, int32, error)

	PlanWorkingSchedule(ctx context.Context, read *options.Read, ver int32) (*model.PlanningJob, error)
	CancelWorkingSchedulePlanning(ctx context.Context, read *options.Read) (*model.PlanningJob, error)
}

type WorkingSchedule struct {
	storage storage.WorkingScheduleManager

	engine   *engine.Client
	forecast ForecastCalculationManager
	audit    *Audit
}

func NewWorkingSchedule(storage storage.WorkingScheduleManager, engine *engine.Client, forecast ForecastCalculationManager, audit *Audit) *WorkingSchedule {
	return &WorkingSchedule{
		storage:  storage,
		engine:   engine,
		forecast: forecast,
		audit:    audit,
	}
}

func (w *WorkingSchedule) CreateWorkingSchedule(ctx context.Context, user *model.SignedInUser, in *model.WorkingSchedule) (*model.WorkingSchedule, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	agents, err := w.teamAgents(ctx, user.DomainID, in.Team.ID)
	if err != nil {
		return nil, err
	}

	in.Agents = agents

	out, err := w.storage.CreateWorkingSchedule(ctx, user, in)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, user, auditSchedules, logger.CreateAction, scheduleRecord(out.ID, out))

	return out, nil
}

// teamAgents are the team's agents the user can read, without deactivated users.
func (w *WorkingSchedule) teamAgents(ctx context.Context, domainID, teamID int64) ([]*model.LookupItem, error) {
	agentIDs, err := w.engine.AgentService().Agents(ctx, &model.AgentSearch{TeamIDs: []int64{teamID}})
	if err != nil {
		return nil, err
	}

	deactivated, err := w.storage.DeactivatedAgents(ctx, domainID, agentIDs)
	if err != nil {
		return nil, err
	}

	agents := make([]*model.LookupItem, 0, len(agentIDs))
	for _, a := range agentIDs {
		if slices.Contains(deactivated, a) {
			continue
		}

		agents = append(agents, &model.LookupItem{ID: a})
	}

	return agents, nil
}

func (w *WorkingSchedule) ReadWorkingSchedule(ctx context.Context, read *options.Read) (*model.WorkingSchedule, error) {
	out, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (w *WorkingSchedule) ReadWorkingScheduleForecast(ctx context.Context, read *options.Read, date *model.FilterBetween) ([]*model.ForecastCalculationResult, error) {
	ws, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	if err := schedulePeriod(ws, date); err != nil {
		return nil, err
	}

	team, err := w.engine.TeamService().Team(ctx, ws.Team.ID)
	if err != nil {
		return nil, err
	}

	// The schedule page shows 0 for a team without a forecast calculation; only Plan refuses it.
	if team.GetForecastCalculation().GetId() == 0 {
		return nil, nil
	}

	calendar, err := w.storage.ScheduleCalendar(ctx, read.User(), read.ID())
	if err != nil {
		return nil, err
	}

	zone, err := time.LoadLocation(calendar.TimeZone)
	if err != nil {
		return nil, err
	}

	item := &model.ForecastCalculation{DomainRecord: model.DomainRecord{ID: team.GetForecastCalculation().GetId()}}

	forecast, err := w.forecast.ExecuteForecastCalculation(ctx, read.User(), item, team.GetId(), dayBounds(date, zone), zone)
	if err != nil {
		return nil, err
	}

	return forecast, nil
}

func (w *WorkingSchedule) ReadWorkingSchedulePlanned(ctx context.Context, read *options.Read, date *model.FilterBetween) ([]*model.PlannedSlot, []*model.PlannedDay, error) {
	ws, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, nil, err
	}

	if err := schedulePeriod(ws, date); err != nil {
		return nil, nil, err
	}

	return w.storage.ReadWorkingSchedulePlanned(ctx, read, date)
}

// schedulePeriod takes an absent bound of date from the schedule and refuses days outside it.
func schedulePeriod(ws *model.WorkingSchedule, date *model.FilterBetween) error {
	if !date.From.Valid {
		date.From = model.DayStart(ws.StartDateAt)
	}

	if !date.To.Valid {
		date.To = model.DayStart(ws.EndDateAt)
	}

	period := timeutils.NewPeriod(date.From.Time, date.To.Time, timeutils.IncludeAll)
	if !timeutils.NewPeriod(ws.StartDateAt.Time, ws.EndDateAt.Time, timeutils.IncludeAll).Contains(period) {
		return ErrAgentWorkingScheduleDateFilter
	}

	return nil
}

// dayBounds are the days of date in zone: from the first midnight to the one after the last day.
func dayBounds(date *model.FilterBetween, zone *time.Location) *model.FilterBetween {
	return &model.FilterBetween{
		From: pgtype.Timestamp{Time: dayStart(date.From.Time, zone), Valid: true},
		To:   pgtype.Timestamp{Time: dayStart(date.To.Time.AddDate(0, 0, 1), zone), Valid: true},
	}
}

// dayStart is the first moment of day's date in zone. Where the clock skips midnight, time.Date may give the hour
// before it, on the eve; that hour's offset ends where the day starts.
func dayStart(day time.Time, zone *time.Location) time.Time {
	at := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, zone)
	if at.Day() != day.Day() {
		_, at = at.ZoneBounds()
	}

	return at
}

func (w *WorkingSchedule) SearchWorkingSchedule(ctx context.Context, search *options.Search, teamIDs []int64, states []model.WorkingScheduleState) ([]*model.WorkingSchedule, bool, error) {
	out, err := w.storage.SearchWorkingSchedule(ctx, search, teamIDs, states)
	if err != nil {
		return nil, false, err
	}

	next, out := model.ListResult(int32(search.Size()), out)

	return out, next, nil
}

func (w *WorkingSchedule) UpdateWorkingSchedule(ctx context.Context, user *model.SignedInUser, in *model.WorkingSchedule) (*model.WorkingSchedule, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	read, err := options.NewRead(ctx, options.WithID(in.ID))
	if err != nil {
		return nil, err
	}

	item, err := w.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	// Before the state check, so a stale client rereads first; a state change bumps ver, so the storage guard covers a racing one.
	if item.Ver != in.Ver {
		return nil, storage.ErrWorkingScheduleVersionConflict
	}

	if item.State != model.WorkingScheduleStateDraft {
		return nil, errors.Wrap(ErrWorkingScheduleUpdateDraft, errors.WithValue("state", item.State.String()))
	}

	// The storage replaces the agents with these only when the team changes.
	if item.Team.ID != in.Team.ID {
		if in.Agents, err = w.teamAgents(ctx, user.DomainID, in.Team.ID); err != nil {
			return nil, err
		}
	}

	out, err := w.storage.UpdateWorkingSchedule(ctx, user, in)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, user, auditSchedules, logger.UpdateAction, scheduleRecord(out.ID, out))

	return out, nil
}

func (w *WorkingSchedule) DeleteWorkingSchedule(ctx context.Context, read *options.Read) (int64, error) {
	// The change log keeps the last state of what is deleted.
	last, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return 0, err
	}

	out, err := w.storage.DeleteWorkingSchedule(ctx, read)
	if err != nil {
		return 0, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.DeleteAction, scheduleRecord(read.ID(), last))

	return out, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleAddAgents(ctx context.Context, read *options.Read, agentIDs []int64) ([]*model.LookupItem, error) {
	// A repeated id would fail the match with engine's answer below.
	agentIDs = slices.Compact(slices.Sorted(slices.Values(agentIDs)))

	if err := w.allowedAgents(ctx, agentIDs); err != nil {
		return nil, err
	}

	deactivated, err := w.storage.DeactivatedAgents(ctx, read.User().DomainID, agentIDs)
	if err != nil {
		return nil, err
	}

	if len(deactivated) > 0 {
		return nil, errors.Wrap(ErrAgentDeactivated, errors.WithValue("agents", deactivated))
	}

	out, err := w.storage.UpdateWorkingScheduleAddAgents(ctx, read, agentIDs)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.CreateAction, agentRecords(read.ID(), out, agentIDs)...)

	return out, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleRemoveAgents(ctx context.Context, read *options.Read, agentIDs []int64) error {
	if err := w.allowedAgents(ctx, agentIDs); err != nil {
		return err
	}

	before, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return err
	}

	if err := w.storage.UpdateWorkingScheduleRemoveAgents(ctx, read, agentIDs); err != nil {
		return err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.DeleteAction, agentRecords(read.ID(), before.Agents, agentIDs)...)

	return nil
}

// allowedAgents refuses unless the user has read access to every agent; the ids are unique.
func (w *WorkingSchedule) allowedAgents(ctx context.Context, agentIDs []int64) error {
	agents, err := w.engine.AgentService().Agents(ctx, &model.AgentSearch{IDs: agentIDs})
	if err != nil {
		return err
	}

	if !compare.ElementsMatch(agents, agentIDs) {
		return errors.Wrap(ErrAgentNotAllowed, errors.WithID("service.working_schedule.check_agents"))
	}

	return nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleBlockOutsideActivity(ctx context.Context, read *options.Read, ver int32, block bool) (*model.WorkingSchedule, error) {
	out, err := w.storage.UpdateWorkingScheduleBlockOutsideActivity(ctx, read, ver, block)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.UpdateAction, scheduleRecord(out.ID, out))

	return out, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleState(ctx context.Context, read *options.Read, ver int32, state model.WorkingScheduleState, fillDaysOff *bool) (*model.WorkingSchedule, int32, error) {
	out, filled, err := w.storage.UpdateWorkingScheduleState(ctx, read, ver, state, fillDaysOff)
	if err != nil {
		return nil, 0, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.UpdateAction, scheduleRecord(out.ID, out))

	return out, filled, nil
}

func (w *WorkingSchedule) PlanWorkingSchedule(ctx context.Context, read *options.Read, ver int32) (*model.PlanningJob, error) {
	ws, err := w.storage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	team, err := w.engine.TeamService().Team(ctx, ws.Team.ID)
	if err != nil {
		return nil, err
	}

	if team.GetForecastCalculation().GetId() == 0 {
		return nil, errors.Wrap(ErrEmptyForecastCalculation, errors.WithValue("team", team.GetName()))
	}

	job, err := w.storage.PlanWorkingSchedule(ctx, read, ver)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.CreateAction, scheduleItemRecord(read.ID(), "planning", job.ID, job))

	return job, nil
}

func (w *WorkingSchedule) CancelWorkingSchedulePlanning(ctx context.Context, read *options.Read) (*model.PlanningJob, error) {
	job, err := w.storage.CancelWorkingSchedulePlanning(ctx, read)
	if err != nil {
		return nil, err
	}

	w.audit.publish(ctx, read.User(), auditSchedules, logger.UpdateAction, scheduleItemRecord(read.ID(), "planning", job.ID, job))

	return job, nil
}
