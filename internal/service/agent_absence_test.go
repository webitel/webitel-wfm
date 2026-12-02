package service

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	storagemocks "github.com/webitel/webitel-wfm/gen/go/mocks/internal_/storage"
	"github.com/webitel/webitel-wfm/internal/model"
)

func utcDate(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// A bulk write goes to storage once per agent, and only when engine gives the user every one of them.
func TestCreateAgentsAbsencesChecksEveryAgent(t *testing.T) {
	ctx, user := signedIn()
	day := utcDate(2026, 11, 2)
	ranges := []*model.AbsenceRange{{From: day, To: day, AbsenceType: model.AgentAbsenceTypeVacation}}
	days := []*model.Absence{{AbsentAt: pgtype.Date{Time: day, Valid: true}, AbsenceType: model.AgentAbsenceTypeVacation}}
	eng := newEngine(t, &fakeEngine{agents: []int64{3, 7}})

	st := storagemocks.NewMockAgentAbsenceManager(t)
	st.EXPECT().CreateAgentsAbsences(mock.Anything, user, []int64{3, 7}, days, true).Return(nil, nil, nil)

	if _, _, err := NewAgentAbsence(st, nil, eng).CreateAgentsAbsences(ctx, user, []int64{7, 3, 7}, ranges, true); err != nil {
		t.Fatalf("agents engine gives: %v", err)
	}

	if _, _, err := NewAgentAbsence(st, nil, eng).CreateAgentsAbsences(ctx, user, []int64{3, 7, 9}, ranges, true); !errors.Is(err, ErrAgentNotAllowed) || errors.ID(err) != "service.agent.access" {
		t.Errorf("an agent engine does not give: err = %v, want service.agent.access", err)
	}
}

// The ranges are counted before they are expanded, so a huge one is refused before engine or storage.
func TestCreateAgentsAbsencesRefusesMoreThanATeamMonth(t *testing.T) {
	ctx, user := signedIn()

	team := make([]int64, 201)
	for i := range team {
		team[i] = int64(i + 1)
	}

	for name, c := range map[string]struct {
		agents   []int64
		from, to time.Time
	}{
		"201 agents over 31 days":  {agents: team, from: utcDate(2026, 10, 1), to: utcDate(2026, 10, 31)},
		"one agent over a century": {agents: []int64{1}, from: utcDate(2000, 1, 1), to: utcDate(2100, 1, 1)},
	} {
		ranges := []*model.AbsenceRange{{From: c.from, To: c.to, AbsenceType: model.AgentAbsenceTypeVacation}}

		_, _, err := NewAgentAbsence(storagemocks.NewMockAgentAbsenceManager(t), nil, nil).CreateAgentsAbsences(ctx, user, c.agents, ranges, false)
		if !errors.Is(err, ErrRequestTooLarge) {
			t.Errorf("%s: err = %v, want %v", name, err, ErrRequestTooLarge)
		}
	}
}

// A range covers both of its dates, and a later range wins a day two of them share.
func TestAbsenceDays(t *testing.T) {
	days := absenceDays([]*model.AbsenceRange{
		{From: utcDate(2026, 11, 1), To: utcDate(2026, 11, 3), AbsenceType: model.AgentAbsenceTypeVacation},
		{From: utcDate(2026, 11, 3), To: utcDate(2026, 11, 3), AbsenceType: model.AgentAbsenceTypeSickDay},
	}, 4)

	got := make([]string, 0, len(days))
	for _, d := range days {
		got = append(got, d.AbsentAt.Time.Format(time.DateOnly)+" "+d.AbsenceType.String())
	}

	if want := []string{"2026-11-01 vacation", "2026-11-02 vacation", "2026-11-03 sickday"}; !slices.Equal(got, want) {
		t.Errorf("days = %v, want %v", got, want)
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
