package storage

import (
	"context"
	"time"

	"github.com/huandu/go-sqlbuilder"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	b "github.com/webitel/webitel-wfm/infra/storage/dbsql/builder"
	"github.com/webitel/webitel-wfm/internal/model"
)

// ErrAbsenceShiftsToDelete lists, as ReasonAbsenceShift violations, the shifts an absence would delete without confirmation.
var ErrAbsenceShiftsToDelete = errors.FailedPrecondition("the agent has shifts on the days of the absence", errors.WithID("storage.absence.shifts_to_delete"))

const ReasonAbsenceShift = "storage.absence.shift"

type AgentAbsenceManager interface {
	CreateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence, deleteShifts bool) (*model.Absence, []model.Violation, error)
	CreateAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, days []*model.Absence, deleteShifts bool) ([]*model.AgentAbsences, []model.Violation, error)
	ReadAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) (*model.Absence, error)
	SearchAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, search *model.SearchItem) ([]*model.Absence, error)
	UpdateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence) (*model.Absence, error)
	DeleteAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) error
	SearchAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, search *model.SearchItem) ([]*model.AgentAbsences, error)
}

type AgentAbsence struct {
	db dbsql.Store
}

func NewAgentAbsence(db dbsql.Store) *AgentAbsence {
	return &AgentAbsence{
		db: db,
	}
}

const absenceSelect = `SELECT aa.id, aa.domain_id, aa.created_at, aa.updated_at, aa.absent_at, aa.absence_type_id,
       json_build_object('id', crt.id, 'name', coalesce(crt.name, crt.username)) AS created_by,
       json_build_object('id', upd.id, 'name', coalesce(upd.name, upd.username)) AS updated_by
FROM wfm.agent_absence aa
         LEFT JOIN directory.wbt_user crt ON crt.id = aa.created_by
         LEFT JOIN directory.wbt_user upd ON upd.id = aa.updated_by
WHERE aa.domain_id = $1
  AND aa.agent_id = $2`

// CreateAgentAbsence sets the day for the agent as CreateAgentsAbsences does and reads it back as ReadAgentAbsence.
func (a *AgentAbsence) CreateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence, deleteShifts bool) (*model.Absence, []model.Violation, error) {
	var (
		out     model.Absence
		deleted []model.Violation
	)

	err := a.db.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
		ids, shifts, err := writeAbsences(ctx, tx, user, []int64{agentID}, []*model.Absence{in}, deleteShifts)
		if err != nil {
			return err
		}

		deleted = shifts

		return tx.Primary().Get(ctx, &out, absenceSelect+" AND aa.id = $3", user.DomainID, agentID, ids[0])
	})
	if err != nil {
		return nil, nil, err
	}

	return &out, deleted, nil
}

// CreateAgentsAbsences sets each of days for every agent, replacing the absence a day had. The agents' shifts on those days
// in a draft, pending or active schedule are deleted when deleteShifts is set, and refuse the whole write otherwise.
func (a *AgentAbsence) CreateAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, days []*model.Absence, deleteShifts bool) ([]*model.AgentAbsences, []model.Violation, error) {
	var (
		out     []*model.AgentAbsences
		deleted []model.Violation
	)

	err := a.db.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
		ids, shifts, err := writeAbsences(ctx, tx, user, agentIDs, days, deleteShifts)
		if err != nil {
			return err
		}

		deleted = shifts

		return tx.Primary().Select(ctx, &out, absencesByAgentSQL, user.DomainID, ids)
	})
	if err != nil {
		return nil, nil, err
	}

	return out, deleted, nil
}

// writeAbsences is the write of CreateAgentsAbsences; it returns the ids of the absences and the shifts it deleted.
func writeAbsences(ctx context.Context, tx dbsql.Tx, user *model.SignedInUser, agentIDs []int64, days []*model.Absence, deleteShifts bool) ([]int64, []model.Violation, error) {
	var (
		agents = make([]int64, 0, len(agentIDs)*len(days))
		dates  = make([]time.Time, 0, cap(agents))
		types  = make([]int64, 0, cap(agents))
		locks  = make([]dbsql.LockKey, 0, len(agentIDs))
	)

	for _, agent := range agentIDs {
		locks = append(locks, dbsql.OperatorLock(agent))

		for _, day := range days {
			agents, dates, types = append(agents, agent), append(dates, day.AbsentAt.Time), append(types, int64(day.AbsenceType))
		}
	}

	if err := tx.Lock(ctx, locks...); err != nil {
		return nil, nil, err
	}

	shifts, err := absenceShifts(ctx, tx, user.DomainID, agents, dates)
	if err != nil {
		return nil, nil, err
	}

	if len(shifts) > 0 && !deleteShifts {
		return nil, nil, model.Refuse(ErrAbsenceShiftsToDelete, shifts...)
	}

	if err := deleteAbsenceShifts(ctx, tx, user.DomainID, shifts); err != nil {
		return nil, nil, err
	}

	var ids []int64
	if err := tx.Primary().Select(ctx, &ids, upsertAbsencesSQL, user.DomainID, user.ID, agents, dates, types); err != nil {
		return nil, nil, err
	}

	return ids, shifts, nil
}

