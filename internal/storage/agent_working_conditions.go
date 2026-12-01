package storage

import (
	"context"

	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	b "github.com/webitel/webitel-wfm/infra/storage/dbsql/builder"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
)

type AgentWorkingConditionsManager interface {
	ReadAgentWorkingConditions(ctx context.Context, read *options.Read) (*model.AgentWorkingConditions, error)
	UpdateAgentWorkingConditions(ctx context.Context, read *options.Read, in *model.AgentWorkingConditions) (*model.AgentWorkingConditions, error)
}

type AgentWorkingConditions struct {
	db dbsql.Store
}

func NewAgentWorkingConditions(db dbsql.Store) *AgentWorkingConditions {
	return &AgentWorkingConditions{
		db: db,
	}
}

func (a *AgentWorkingConditions) ReadAgentWorkingConditions(ctx context.Context, read *options.Read) (*model.AgentWorkingConditions, error) {
	return a.read(ctx, a.db.StandbyPreferred(), read)
}

func (a *AgentWorkingConditions) read(ctx context.Context, node dbsql.Node, read *options.Read) (*model.AgentWorkingConditions, error) {
	const (
		linkWorkingCondition = 1 << iota
		linkPauseTemplate
	)

	var (
		agentWorkingCondition = b.AgentWorkingConditionTable
		workingCondition      = b.WorkingConditionTable
		pauseTemplate         = b.PauseTemplateTable
		base                  = b.Select().From(agentWorkingCondition.String())

		join                 = 0
		joinWorkingCondition = func() {
			if join&linkWorkingCondition != 0 {
				return
			}

			join |= linkWorkingCondition

			base.JoinWithOption(
				b.LeftJoin(workingCondition,
					b.Equal(agentWorkingCondition.Ident("working_condition_id"), workingCondition.Ident("id")),
				),
			)
		}

		joinPauseTemplate = func() {
			if join&linkPauseTemplate != 0 {
				return
			}

			join |= linkPauseTemplate

			base.JoinWithOption(
				b.LeftJoin(pauseTemplate,
					b.Equal(agentWorkingCondition.Ident("pause_template_id"), pauseTemplate.Ident("id")),
				),
			)
		}
	)

	{
		for _, field := range []string{"working_condition", "pause_template"} {
			read.WithField(field)
		}

		for _, field := range read.Fields() {
			switch field {
			case "working_condition":
				joinWorkingCondition()

				field = b.Alias(b.JSONBuildObject(b.Lookup(workingCondition, "id", "name")), field)

			case "pause_template":
				joinPauseTemplate()

				field = b.Alias(b.OptionalLookup(pauseTemplate), field)
			}

			base.SelectMore(field)
		}
	}

	{
		base.Where(
			base.EQ(agentWorkingCondition.Ident("domain_id"), read.User().DomainID),
			base.EQ(agentWorkingCondition.Ident("agent_id"), read.ID()),
		)
	}

	var item model.AgentWorkingConditions

	sql, args := base.Build()
	if err := node.Get(ctx, &item, sql, args...); err != nil {
		return nil, err
	}

	return &item, nil
}

func (a *AgentWorkingConditions) UpdateAgentWorkingConditions(ctx context.Context, read *options.Read, in *model.AgentWorkingConditions) (*model.AgentWorkingConditions, error) {
	columns := []map[string]any{
		{
			"domain_id":            read.User().DomainID,
			"updated_by":           read.User().ID,
			"agent_id":             read.ID(),
			"working_condition_id": in.WorkingCondition.ID,
			"pause_template_id":    in.PauseTemplate.SafeID(),
		},
	}

	// The first update creates the row.
	sql, args := b.Insert(b.AgentWorkingConditionTable.Name(), columns).SQL(`ON CONFLICT (domain_id, agent_id) DO UPDATE
SET working_condition_id = EXCLUDED.working_condition_id, pause_template_id = EXCLUDED.pause_template_id, updated_by = EXCLUDED.updated_by`).Build()
	if err := a.db.Primary().Exec(ctx, sql, args...); err != nil {
		return nil, err
	}

	// The row was just committed; a standby may not have it yet.
	return a.read(ctx, a.db.Primary(), read)
}
