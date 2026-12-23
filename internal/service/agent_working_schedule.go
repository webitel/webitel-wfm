package service

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/webitel/engine"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/storage"
)

var (
	ErrAgentWorkingScheduleDateFilter = errors.InvalidArgument("invalid input: date should be within working schedule period", errors.WithID("service.agent_working_schedule.date"))
	ErrRequestTooLarge                = errors.InvalidArgument("invalid input: the request is too large", errors.WithID("service.request.too_large"))
)

// maxAgentDays sizes a write for a team of 200 agents over a month; maxTemplateRows
// bounds what it writes at up to eight shifts and pauses a day each.
const (
	maxAgentDays    = 200 * 31
	maxTemplateRows = maxAgentDays * 8
)

type AgentWorkingScheduleManager interface {
	SearchAgentsWorkingSchedule(ctx context.Context, user *model.SignedInUser, search *model.AgentWorkingScheduleSearch) (*model.AgentWorkingScheduleCalendar, error)
	CreateAgentsWorkingScheduleShifts(ctx context.Context, user *model.SignedInUser, scheduleID int64, tpl *model.WeekTemplate) ([]*model.AgentWorkingSchedule, []model.Violation, error)
	UpdateShift(ctx context.Context, user *model.SignedInUser, scheduleID, id int64, ver int32, in *model.Shift) (*model.AgentScheduleShift, error)
	DeleteShift(ctx context.Context, user *model.SignedInUser, scheduleID, id int64, ver int32) (int64, error)
}
type AgentWorkingSchedule struct {
	storage                storage.AgentWorkingScheduleManager
	workingScheduleStorage storage.WorkingScheduleManager
	engine                 *engine.Client
	audit                  *Audit
}

func NewAgentWorkingSchedule(storage storage.AgentWorkingScheduleManager, workingScheduleStorage storage.WorkingScheduleManager, engine *engine.Client, audit *Audit) *AgentWorkingSchedule {
	return &AgentWorkingSchedule{
		storage:                storage,
		workingScheduleStorage: workingScheduleStorage,
		engine:                 engine,
		audit:                  audit,
	}
}

func (a *AgentWorkingSchedule) SearchAgentsWorkingSchedule(ctx context.Context, user *model.SignedInUser, search *model.AgentWorkingScheduleSearch) (*model.AgentWorkingScheduleCalendar, error) {
	read, err := options.NewRead(ctx, options.WithID(search.WorkingScheduleID))
	if err != nil {
		return nil, err
	}

	ws, err := a.workingScheduleStorage.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	if search.SearchItem.Date == nil {
		search.SearchItem.Date = &model.FilterBetween{}
	}

	if err := schedulePeriod(ws, search.SearchItem.Date); err != nil {
		return nil, err
	}

	filtered := len(search.SupervisorIDs) > 0 || len(search.TeamIDs) > 0 || len(search.SkillIDs) > 0
	if filtered {
		search.AgentIDs, err = a.engine.AgentService().Agents(ctx, &model.AgentSearch{SupervisorIDs: search.SupervisorIDs, TeamIDs: search.TeamIDs, SkillIDs: search.SkillIDs})
		if err != nil {
			return nil, err
		}
	}

	var out model.AgentWorkingScheduleCalendar

	eg, ctx := errgroup.WithContext(ctx)

	// A filter that matched no agent leaves AgentIds empty, which storage reads
	// as no filter at all: list nobody rather than everyone.
	if !filtered || len(search.AgentIDs) > 0 {
		eg.Go(func() error {
			var err error
			if out.Items, err = a.storage.SearchAgentWorkingSchedule(ctx, user, search); err != nil {
				return err
			}

			return nil
		})
	}

	eg.Go(func() error {
		var err error
		if out.Holidays, err = a.storage.Holidays(ctx, user, search); err != nil {
			return err
		}

		return nil
	})

	eg.Go(func() error {
		var err error
		if out.Calendar, err = a.storage.ScheduleCalendar(ctx, user, search.WorkingScheduleID); err != nil {
			return err
		}

		return nil
	})

	if err := eg.Wait(); err != nil {
		return nil, err
	}

	if len(out.Items) > 0 {
		out.Total = out.Items[0].Total
	}

	out.Next, out.Items = model.ListResult(search.SearchItem.Limit(), out.Items)

	return &out, nil
}