const upsertAbsencesSQL = `
INSERT INTO wfm.agent_absence (domain_id, created_by, updated_by, agent_id, absent_at, absence_type_id)
SELECT $1, $2, $2, r.agent_id, r.absent_at, r.absence_type_id
FROM unnest($3::bigint[], $4::date[], $5::bigint[]) AS r(agent_id, absent_at, absence_type_id)
ON CONFLICT (domain_id, agent_id, absent_at) DO UPDATE
    SET absence_type_id = EXCLUDED.absence_type_id,
        updated_by      = EXCLUDED.updated_by
RETURNING id`

const absencesByAgentSQL = `
SELECT call_center.cc_get_lookup(ca.id, coalesce(u.name, u.username))                AS agent,
       jsonb_agg(jsonb_build_object('id', aa.id, 'absent_at', aa.absent_at, 'absence_type_id', aa.absence_type_id,
                                    'created_at', aa.created_at, 'updated_at', aa.updated_at) ORDER BY aa.absent_at) AS absence
FROM wfm.agent_absence aa
         INNER JOIN call_center.cc_agent ca ON ca.domain_id = aa.domain_id AND ca.id = aa.agent_id
         INNER JOIN directory.wbt_user u ON u.id = ca.user_id
WHERE aa.domain_id = $1
  AND aa.id = ANY ($2::bigint[])
GROUP BY ca.id, u.name, u.username
ORDER BY ca.id`

// absenceShifts lists the agents' shifts on the dates, pairwise, in a schedule whose shifts can still change.
// Their schedules stay locked against a state change until the transaction ends, as shift writes lock them.
func absenceShifts(ctx context.Context, tx dbsql.Tx, domainID int64, agents []int64, dates []time.Time) ([]model.Violation, error) {
	var rows []struct {
		ID           int64       `db:"id"`
		AgentID      int64       `db:"agent_id"`
		Date         pgtype.Date `db:"schedule_at"`
		StartAt      time.Time   `db:"start_at"`
		EndAt        time.Time   `db:"end_at"`
		ScheduleID   int64       `db:"schedule_id"`
		ScheduleName string      `db:"schedule_name"`

		State model.WorkingScheduleState `db:"state"`
	}

	if err := tx.Primary().Select(ctx, &rows, absenceShiftsSQL, domainID, agents, dates); err != nil {
		return nil, err
	}

	out := make([]model.Violation, 0, len(rows))
	for _, r := range rows {
		if !r.State.ShiftsWritable() {
			continue
		}

		out = append(out, model.Violation{
			AgentID:  r.AgentID,
			Date:     r.Date,
			Reason:   ReasonAbsenceShift,
			Schedule: &model.LookupItem{ID: r.ScheduleID, Name: &r.ScheduleName},
			ShiftID:  r.ID,
			StartAt:  r.StartAt,
			EndAt:    r.EndAt,
		})
	}

	return out, nil
}

const absenceShiftsSQL = `
SELECT aws.id, wsa.agent_id, aws.schedule_at, aws.start_at, aws.end_at, ws.id AS schedule_id, ws.name AS schedule_name, ws.state
FROM unnest($2::bigint[], $3::date[]) AS r(agent_id, absent_at)
         INNER JOIN wfm.working_schedule_agent wsa ON wsa.domain_id = $1 AND wsa.agent_id = r.agent_id
         INNER JOIN wfm.working_schedule ws ON ws.domain_id = $1 AND ws.id = wsa.working_schedule_id
         INNER JOIN wfm.agent_working_schedule aws
                    ON aws.domain_id = $1 AND aws.working_schedule_agent_id = wsa.id AND aws.schedule_at = r.absent_at
ORDER BY wsa.agent_id, aws.schedule_at, aws.start_at, aws.id
FOR SHARE OF ws`

// deleteAbsenceShifts deletes the shifts with their pauses and skills, which go through the foreign keys.
func deleteAbsenceShifts(ctx context.Context, tx dbsql.Tx, domainID int64, shifts []model.Violation) error {
	if len(shifts) == 0 {
		return nil
	}

	ids := make([]int64, 0, len(shifts))
	for _, s := range shifts {
		ids = append(ids, s.ShiftID)
	}

	return tx.Primary().Exec(ctx, "DELETE FROM wfm.agent_working_schedule WHERE domain_id = $1 AND id = ANY ($2::bigint[])", domainID, ids)
}

func (a *AgentAbsence) ReadAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) (*model.Absence, error) {
	var out model.Absence
	if err := a.db.StandbyPreferred().Get(ctx, &out, absenceSelect+" AND aa.id = $3", user.DomainID, agentID, id); err != nil {
		return nil, err
	}

	return &out, nil
}

