package storage

import (
	"maps"
	"testing"

	"github.com/webitel/webitel-wfm/internal/model"
)

func TestOptionalLookupsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed+`
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses');
INSERT INTO wfm.pause_template_cause (domain_id, pause_template_id, pause_cause_id, duration) VALUES (1, 1, NULL, 10), (1, 1, 1, 20);
INSERT INTO wfm.shift_template (id, domain_id, created_by, updated_by, name, times) VALUES (1, 1, 1, 1, 'shifts', '[]');
INSERT INTO wfm.working_condition (id, domain_id, created_by, updated_by, name, pause_template_id, shift_template_id)
VALUES (1, 1, 1, 1, 'without a shift template', 1, NULL),
       (2, 1, 1, 1, 'with a shift template', 1, 1);
INSERT INTO wfm.agent_working_conditions (domain_id, updated_by, agent_id, working_condition_id, pause_template_id)
VALUES (1, 1, 1, 1, NULL),
       (1, 1, 2, 1, 1);`)
	ctx := userCtx(1, 1)

	lookup := func(l *model.LookupItem) string {
		if l == nil {
			return "none"
		}

		if l.Name == nil {
			return "no name"
		}

		return *l.Name
	}

	for id, want := range map[int64]string{1: "none", 2: "shifts"} {
		wc, err := NewWorkingCondition(db).ReadWorkingCondition(ctx, readOf(t, ctx, id))
		if err != nil {
			t.Fatal(err)
		}

		if got := lookup(wc.ShiftTemplate); got != want {
			t.Errorf("working condition %d: shift template %q, want %q", id, got, want)
		}
	}

	for agent, want := range map[int64]string{1: "none", 2: "pauses"} {
		awc, err := NewAgentWorkingConditions(db).ReadAgentWorkingConditions(ctx, readOf(t, ctx, agent))
		if err != nil {
			t.Fatal(err)
		}

		if got := lookup(awc.PauseTemplate); got != want {
			t.Errorf("agent %d: pause template %q, want %q", agent, got, want)
		}
	}

	pt, err := NewPauseTemplate(db).ReadPauseTemplate(ctx, readOf(t, ctx, 1))
	if err != nil {
		t.Fatal(err)
	}

	causes := map[int64]string{}
	for _, c := range pt.Causes {
		causes[c.Duration] = lookup(c.Cause)
	}

	if want := map[int64]string{10: "none", 20: "lunch"}; !maps.Equal(causes, want) {
		t.Errorf("pause template causes %v, want %v", causes, want)
	}
}

func TestUpdateAgentWorkingConditionsAgainOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed+`
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses');
INSERT INTO wfm.working_condition (id, domain_id, created_by, updated_by, name, pause_template_id)
VALUES (1, 1, 1, 1, 'first', 1), (2, 1, 1, 1, 'second', 1);`)
	ctx := userCtx(1, 1)

	for i, tc := range []struct {
		in   *model.AgentWorkingConditions
		want string
	}{
		{&model.AgentWorkingConditions{WorkingCondition: model.LookupItem{ID: 1}}, "first, none"},
		{&model.AgentWorkingConditions{WorkingCondition: model.LookupItem{ID: 2}, PauseTemplate: &model.LookupItem{ID: 1}}, "second, pauses"},
		{&model.AgentWorkingConditions{WorkingCondition: model.LookupItem{ID: 1}}, "first, none"},
	} {
		awc, err := NewAgentWorkingConditions(db).UpdateAgentWorkingConditions(ctx, readOf(t, ctx, 1), tc.in)
		if err != nil {
			t.Fatalf("save %d: %v", i+1, err)
		}

		got := *awc.WorkingCondition.Name + ", none"
		if awc.PauseTemplate != nil {
			got = *awc.WorkingCondition.Name + ", " + *awc.PauseTemplate.Name
		}

		if got != tc.want {
			t.Errorf("save %d: %s, want %s", i+1, got, tc.want)
		}
	}
}

// A workday of hundredths of an hour reads back as written and takes a pause as long as itself.
func TestWorkingConditionWorkdayHoursOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed+`
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses');`)
	ctx := userCtx(1, 1)

	hours, pause := 6.75, int32(405)

	wc, err := NewWorkingCondition(db).CreateWorkingCondition(ctx, &model.SignedInUser{ID: 1, DomainID: 1}, &model.WorkingCondition{
		Name: "part time", WorkdayHours: &hours, PauseDuration: &pause, PauseTemplate: model.LookupItem{ID: 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	if wc.WorkdayHours == nil || *wc.WorkdayHours != hours {
		t.Errorf("workday hours %v, want %v", wc.WorkdayHours, hours)
	}
}