func (a *AgentWorkingSchedule) UpdateShift(ctx context.Context, user *model.SignedInUser, scheduleID, id int64, ver int32, in *model.Shift) (*model.AgentScheduleShift, error) {
	out, err := a.storage.UpdateShift(ctx, user, scheduleID, id, ver, in)
	if err != nil {
		return nil, err
	}

	a.audit.publish(ctx, user, auditSchedules, logger.UpdateAction, scheduleItemRecord(scheduleID, "shifts", id, out))

	return out, nil
}

func (a *AgentWorkingSchedule) DeleteShift(ctx context.Context, user *model.SignedInUser, scheduleID, id int64, ver int32) (int64, error) {
	out, err := a.storage.DeleteShift(ctx, user, scheduleID, id, ver)
	if err != nil {
		return 0, err
	}

	a.audit.publish(ctx, user, auditSchedules, logger.DeleteAction, scheduleItemRecord(scheduleID, "shifts", id, nil))

	return out, nil
}

// CreateAgentsWorkingScheduleShifts writes the template and returns the agents' cells over its dates, with the days it skipped.
func (a *AgentWorkingSchedule) CreateAgentsWorkingScheduleShifts(ctx context.Context, user *model.SignedInUser, scheduleID int64, tpl *model.WeekTemplate) ([]*model.AgentWorkingSchedule, []model.Violation, error) {
	tpl.Agents = slices.Compact(slices.Sorted(slices.Values(tpl.Agents)))

	days := int(tpl.To.Sub(tpl.From).Hours()/24) + 1
	if len(tpl.Agents)*days > maxAgentDays {
		return nil, nil, errors.Wrap(ErrRequestTooLarge, errors.WithValue("agent_days", len(tpl.Agents)*days), errors.WithValue("limit", maxAgentDays))
	}

	rows := 0

	for day := tpl.From; !day.After(tpl.To); day = day.AddDate(0, 0, 1) {
		if ranges := tpl.Days[day.Weekday()]; len(ranges) > 0 {
			rows += len(tpl.Agents) * (len(ranges) + len(tpl.Pauses))
		}
	}

	if rows > maxTemplateRows {
		return nil, nil, errors.Wrap(ErrRequestTooLarge, errors.WithValue("rows", rows), errors.WithValue("limit", maxTemplateRows))
	}

	skipped, err := a.storage.CreateTemplateShifts(ctx, user, scheduleID, tpl)
	if err != nil {
		return nil, nil, err
	}

	items, err := a.storage.SearchAgentWorkingSchedule(ctx, user, &model.AgentWorkingScheduleSearch{
		WorkingScheduleID: scheduleID,
		AgentIDs:          tpl.Agents,
		SearchItem: model.SearchItem{
			Size: maxAgentDays,
			Date: &model.FilterBetween{
				From: model.DayStart(pgtype.Date{Time: tpl.From, Valid: true}),
				To:   model.DayStart(pgtype.Date{Time: tpl.To, Valid: true}),
			},
		},
	})
	if err != nil {
		return nil, nil, err
	}

	// One record per agent: the agent's cells over the template's dates, as they are after the write.
	records := make([]*logger.Record, 0, len(items))
	for _, item := range items {
		records = append(records, scheduleItemRecord(scheduleID, "agents", item.Agent.ID, item))
	}

	a.audit.publish(ctx, user, auditSchedules, logger.UpdateAction, records...)

	return items, skipped, nil
}