// SearchAgentAbsence lists a page of the agent's absences by date, the latest first with sort -absent_at.
func (a *AgentAbsence) SearchAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, search *model.SearchItem) ([]*model.Absence, error) {
	order := " ORDER BY aa.absent_at, aa.id"
	if search.Sort != nil && *search.Sort == "-absent_at" {
		order = " ORDER BY aa.absent_at DESC, aa.id DESC"
	}

	var out []*model.Absence
	if err := a.db.StandbyPreferred().Select(ctx, &out, absenceSelect+order+" LIMIT $3 OFFSET $4", user.DomainID, agentID, search.Limit(), search.Offset()); err != nil {
		return nil, err
	}

	return out, nil
}

// UpdateAgentAbsence moves an absence to another day or type, replacing the absence that day had. A day the agent works refuses:
// there is no confirmation here.
func (a *AgentAbsence) UpdateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence) (*model.Absence, error) {
	var out model.Absence

	err := a.db.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
		if err := tx.Lock(ctx, dbsql.OperatorLock(agentID)); err != nil {
			return err
		}

		var id int64
		if err := tx.Primary().Get(ctx, &id, "SELECT id FROM wfm.agent_absence WHERE domain_id = $1 AND agent_id = $2 AND id = $3 FOR UPDATE",
			user.DomainID, agentID, in.ID); err != nil {
			return err
		}

		shifts, err := absenceShifts(ctx, tx, user.DomainID, []int64{agentID}, []time.Time{in.AbsentAt.Time})
		if err != nil {
			return err
		}

		if len(shifts) > 0 {
			return model.Refuse(ErrAbsenceShiftsToDelete, shifts...)
		}

		// The day's other absence goes first: the key checks each row as it is written.
		if err := tx.Primary().Exec(ctx, "DELETE FROM wfm.agent_absence WHERE domain_id = $1 AND agent_id = $2 AND absent_at = $3 AND id <> $4",
			user.DomainID, agentID, in.AbsentAt.Time, in.ID); err != nil {
			return err
		}

		if err := tx.Primary().Exec(ctx, "UPDATE wfm.agent_absence SET absent_at = $4, absence_type_id = $5, updated_by = $6 WHERE domain_id = $1 AND agent_id = $2 AND id = $3",
			user.DomainID, agentID, in.ID, in.AbsentAt.Time, int64(in.AbsenceType), user.ID); err != nil {
			return err
		}

		return tx.Primary().Get(ctx, &out, absenceSelect+" AND aa.id = $3", user.DomainID, agentID, in.ID)
	})
	if err != nil {
		return nil, err
	}

	return &out, nil
}

func (a *AgentAbsence) DeleteAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) error {
	var deleted int64

	return a.db.Primary().Get(ctx, &deleted, "DELETE FROM wfm.agent_absence WHERE domain_id = $1 AND agent_id = $2 AND id = $3 RETURNING id",
		user.DomainID, agentID, id)
}

// SearchAgentsAbsences lists a page of agentIDs by name, each with its absences in the period.
func (a *AgentAbsence) SearchAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, search *model.SearchItem) ([]*model.AgentAbsences, error) {
	const name = "coalesce(u.name, u.username)"

	var desc string
	if search.Sort != nil && *search.Sort == "-name" {
		desc = " DESC"
	}

	// total counts the agents before LIMIT; a page past the last one has no row to carry it.
	page := b.Select("a.id", name+" AS name", "count(*) OVER () AS total").
		From("call_center.cc_agent a").
		Join("directory.wbt_user u", "u.id = a.user_id")
	// A deactivated agent cannot be planned, so it is not listed.
	page.Where(page.Equal("a.domain_id", user.DomainID), "a.id = ANY("+page.Var(agentIDs)+")", "u.deleted_at ISNULL")

	if search.Search != nil && *search.Search != "" {
		page.Where(page.ILike(name, search.SearchBy()))
	}

	page.OrderBy(name+desc, "a.id").Limit(int(search.Limit())).Offset(int(search.Offset()))

	sb := b.Select("call_center.cc_get_lookup(p.id, p.name) AS agent",
		`coalesce(jsonb_agg(jsonb_build_object('id', aa.id, 'absent_at', aa.absent_at, 'absence_type_id', aa.absence_type_id,
			'created_at', aa.created_at, 'updated_at', aa.updated_at) ORDER BY aa.absent_at) FILTER (WHERE aa.id IS NOT NULL), '[]') AS absence`,
		"p.total")
	// The period narrows the absences, not the agents: an agent without any still comes back.
	sql, args := sb.From(sb.BuilderAs(page, "p")).
		JoinWithOption(sqlbuilder.LeftJoin, "wfm.agent_absence aa", sb.Equal("aa.domain_id", user.DomainID), "aa.agent_id = p.id",
			sb.Between("aa.absent_at", search.Date.From, search.Date.To)).
		GroupBy("p.id", "p.name", "p.total").
		OrderBy("p.name"+desc, "p.id").
		Build()

	var items []*model.AgentAbsences
	if err := a.db.StandbyPreferred().Select(ctx, &items, sql, args...); err != nil {
		return nil, err
	}

	return items, nil
}
