package storage

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/server/grpccontext"
	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
)

// Agents 1, 2 and 3 have working conditions, agent 5 has none; schedule 6 is a draft without agents.
const planSeed = shiftSeed + `
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses');
INSERT INTO wfm.working_condition (id, domain_id, created_by, updated_by, name, pause_template_id) VALUES (1, 1, 1, 1, 'conditions', 1);
INSERT INTO wfm.agent_working_conditions (domain_id, updated_by, agent_id, working_condition_id) VALUES (1, 1, 1, 1), (1, 1, 2, 1), (1, 1, 3, 1);
INSERT INTO wfm.working_schedule (id, domain_id, name, state, team_id, calendar_id, start_date_at, end_date_at)
VALUES (6, 1, 'no agents', 1, 1, 1, '2026-11-01', '2026-11-30');`

func TestPlanWorkingScheduleRefusalsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, planSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	for name, c := range map[string]struct {
		id   int64
		ver  int32
		want error
	}{
		"active":                      {2, 1, ErrWorkingSchedulePlanActive},
		"archived":                    {4, 1, ErrWorkingScheduleArchived},
		"another domain's":            {5, 1, dbsql.ErrNoRows},
		"changed since the read":      {3, 2, ErrWorkingScheduleVersionConflict},
		"no agents":                   {6, 1, ErrWorkingScheduleNoAgents},
		"an agent without conditions": {1, 1, ErrWorkingScheduleNoWorkingConditions},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.PlanWorkingSchedule(ctx, readOf(t, ctx, c.id), c.ver)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}

			var got []string
			for _, v := range model.ViolationsOf(err) {
				got = append(got, fmt.Sprintf("%d %s", v.AgentID, v.Reason))
			}

			if want := []string{"5 storage.working_schedule.no_working_conditions"}; c.id == 1 && !slices.Equal(got, want) {
				t.Errorf("violations %v, want %v", got, want)
			}
		})
	}
}

