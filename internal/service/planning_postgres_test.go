package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/webitel/webitel-wfm/config"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/storage"
)

// A draft week, Monday the 2nd to Sunday the 8th, of a Kyiv calendar working 09:00-18:00 on weekdays; the forecast
// asks for two agents each of those hours. Agents 1, 2 and 3 work 8 hours with a pause of 15 minutes, a lunch hour and
// 15 minutes again; agent 1 has a manual shift on Saturday.
const planningRunSeed = `
INSERT INTO directory.wbt_domain (dc, name) VALUES (1, 'domain');
INSERT INTO directory.wbt_user (id, dc, name) VALUES (1, 1, 'user');
INSERT INTO call_center.cc_agent (id, domain_id, user_id) VALUES (1, 1, 1), (2, 1, 1), (3, 1, 1);
CREATE FUNCTION wfm.fc_weekdays(bigint, timestamptz, timestamptz) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT h, 2 FROM generate_series($2, $3 - interval '1 hour', interval '1 hour') h
      WHERE extract(isodow FROM h AT TIME ZONE 'Europe/Kyiv') < 6 AND extract(hour FROM h AT TIME ZONE 'Europe/Kyiv') BETWEEN 9 AND 17 $$;
INSERT INTO wfm.forecast_calculation (id, domain_id, created_by, updated_by, name, procedure, args)
VALUES (1, 1, 1, 1, 'weekdays', 'wfm.fc_weekdays', '{$__timeFrom(),$__timeTo()}');
INSERT INTO call_center.cc_team (id, domain_id, name, forecast_calculation_id) VALUES (1, 1, 'team', 1);
INSERT INTO flow.calendar_timezones (id, sys_name) VALUES (1, 'Europe/Kyiv');
INSERT INTO flow.calendar (id, domain_id, name, timezone_id, accepts)
VALUES (1, 1, 'calendar', 1, (SELECT array_agg(ROW (false, d, 540, 1080, false)::flow.calendar_accept_time) FROM generate_series(0, 4) d));
INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses');
INSERT INTO call_center.cc_pause_cause (id, domain_id, name) VALUES (1, 1, 'lunch');
INSERT INTO wfm.pause_template_cause (domain_id, pause_template_id, pause_cause_id, duration) VALUES (1, 1, NULL, 15), (1, 1, 1, 60), (1, 1, NULL, 15);
INSERT INTO wfm.working_condition (id, domain_id, created_by, updated_by, name, pause_template_id, workday_hours, workdays_per_month)
VALUES (1, 1, 1, 1, 'full time', 1, 8, 22);
INSERT INTO wfm.agent_working_conditions (domain_id, updated_by, agent_id, working_condition_id) VALUES (1, 1, 1, 1), (1, 1, 2, 1), (1, 1, 3, 1);
INSERT INTO wfm.working_schedule (id, domain_id, name, state, team_id, calendar_id, start_date_at, end_date_at)
VALUES (1, 1, 'week', 1, 1, 1, '2026-11-02', '2026-11-08');
INSERT INTO wfm.working_schedule_agent (id, domain_id, working_schedule_id, agent_id) VALUES (1, 1, 1, 1), (2, 1, 1, 2), (3, 1, 1, 3);
INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, schedule_at, start_at, end_at)
VALUES (1, 1, 1, '2026-11-07', '2026-11-07 09:00+02', '2026-11-07 17:00+02');`

// The job reads the schedule and the forecast, plans and writes the planner's shifts with their pauses over the manual
// one.
func TestPlanningRunOnPostgres(t *testing.T) {
	db, conn := newDB(t, planningRunSeed)
	ctx := context.Background()
	cfg := &config.Config{Service: config.Service{NodeID: "node"}, DailyRest: 12 * time.Hour, WeeklyRest: 42 * time.Hour, Forecast: config.Forecast{Timeout: 5 * time.Second}}
	jobs := storage.NewJob(db)

	if _, err := jobs.Enqueue(ctx, &model.Job{Kind: model.JobKindPlanning, DomainID: new(int64(1)), WorkingScheduleID: new(int64(1)), CreatedBy: new(int64(1)), CreatedIP: new("10.0.0.1")}); err != nil {
		t.Fatal(err)
	}

	job, err := jobs.Claim(ctx, "node", time.Minute, []model.JobKind{model.JobKindPlanning})
	if err != nil || job == nil {
		t.Fatalf("claim: %v, %v", job, err)
	}

	pub := &fakePublisher{}

	p := NewPlanning(storage.NewPlanning(db), NewForecastCalculation(storage.NewForecastCalculation(db, db, cfg), nil), cfg, newTestAudit(t, pub))
	if err := p.Run(ctx, job); err != nil {
		t.Fatal(err)
	}

	// The result is logged as the one who started the job, from where they started it.
	if got, want := recordIDs(checkMessage(t, pub, "logger.1.working_schedules", "update")), fmt.Sprintf("1/planning/%d+", job.ID); !slices.Equal(got, []string{want}) {
		t.Errorf("records = %v, want %s", got, want)
	}

	kyiv, _ := time.LoadLocation("Europe/Kyiv")

	rows, err := conn.Query(ctx, `SELECT wsa.agent_id, aws.schedule_at, aws.start_at, aws.end_at, aws.source, aws.planning_job_id,
       array(SELECT extract(epoch FROM p.end_at - p.start_at)::bigint / 60 FROM wfm.agent_working_schedule_pause p
             WHERE p.agent_working_schedule_id = aws.id ORDER BY p.start_at),
       array(SELECT coalesce(p.pause_cause_id, 0) FROM wfm.agent_working_schedule_pause p
             WHERE p.agent_working_schedule_id = aws.id ORDER BY p.start_at)
FROM wfm.agent_working_schedule aws
         INNER JOIN wfm.working_schedule_agent wsa ON wsa.id = aws.working_schedule_agent_id`)
	if err != nil {
		t.Fatal(err)
	}

	type day struct {
		agent int64
		date  time.Time
	}

	seen := map[day]bool{}

	for rows.Next() {
		var (
			agent, job2 int64
			date        time.Time
			start, end  time.Time
			source      int16
			pauses      []int64 // minutes
			causes      []int64
		)
		if err := rows.Scan(&agent, &date, &start, &end, &source, &job2, &pauses, &causes); err != nil {
			t.Fatal(err)
		}

		start, end = start.In(kyiv), end.In(kyiv)
		if source != 2 || job2 != job.ID || end.Sub(start) != 8*time.Hour || start.Hour() < 9 || end.Hour() > 18 ||
			start.Weekday() == time.Saturday || start.Weekday() == time.Sunday || seen[day{agent, date}] ||
			!slices.Equal(pauses, []int64{15, 60, 15}) || !slices.Equal(causes, []int64{0, 1, 0}) {
			t.Errorf("shift of agent %d on %s: %s-%s, source %d, job %d, pauses %v of causes %v", agent, date.Format("01-02"), start, end, source, job2, pauses, causes)
		}

		seen[day{agent, date}] = true
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	done, err := jobs.LastOfSchedule(ctx, 1, 1)
	if err != nil {
		t.Fatal(err)
	}

	var result map[string]int
	if err := json.Unmarshal(done.Result, &result); err != nil || done.State != model.JobStateDone || result["deleted"] != 1 ||
		result["created"] != len(seen) || len(seen) < 10 {
		t.Fatalf("job %s with %s, %d shifts written", done.State, done.Result, len(seen))
	}
}
