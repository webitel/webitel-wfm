package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
)

// Agent 1 works 7.5 hours on a 08:00-16:00 template, pauses by its working condition's template and has a manual
// shift on the 20th in schedule 1; agent 2 has a pause template of their own and is absent on the two days after the
// period. The team plans by forecast calculation 7.
const planningSeed = planSeed + `
INSERT INTO wfm.shift_template (id, domain_id, created_by, updated_by, name, times)
VALUES (1, 1, 1, 1, 'day', '[{"start": 480, "end": 960}]');
INSERT INTO wfm.working_condition (id, domain_id, created_by, updated_by, name, pause_template_id, shift_template_id, workday_hours, workdays_per_month)
VALUES (2, 1, 1, 1, 'day', 1, 1, 7.5, 20);
UPDATE wfm.agent_working_conditions SET working_condition_id = 2 WHERE agent_id = 1;
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (2, 1, 1, 1, 'own');
INSERT INTO wfm.pause_template_cause (domain_id, pause_template_id, pause_cause_id, duration) VALUES (1, 1, NULL, 0), (1, 1, NULL, 15), (1, 1, 1, 60), (1, 1, NULL, 10), (1, 2, NULL, 30);
UPDATE wfm.agent_working_conditions SET pause_template_id = 2 WHERE agent_id = 2;
UPDATE call_center.cc_team SET forecast_calculation_id = 7 WHERE id = 1;
INSERT INTO wfm.agent_absence (domain_id, created_by, updated_by, absent_at, agent_id, absence_type_id)
VALUES (1, 1, 1, '2026-12-01', 2, 1), (1, 1, 1, '2026-12-02', 2, 1);
INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, schedule_at, start_at, end_at)
VALUES (1, 1, 1, '2026-11-20', '2026-11-20 09:00+02', '2026-11-20 17:00+02');`

