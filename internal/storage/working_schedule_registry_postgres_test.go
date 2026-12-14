package storage

import (
	"context"
	"slices"
	"testing"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
)

func TestSearchWorkingSchedulesSortsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	cases := []struct {
		sort string
		want []int64
	}{
		{sort: "", want: []int64{1, 2, 3, 4}},
		{sort: "+state", want: []int64{2, 1, 3, 4}},
		{sort: "-state", want: []int64{4, 3, 1, 2}},
		{sort: "+name", want: []int64{2, 4, 1, 3}},
		{sort: "-name", want: []int64{3, 1, 4, 2}},
	}

	for _, c := range cases {
		t.Run(c.sort, func(t *testing.T) {
			search, err := options.NewSearch(ctx, options.WithOrder(c.sort))
			if err != nil {
				t.Fatal(err)
			}

			items, err := s.SearchWorkingSchedule(ctx, search, nil, nil)
			if err != nil {
				t.Fatal(err)
			}

			got := make([]int64, 0, len(items))
			for _, item := range items {
				got = append(got, item.ID)
			}

			if !slices.Equal(got, c.want) {
				t.Errorf("order %v, want %v", got, c.want)
			}
		})
	}
}

// Schedule 3 moves to a second team; the filters combine with each other and with the name search.
func TestSearchWorkingSchedulesFiltersOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed+`
INSERT INTO call_center.cc_team (id, domain_id, name) VALUES (3, 1, 'second');
UPDATE wfm.working_schedule SET team_id = 3 WHERE id = 3;`)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	draft, archived := model.WorkingScheduleStateDraft, model.WorkingScheduleStateArchived

	for name, c := range map[string]struct {
		q      string
		teams  []int64
		states []model.WorkingScheduleState
		want   []int64
	}{
		"no filters":            {want: []int64{1, 2, 3, 4}},
		"a team":                {teams: []int64{1}, want: []int64{1, 2, 4}},
		"teams":                 {teams: []int64{1, 3}, want: []int64{1, 2, 3, 4}},
		"a state":               {states: []model.WorkingScheduleState{draft}, want: []int64{1, 3}},
		"a team and states":     {teams: []int64{1}, states: []model.WorkingScheduleState{draft, archived}, want: []int64{1, 4}},
		"a team and the search": {q: "*draft*", teams: []int64{1}, want: []int64{1}},
		"nothing matches":       {teams: []int64{3}, states: []model.WorkingScheduleState{archived}},
	} {
		t.Run(name, func(t *testing.T) {
			search, err := options.NewSearch(ctx, options.WithSearch(c.q))
			if err != nil {
				t.Fatal(err)
			}

			items, err := s.SearchWorkingSchedule(ctx, search, c.teams, c.states)
			if err != nil {
				t.Fatal(err)
			}

			var got []int64
			for _, item := range items {
				got = append(got, item.ID)
			}

			if !slices.Equal(got, c.want) {
				t.Errorf("schedules %v, want %v", got, c.want)
			}
		})
	}
}

func TestSearchWorkingSchedulesRefusesOtherSortsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	for _, sort := range []string{"+id", "-created_at", "name; SELECT 1", "+(SELECT pg_sleep(1))", "-state DESC, id"} {
		t.Run(sort, func(t *testing.T) {
			search, err := options.NewSearch(ctx, options.WithOrder(sort))
			if err != nil {
				t.Fatal(err)
			}

			if _, err := s.SearchWorkingSchedule(ctx, search, nil, nil); !errors.Is(err, ErrWorkingScheduleSort) {
				t.Errorf("err = %v, want %v", err, ErrWorkingScheduleSort)
			}
		})
	}
}

func TestWorkingScheduleCountsItsAgentsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}
	counts := map[int64]int64{1: 3, 2: 1, 3: 2, 4: 1}

	cases := []struct {
		mask  []string
		count bool
	}{
		{mask: nil, count: true},
		{mask: []string{"id", "total_agents"}, count: true},
		{mask: []string{"id", "name"}},
		{mask: []string{"id", "agents"}},
	}

	for _, c := range cases {
		mask := c.mask

		search, err := options.NewSearch(ctx, options.WithFields(mask))
		if err != nil {
			t.Fatal(err)
		}

		items, err := s.SearchWorkingSchedule(ctx, search, nil, nil)
		if err != nil {
			t.Fatalf("%v: %v", mask, err)
		}

		if len(items) != len(counts) {
			t.Fatalf("%v: %d schedules, want %d", mask, len(items), len(counts))
		}

		for _, item := range items {
			want := int64(0)
			if c.count {
				want = counts[item.ID]
			}

			if got := item.MarshalProto().GetTotalAgents(); got != want {
				t.Errorf("%v: schedule %d has %d agents, want %d", mask, item.ID, got, want)
			}
		}
	}

	read, err := options.NewRead(ctx, options.WithID(3), options.WithFields([]string{"name", "total_agents"}))
	if err != nil {
		t.Fatal(err)
	}

	item, err := s.ReadWorkingSchedule(ctx, read)
	if err != nil {
		t.Fatal(err)
	}

	if item.TotalAgents != 2 {
		t.Errorf("read: %d agents, want 2", item.TotalAgents)
	}
}

func TestRemoveAgentTakesTheirShiftsOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, shiftSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	count := func(sql string) int {
		t.Helper()

		var n int
		if err := conn.QueryRow(context.Background(), sql).Scan(&n); err != nil {
			t.Fatal(err)
		}

		return n
	}

	other, err := options.NewRead(userCtx(2, 2), options.WithID(2))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.UpdateWorkingScheduleRemoveAgents(userCtx(2, 2), other, []int64{1}); !errors.Is(err, dbsql.ErrNoRows) {
		t.Fatalf("another domain: %v, want %v", err, dbsql.ErrNoRows)
	}

	if n := count("SELECT count(*) FROM wfm.working_schedule_agent WHERE working_schedule_id = 2 AND agent_id = 1"); n != 1 {
		t.Fatalf("another domain removed the agent")
	}

	read, err := options.NewRead(ctx, options.WithID(2))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.UpdateWorkingScheduleRemoveAgents(ctx, read, []int64{1}); err != nil {
		t.Fatal(err)
	}

	checks := map[string]int{
		"SELECT count(*) FROM wfm.working_schedule_agent WHERE working_schedule_id = 2 AND agent_id = 1": 0,
		"SELECT count(*) FROM wfm.agent_working_schedule WHERE working_schedule_agent_id = 3":            0,
		"SELECT count(*) FROM wfm.agent_working_schedule WHERE working_schedule_agent_id = 4":            1,
		"SELECT count(*) FROM wfm.working_schedule_agent WHERE agent_id = 1":                             3,
		"SELECT count(*) FROM wfm.agent_absence":                                                         2,
	}

	for sql, want := range checks {
		if n := count(sql); n != want {
			t.Errorf("%s = %d, want %d", sql, n, want)
		}
	}

	if err := s.UpdateWorkingScheduleRemoveAgents(ctx, readOf(t, ctx, 3), []int64{1, 3}); err != nil {
		t.Fatal(err)
	}

	if n := count("SELECT count(*) FROM wfm.working_schedule_agent WHERE working_schedule_id = 3"); n != 0 {
		t.Errorf("schedule 3 keeps %d agents, want none", n)
	}
}
