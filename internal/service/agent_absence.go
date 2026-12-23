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
	"github.com/webitel/webitel-wfm/internal/storage"
	"github.com/webitel/webitel-wfm/pkg/compare"
)

type AgentAbsenceManager interface {
	CreateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence, deleteShifts bool) (*model.Absence, []model.Violation, error)
	ReadAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) (*model.Absence, error)
	SearchAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, search *model.SearchItem) ([]*model.Absence, error)
	UpdateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence) (*model.Absence, error)
	DeleteAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) error

	CreateAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, ranges []*model.AbsenceRange, deleteShifts bool) ([]*model.AgentAbsences, []model.Violation, error)
	SearchAgentsAbsences(ctx context.Context, user *model.SignedInUser, agents *model.AgentSearch, search *model.SearchItem) ([]*model.AgentAbsences, bool, error)
}

type AgentAbsence struct {
	storage storage.AgentAbsenceManager
	audit   *Audit
	engine  *engine.Client
}

func NewAgentAbsence(storage storage.AgentAbsenceManager, audit *Audit, engine *engine.Client) *AgentAbsence {
	return &AgentAbsence{
		storage: storage,
		audit:   audit,
		engine:  engine,
	}
}

// checkAgents refuses unless engine gives the user every one of the sorted, distinct agents.
func (a *AgentAbsence) checkAgents(ctx context.Context, agentIDs []int64) error {
	agents, err := a.engine.AgentService().Agents(ctx, &model.AgentSearch{IDs: agentIDs})
	if err != nil {
		return err
	}

	if !compare.ElementsMatch(agents, agentIDs) {
		return errors.Wrap(ErrAgentNotAllowed, errors.WithID("service.agent.access"), errors.WithValue("agents", agentIDs))
	}

	return nil
}

func (a *AgentAbsence) CreateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence, deleteShifts bool) (*model.Absence, []model.Violation, error) {
	if err := a.checkAgents(ctx, []int64{agentID}); err != nil {
		return nil, nil, err
	}

	out, violations, err := a.storage.CreateAgentAbsence(ctx, user, agentID, in, deleteShifts)
	if err != nil {
		return nil, nil, err
	}

	a.audit.publish(ctx, user, auditAbsences, logger.CreateAction, absenceRecord(model.LookupItem{ID: agentID}, out))

	return out, violations, nil
}

func (a *AgentAbsence) ReadAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) (*model.Absence, error) {
	if err := a.checkAgents(ctx, []int64{agentID}); err != nil {
		return nil, err
	}

	return a.storage.ReadAgentAbsence(ctx, user, agentID, id)
}

func (a *AgentAbsence) SearchAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, search *model.SearchItem) ([]*model.Absence, error) {
	if err := a.checkAgents(ctx, []int64{agentID}); err != nil {
		return nil, err
	}

	out, err := a.storage.SearchAgentAbsence(ctx, user, agentID, search)
	if err != nil {
		return nil, err
	}

	_, out = model.ListResult(search.Limit(), out)

	return out, nil
}

func (a *AgentAbsence) UpdateAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID int64, in *model.Absence) (*model.Absence, error) {
	if err := a.checkAgents(ctx, []int64{agentID}); err != nil {
		return nil, err
	}

	out, err := a.storage.UpdateAgentAbsence(ctx, user, agentID, in)
	if err != nil {
		return nil, err
	}

	a.audit.publish(ctx, user, auditAbsences, logger.UpdateAction, absenceRecord(model.LookupItem{ID: agentID}, out))

	return out, nil
}

func (a *AgentAbsence) DeleteAgentAbsence(ctx context.Context, user *model.SignedInUser, agentID, id int64) error {
	if err := a.checkAgents(ctx, []int64{agentID}); err != nil {
		return err
	}

	// The change log keeps the last state of what is deleted.
	last, err := a.storage.ReadAgentAbsence(ctx, user, agentID, id)
	if err != nil {
		return err
	}

	if err := a.storage.DeleteAgentAbsence(ctx, user, agentID, id); err != nil {
		return err
	}

	a.audit.publish(ctx, user, auditAbsences, logger.DeleteAction, absenceRecord(model.LookupItem{ID: agentID}, last))

	return nil
}

// CreateAgentsAbsences sets the ranges for every agent, up to a team of 200 agents over a month.
func (a *AgentAbsence) CreateAgentsAbsences(ctx context.Context, user *model.SignedInUser, agentIDs []int64, ranges []*model.AbsenceRange, deleteShifts bool) ([]*model.AgentAbsences, []model.Violation, error) {
	agentIDs = slices.Compact(slices.Sorted(slices.Values(agentIDs)))

	// Counted before the ranges are expanded, so a huge one is refused without allocating it.
	days := 0
	for _, r := range ranges {
		days += int(r.To.Sub(r.From).Hours()/24) + 1
	}

	if len(agentIDs)*days > maxAgentDays {
		return nil, nil, errors.Wrap(ErrRequestTooLarge, errors.WithValue("agent_days", len(agentIDs)*days), errors.WithValue("limit", maxAgentDays))
	}

	if err := a.checkAgents(ctx, agentIDs); err != nil {
		return nil, nil, err
	}

	out, violations, err := a.storage.CreateAgentsAbsences(ctx, user, agentIDs, absenceDays(ranges, days), deleteShifts)
	if err != nil {
		return nil, nil, err
	}

	var records []*logger.Record

	for _, agent := range out {
		for _, absence := range agent.Absence {
			records = append(records, absenceRecord(agent.Agent, absence))
		}
	}

	a.audit.publish(ctx, user, auditAbsences, logger.CreateAction, records...)

	return out, violations, nil
}

// absenceDays expands the ranges into days, a later range winning a day two of them share.
func absenceDays(ranges []*model.AbsenceRange, n int) []*model.Absence {
	var (
		out = make([]*model.Absence, 0, n)
		at  = make(map[time.Time]int, n)
	)

	for _, r := range ranges {
		for day := r.From; !day.After(r.To); day = day.AddDate(0, 0, 1) {
			absence := &model.Absence{AbsentAt: pgtype.Date{Time: day, Valid: true}, AbsenceType: r.AbsenceType}
			if i, ok := at[day]; ok {
				out[i] = absence

				continue
			}

			at[day] = len(out)
			out = append(out, absence)
		}
	}

	return out
}

// SearchAgentsAbsences lists the agents engine gives the user, with or without absences.
func (a *AgentAbsence) SearchAgentsAbsences(ctx context.Context, user *model.SignedInUser, agents *model.AgentSearch, search *model.SearchItem) ([]*model.AgentAbsences, bool, error) {
	ids, err := a.engine.AgentService().Agents(ctx, agents)
	if err != nil {
		return nil, false, err
	}

	out, err := a.storage.SearchAgentsAbsences(ctx, user, ids, search)
	if err != nil {
		return nil, false, err
	}

	next, out := model.ListResult(search.Limit(), out)

	return out, next, nil
}