// While planning, every write to the schedule refuses and a second Plan says it is already planning; Cancel
// makes the schedule writable again, and a second Cancel finds nothing to cancel.
func TestPlanAndCancelWorkingScheduleOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, planSeed)
	user := &model.SignedInUser{ID: 1, DomainID: 1, IP: "10.0.0.1"}
	ctx := grpccontext.SetUser(context.Background(), user)
	s := &WorkingSchedule{db: db}
	shifts := &AgentWorkingSchedule{db: db}

	job, err := s.PlanWorkingSchedule(ctx, readOf(t, ctx, 3), 1)
	if err != nil {
		t.Fatal(err)
	}

	// The job's records in the change log carry the address it was started from.
	var ip string
	if err := conn.QueryRow(context.Background(), "SELECT created_ip FROM wfm.job WHERE id = $1", job.ID).Scan(&ip); err != nil || ip != user.IP {
		t.Errorf("job started from %q, %v; want %s", ip, err, user.IP)
	}

	if job.State != model.JobStateQueued || job.CreatedBy == nil || job.CreatedBy.ID != 1 || job.CreatedBy.Name == nil || *job.CreatedBy.Name != "user" || job.FinishedAt != nil {
		t.Errorf("job %+v, want queued by user 1", job)
	}

	if _, err := s.PlanWorkingSchedule(ctx, readOf(t, ctx, 3), 1); !errors.Is(err, ErrJobActive) {
		t.Errorf("second plan: %v, want %v", err, ErrJobActive)
	}

	for name, write := range map[string]func() error{
		"header": func() error {
			_, err := s.UpdateWorkingScheduleBlockOutsideActivity(ctx, readOf(t, ctx, 3), 1, true)

			return err
		},
		"state": func() error {
			_, _, err := s.UpdateWorkingScheduleState(ctx, readOf(t, ctx, 3), 1, model.WorkingScheduleStatePending, nil)

			return err
		},
		"agents": func() error {
			return s.UpdateWorkingScheduleRemoveAgents(ctx, readOf(t, ctx, 3), []int64{3})
		},
		"shifts": func() error {
			_, err := shifts.CreateShifts(ctx, user, 3, []*model.Shift{shiftAt(t, 3, "2026-11-02 09:00+02", "2026-11-02 17:00+02")})

			return err
		},
		"delete": func() error {
			_, err := s.DeleteWorkingSchedule(ctx, readOf(t, ctx, 3))

			return err
		},
	} {
		if err := write(); !errors.Is(err, ErrWorkingSchedulePlanning) {
			t.Errorf("%s while planning: %v, want %v", name, err, ErrWorkingSchedulePlanning)
		}
	}

	if _, err := s.UpdateWorkingScheduleBlockOutsideActivity(ctx, readOf(t, ctx, 1), 1, true); err != nil {
		t.Errorf("another schedule while planning: %v", err)
	}

	ws, err := s.ReadWorkingSchedule(ctx, readOf(t, ctx, 3))
	if err != nil {
		t.Fatal(err)
	}

	if ws.LastPlanning == nil || ws.LastPlanning.ID != job.ID || ws.LastPlanning.State != model.JobStateQueued || !ws.HasShifts {
		t.Errorf("read while planning: %+v, has shifts %t; want job %d queued and shifts", ws.LastPlanning, ws.HasShifts, job.ID)
	}

	canceled, err := s.CancelWorkingSchedulePlanning(ctx, readOf(t, ctx, 3))
	if err != nil {
		t.Fatal(err)
	}

	if canceled.ID != job.ID || canceled.State != model.JobStateCanceled || canceled.FinishedAt == nil {
		t.Errorf("canceled %+v, want job %d canceled", canceled, job.ID)
	}

	if _, err := s.CancelWorkingSchedulePlanning(ctx, readOf(t, ctx, 3)); !errors.Is(err, ErrJobFinished) {
		t.Errorf("second cancel: %v, want %v", err, ErrJobFinished)
	}

	if _, err := s.UpdateWorkingScheduleBlockOutsideActivity(ctx, readOf(t, ctx, 3), 1, true); err != nil {
		t.Errorf("write after cancel: %v", err)
	}

	again, err := s.PlanWorkingSchedule(ctx, readOf(t, ctx, 3), 2)
	if err != nil || again.ID == job.ID {
		t.Errorf("plan after cancel: %+v, %v; want a new job", again, err)
	}

	never, err := s.ReadWorkingSchedule(ctx, readOf(t, ctx, 6))
	if err != nil {
		t.Fatal(err)
	}

	if never.LastPlanning != nil || never.HasShifts {
		t.Errorf("never planned: %+v, has shifts %t", never.LastPlanning, never.HasShifts)
	}
}

// A shift write that waited on Plan's lock refuses once Plan commits: the snapshot it locked with did not have the job.
func TestPlanRefusesAWriteThatWaitedOnItOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, planSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}
	shift := []*model.Shift{shiftAt(t, 3, "2026-11-02 09:00+02", "2026-11-02 17:00+02")}

	plan, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = plan.Rollback(ctx) })

	if _, err := plan.Exec(ctx, "SELECT 1 FROM wfm.working_schedule WHERE id = 3 FOR UPDATE"); err != nil {
		t.Fatal(err)
	}

	if _, err := plan.Exec(ctx, "INSERT INTO wfm.job (kind, domain_id, working_schedule_id, created_by) VALUES ('planning', 1, 3, 1)"); err != nil {
		t.Fatal(err)
	}

	written := make(chan error, 1)

	go func() {
		_, err := NewAgentWorkingSchedule(db).CreateShifts(ctx, user, 3, shift)
		written <- err
	}()

	if !waitForLockWait(t, ctx, db, 1) {
		t.Fatal("the shift write does not wait for Plan")
	}

	if err := plan.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-written; !errors.Is(err, ErrWorkingSchedulePlanning) {
		t.Errorf("write after Plan committed: %v, want %v", err, ErrWorkingSchedulePlanning)
	}
}
