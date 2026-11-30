package service

import (
	"testing"

	"github.com/stretchr/testify/mock"

	storagemocks "github.com/webitel/webitel-wfm/gen/go/mocks/internal_/storage"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
)

// A bulk create answers with every agent it wrote. It is not a page of a list,
// so a batch the size of a page keeps its last agent.
func TestCreateAgentsAbsencesReturnsEveryAgent(t *testing.T) {
	ctx, _ := signedIn()

	search, err := options.NewSearch(ctx)
	if err != nil {
		t.Fatal(err)
	}

	rows := make([]*model.AgentAbsences, options.DefaultSearchSize)
	for i := range rows {
		rows[i] = &model.AgentAbsences{Agent: model.LookupItem{ID: int64(i + 1)}}
	}

	st := storagemocks.NewMockAgentAbsenceManager(t)
	st.EXPECT().CreateAgentsAbsences(mock.Anything, search, mock.Anything).Return(rows, nil)

	out, err := NewAgentAbsence(st, nil, nil).CreateAgentsAbsences(ctx, search, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(out) != len(rows) {
		t.Errorf("create returned %d agents, want %d", len(out), len(rows))
	}
}

// The Agents page lists the agents engine gives the user, not the ones that have absences.
func TestSearchAgentsAbsencesListsEngineAgents(t *testing.T) {
	ctx, user := signedIn()
	search := &model.SearchItem{Size: 2}
	rows := []*model.AgentAbsences{{Agent: model.LookupItem{ID: 3}}, {Agent: model.LookupItem{ID: 7}}, {Agent: model.LookupItem{ID: 9}}}

	st := storagemocks.NewMockAgentAbsenceManager(t)
	st.EXPECT().SearchAgentsAbsences(mock.Anything, user, []int64{3, 7, 9}, search).Return(rows, nil)

	out, next, err := NewAgentAbsence(st, nil, newEngine(t, &fakeEngine{agents: []int64{3, 7, 9}})).SearchAgentsAbsences(ctx, user, &model.AgentSearch{}, search)
	if err != nil {
		t.Fatal(err)
	}

	if len(out) != 2 || !next {
		t.Errorf("a page of 2 returned %d agents, next %v; want 2 and a next page", len(out), next)
	}
}