// The deactivated agent 5 is left out; agent 1 is busy with the active schedule's shifts only, agent 2 is absent in the
// period and on the day after it, which a last night runs into.
func TestPlanningInputOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, planningSeed)

	in, err := NewPlanning(db).PlanningInput(context.Background(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	if in.Team != 1 || in.Forecast != 7 || !in.Start.Equal(day(1).AddDate(0, -1, 0)) || !in.End.Equal(day(30)) || in.Calendar.TimeZone != "Europe/Kyiv" {
		t.Errorf("schedule %+v", in)
	}

	got := make([]string, 0, len(in.Agents))
	for _, a := range in.Agents {
		var busy []string
		for _, b := range a.Busy {
			busy = append(busy, b.Date.Time.Format("01-02")+" "+b.Start.UTC().Format("15:04"))
		}

		var absent []string
		for _, d := range a.Absences {
			absent = append(absent, d.Format("01-02"))
		}

		var pauses []string
		for _, p := range a.Pauses {
			pauses = append(pauses, fmt.Sprintf("%d/%v", p.Duration, deref(p.Cause.SafeID())))
		}

		got = append(got, fmt.Sprintf("%d %v %v %v pauses %v busy %v absent %v", a.ID, deref(a.WorkdayHours), deref(a.WorkdaysPerMonth), a.Template, pauses, busy, absent))
	}

	want := []string{
		"1 7.5 20 [{480 960}] pauses [15/<nil> 60/1 10/<nil>] busy [11-10 07:00 11-15 20:00] absent []",
		"2 <nil> <nil> [] pauses [30/<nil>] busy [] absent [11-11 12-01]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("agents\n got %q\nwant %q", got, want)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}

	return *p
}

// scheduleShifts is schedule 1's shifts as "agent date source job".
func scheduleShifts(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()

	rows, err := conn.Query(context.Background(), `SELECT wsa.agent_id, aws.schedule_at, aws.source, aws.planning_job_id
FROM wfm.agent_working_schedule aws
         INNER JOIN wfm.working_schedule_agent wsa ON wsa.id = aws.working_schedule_agent_id
WHERE wsa.working_schedule_id = 1
ORDER BY aws.schedule_at`)
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for rows.Next() {
		var (
			agent  int64
			date   time.Time
			source int16
			job    *int64
		)
		if err := rows.Scan(&agent, &date, &source, &job); err != nil {
			t.Fatal(err)
		}

		out = append(out, fmt.Sprintf("%d %s %d %v", agent, date.Format("01-02"), source, deref(job)))
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return out
}

func scheduleVer(t *testing.T, conn *pgx.Conn) int {
	t.Helper()

	var ver int
	if err := conn.QueryRow(context.Background(), "SELECT ver FROM wfm.working_schedule WHERE id = 1").Scan(&ver); err != nil {
		t.Fatal(err)
	}

	return ver
}

// The planner's shifts replace the schedule's under the job's lease only: another owner or a canceled job writes
// nothing, and the owner's write completes the job with what it deleted and created.
func TestWritePlanningOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, planningSeed)
	ctx := context.Background()
	p, jobs := NewPlanning(db), NewJob(db)
	user := &model.SignedInUser{ID: 1, DomainID: 1}
	shifts := []*model.Shift{shiftAt(t, 2, "2026-11-12 09:00+02", "2026-11-12 17:00+02")}

	enqueue(t, jobs, planningJob(1, 1))
	job := claim(t, jobs, "a", time.Minute)
	manual := []string{"1 11-20 1 <nil>"}

	if err := p.WritePlanning(ctx, "b", job, user, shifts); !errors.Is(err, ErrJobLeaseLost) {
		t.Fatalf("another owner: %v, want %v", err, ErrJobLeaseLost)
	}

	if got := scheduleShifts(t, conn); !slices.Equal(got, manual) || scheduleVer(t, conn) != 1 {
		t.Fatalf("another owner wrote: %v, ver %d", got, scheduleVer(t, conn))
	}

	if err := p.WritePlanning(ctx, "a", job, user, shifts); err != nil {
		t.Fatal(err)
	}

	planned := []string{fmt.Sprintf("2 11-12 2 %d", job.ID)}
	if got := scheduleShifts(t, conn); !slices.Equal(got, planned) || scheduleVer(t, conn) != 2 {
		t.Fatalf("written: %v, ver %d; want %v, ver 2", got, scheduleVer(t, conn), planned)
	}

	done := jobByID(t, conn, job.ID)

	var result map[string]int
	if err := json.Unmarshal(done.Result, &result); err != nil || done.State != model.JobStateDone ||
		!maps.Equal(result, map[string]int{"deleted": 1, "created": 1}) {
		t.Fatalf("job %s with %s, %v", done.State, done.Result, err)
	}

	enqueue(t, jobs, planningJob(1, 1))
	canceled := claim(t, jobs, "a", time.Minute)

	if err := jobs.CancelOfSchedule(ctx, 1, 1, model.JobKindPlanning); err != nil {
		t.Fatal(err)
	}

	if err := p.WritePlanning(ctx, "a", canceled, user, nil); !errors.Is(err, ErrJobLeaseLost) {
		t.Fatalf("canceled: %v, want %v", err, ErrJobLeaseLost)
	}

	if got := scheduleShifts(t, conn); !slices.Equal(got, planned) || scheduleVer(t, conn) != 2 {
		t.Fatalf("a canceled job wrote: %v, ver %d", got, scheduleVer(t, conn))
	}
}

// A cancel that comes once the write has begun waits for it and finds the job done.
func TestCancelDuringWritePlanningOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, planningSeed)
	ctx := context.Background()
	p, jobs := NewPlanning(db), NewJob(db)
	user := &model.SignedInUser{ID: 1, DomainID: 1}
	shifts := []*model.Shift{shiftAt(t, 2, "2026-11-12 09:00+02", "2026-11-12 17:00+02")}

	enqueue(t, jobs, planningJob(1, 1))
	job := claim(t, jobs, "a", time.Minute)

	locked, release, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)

	go func() {
		held <- db.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
			err := tx.Lock(ctx, dbsql.OperatorLock(2))

			close(locked)

			if err != nil {
				return err
			}

			<-release

			return nil
		})
	}()

	<-locked

	written, canceled := make(chan error, 1), make(chan error, 1)

	go func() { written <- p.WritePlanning(ctx, "a", job, user, shifts) }()

	if !waitForLockWait(t, ctx, db, 1) {
		t.Error("the write does not wait for the agent")
	}

	go func() { canceled <- jobs.CancelOfSchedule(ctx, 1, 1, model.JobKindPlanning) }()

	if !waitForLockWait(t, ctx, db, 2) {
		t.Error("the cancel does not wait for the write")
	}

	close(release)

	if err := <-held; err != nil {
		t.Fatal(err)
	}

	if err := <-written; err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := <-canceled; !errors.Is(err, ErrJobFinished) {
		t.Errorf("cancel: %v, want %v", err, ErrJobFinished)
	}

	if state := jobByID(t, conn, job.ID).State; state != model.JobStateDone {
		t.Errorf("job %s, want done", state)
	}
}

// A rule broken by data the planner read differently is a change to plan again; any other is the planner's defect.
func TestWritePlanningRefusalsOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, planningSeed)
	ctx := context.Background()
	p, jobs := NewPlanning(db), NewJob(db)
	user := &model.SignedInUser{ID: 1, DomainID: 1}

	enqueue(t, jobs, planningJob(1, 1))
	job := claim(t, jobs, "a", time.Minute)
	shift := func(agent int64, day string) *model.Shift {
		return shiftAt(t, agent, "2026-"+day+" 09:00+02", "2026-"+day+" 17:00+02")
	}

	for name, c := range map[string]struct {
		shifts []*model.Shift
		want   error
	}{
		"an absence since":               {[]*model.Shift{shift(2, "11-11")}, ErrPlanningDataChanged},
		"a date another active one took": {[]*model.Shift{shift(1, "11-10")}, ErrPlanningDataChanged},
		"a deactivated agent":            {[]*model.Shift{shift(5, "11-12")}, ErrPlanningDataChanged},
		"outside the schedule":           {[]*model.Shift{shift(1, "12-05")}, ErrShiftsRefused},
		"a change and a defect":          {[]*model.Shift{shift(2, "11-11"), shift(2, "12-05")}, ErrShiftsRefused},
	} {
		t.Run(name, func(t *testing.T) {
			err := p.WritePlanning(ctx, "a", job, user, c.shifts)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}

	if got := scheduleShifts(t, conn); !slices.Equal(got, []string{"1 11-20 1 <nil>"}) || jobByID(t, conn, job.ID).State != model.JobStateRunning {
		t.Fatalf("a refused write changed the schedule: %v", got)
	}
}
