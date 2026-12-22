package storage

import (
	"context"
	"encoding/json"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
)

var ErrPlanningDataChanged = errors.Aborted("the schedule data changed while planning; plan it again", errors.WithID("storage.planning.data_changed"))

type PlanningManager interface {
	PlanningInput(ctx context.Context, domainID, scheduleID int64) (*model.PlanningInput, error)
	WritePlanning(ctx context.Context, owner string, job *model.Job, user *model.SignedInUser, shifts []*model.Shift) error
}

type Planning struct {
	db dbsql.Store
}

func NewPlanning(db dbsql.Store) *Planning {
	return &Planning{db: db}
}

const planningScheduleSQL = `
SELECT ws.team_id, coalesce(t.forecast_calculation_id, 0) AS forecast_calculation_id, ws.start_date_at, ws.end_date_at
FROM wfm.working_schedule ws
         INNER JOIN call_center.cc_team t ON t.domain_id = ws.domain_id AND t.id = ws.team_id
WHERE ws.domain_id = $1
  AND ws.id = $2`

// Absences up to the day after the period, which a night shift of its last day runs into; shifts of other active
// schedules from a week around it, as the rest after them and the weekly rest reach in.
const planningAgentsSQL = `
SELECT wsa.agent_id                AS id,
       wc.workday_hours,
       wc.workdays_per_month,
       coalesce(st.times, '[]')    AS template,
       coalesce((SELECT jsonb_agg(jsonb_build_object('duration', ptc.duration, 'cause',
                                                     CASE WHEN ptc.pause_cause_id IS NOT NULL THEN jsonb_build_object('id', ptc.pause_cause_id) END)
                                  ORDER BY ptc.id)
                 FROM wfm.pause_template_cause ptc
                 WHERE ptc.domain_id = $1
                   AND ptc.pause_template_id = coalesce(awc.pause_template_id, wc.pause_template_id)
                   AND ptc.duration > 0), '[]') AS pauses,
       array(SELECT a.absent_at
             FROM wfm.agent_absence a
             WHERE a.domain_id = $1
               AND a.agent_id = wsa.agent_id
               AND a.absent_at BETWEEN $3 AND $4::date + 1
             ORDER BY a.absent_at) AS absences,
       coalesce((SELECT jsonb_agg(jsonb_build_object('date', aws.schedule_at, 'start', aws.start_at, 'end', aws.end_at) ORDER BY aws.start_at)
                 FROM wfm.agent_working_schedule aws
                          INNER JOIN wfm.working_schedule_agent o ON o.id = aws.working_schedule_agent_id
                          INNER JOIN wfm.working_schedule ows ON ows.id = o.working_schedule_id
                 WHERE o.agent_id = wsa.agent_id
                   AND ows.domain_id = $1
                   AND ows.id <> $2
                   AND ows.state = $5
                   AND aws.end_at > $3::date - 8
                   AND aws.start_at < $4::date + 9), '[]') AS busy
FROM wfm.working_schedule_agent wsa
         INNER JOIN call_center.cc_agent ca ON ca.domain_id = wsa.domain_id AND ca.id = wsa.agent_id
         INNER JOIN directory.wbt_user u ON u.id = ca.user_id
         LEFT JOIN wfm.agent_working_conditions awc ON awc.domain_id = wsa.domain_id AND awc.agent_id = wsa.agent_id
         LEFT JOIN wfm.working_condition wc ON wc.domain_id = awc.domain_id AND wc.id = awc.working_condition_id
         LEFT JOIN wfm.shift_template st ON st.domain_id = wc.domain_id AND st.id = wc.shift_template_id
WHERE wsa.domain_id = $1
  AND wsa.working_schedule_id = $2
  AND u.deleted_at IS NULL
ORDER BY wsa.agent_id`

// PlanningInput reads the schedule's period, calendar and active agents; a deactivated agent is not planned.
func (p *Planning) PlanningInput(ctx context.Context, domainID, scheduleID int64) (*model.PlanningInput, error) {
	var in model.PlanningInput
	if err := p.db.Primary().Get(ctx, &in, planningScheduleSQL, domainID, scheduleID); err != nil {
		return nil, err
	}

	var err error
	if in.Calendar, err = scheduleCalendar(ctx, p.db, &model.SignedInUser{DomainID: domainID}, scheduleID); err != nil {
		return nil, err
	}

	if err := p.db.Primary().Select(ctx, &in.Holidays, "SELECT date FROM "+agentWorkingScheduleHolidaysView+
		" WHERE domain_id = $1 AND working_schedule_id = $2", domainID, scheduleID); err != nil {
		return nil, err
	}

	if err := p.db.Primary().Select(ctx, &in.Agents, planningAgentsSQL, domainID, scheduleID, in.Start, in.End,
		int16(model.WorkingScheduleStateActive)); err != nil {
		return nil, err
	}

	return &in, nil
}

// WritePlanning replaces the schedule's shifts with the planner's and completes the job in one transaction. It locks
// the job first: a job canceled or no longer owner's writes nothing, and a cancel meanwhile waits and finds it done.
func (p *Planning) WritePlanning(ctx context.Context, owner string, job *model.Job, user *model.SignedInUser, shifts []*model.Shift) error {
	agents := make([]dbsql.LockKey, 0, len(shifts))
	for _, shift := range shifts {
		agents = append(agents, dbsql.OperatorLock(shift.AgentID))
	}

	return p.db.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
		jobs := NewJob(tx)
		if err := jobs.Lock(ctx, owner, job.ID); err != nil {
			return err
		}

		if err := tx.Lock(ctx, agents...); err != nil {
			return err
		}

		schedule, err := readSchedule(ctx, tx, user.DomainID, *job.WorkingScheduleID, lockNoKeyUpdate)
		if err != nil {
			return err
		}

		if err := model.ValidateShifts(shifts, schedule.zone); err != nil {
			return err
		}

		var deleted []int64
		if err := tx.Primary().Select(ctx, &deleted, deleteShiftsSQL, schedule.ID, schedule.StartDate, schedule.EndDate); err != nil {
			return err
		}

		violations, err := shiftViolations(ctx, tx, schedule, shifts, 0)
		if err != nil {
			return err
		}

		if len(violations) > 0 {
			return planningRefusal(schedule.ID, violations)
		}

		var created []int64
		if len(shifts) > 0 {
			if created, err = insertShifts(ctx, tx, user, schedule, shifts, &job.ID); err != nil {
				return err
			}
		}

		if err := tx.Primary().Exec(ctx, "UPDATE wfm.working_schedule SET ver = ver + 1 WHERE domain_id = $1 AND id = $2", user.DomainID, schedule.ID); err != nil {
			return err
		}

		result, err := json.Marshal(map[string]int{"deleted": len(deleted), "created": len(created)})
		if err != nil {
			return err
		}

		return jobs.Complete(ctx, owner, job.ID, result)
	})
}

// planningRefusal: the planner keeps clear of absences, other active schedules and deactivated agents as it read them,
// so a violation of those means the data changed meanwhile; any other is the planner's defect.
func planningRefusal(scheduleID int64, violations []model.Violation) error {
	for _, v := range violations {
		switch {
		case v.Reason == ReasonShiftAbsence, v.Reason == ReasonShiftLockedDate, v.Reason == ReasonShiftAgentDeactivated:
		case v.Reason == ReasonShiftOverlap && v.Schedule != nil && v.Schedule.ID != scheduleID:
		default:
			return model.Refuse(ErrShiftsRefused, violations...)
		}
	}

	return model.Refuse(ErrPlanningDataChanged, violations...)
}
