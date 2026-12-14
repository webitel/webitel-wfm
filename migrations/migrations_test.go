package migrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"

	"github.com/webitel/webitel-wfm/migrations/migrationstest"
)

// scheduleVer is the migration before the shift model.
const scheduleVer = 20261102120000

// One agent in one schedule.
const seed = `
INSERT INTO directory.wbt_domain (dc, name) VALUES (1, 'domain');
INSERT INTO directory.wbt_user (id, dc, name) VALUES (1, 1, 'user');
INSERT INTO call_center.cc_agent (id, domain_id, user_id) VALUES (1, 1, 1);
INSERT INTO call_center.cc_team (id, domain_id, name) VALUES (1, 1, 'team');
INSERT INTO call_center.cc_skill (id, domain_id, name) VALUES (1, 1, 'skill');
INSERT INTO flow.calendar_timezones (id, sys_name) VALUES (1, 'Europe/Kyiv');
INSERT INTO flow.calendar (id, domain_id, name, timezone_id) VALUES (1, 1, 'calendar', 1);
INSERT INTO wfm.working_schedule (id, domain_id, name, team_id, calendar_id, start_date_at, end_date_at)
VALUES (1, 1, 'schedule', 1, 1, '2026-11-01', '2026-11-30');
INSERT INTO wfm.working_schedule_agent (domain_id, working_schedule_id, agent_id) VALUES (1, 1, 1);`

func newDB(t *testing.T) (*sql.DB, *goose.Provider) {
	t.Helper()

	_, db, p := migrationstest.New(t, Embed)

	return db, p
}

// commit runs the statements in one transaction and commits it.
func commit(ctx context.Context, db *sql.DB, stmts ...string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	for _, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			_ = tx.Rollback()

			return err
		}
	}

	return tx.Commit()
}

// refusedBy names the constraint that refused err, or its SQLSTATE when the
// error names none; it is empty when err is nil.
func refusedBy(t *testing.T, err error) string {
	t.Helper()

	if err == nil {
		return ""
	}

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("not a database refusal: %v", err)
	}

	if pgErr.ConstraintName != "" {
		return pgErr.ConstraintName
	}

	return pgErr.Code
}

// shift writes the shift with the UTC day of its start as the working date: the
// writer computes the real one, the table only stores it.
func shift(id int, start, end string) string {
	return fmt.Sprintf(`INSERT INTO wfm.agent_working_schedule (id, domain_id, created_by, working_schedule_agent_id, schedule_at, start_at, end_at)
VALUES (%d, 1, 1, 1, '%s', '%s', '%s')`, id, start[:10], start, end)
}

func pause(start, end string) string {
	return fmt.Sprintf(`INSERT INTO wfm.agent_working_schedule_pause (domain_id, agent_working_schedule_id, start_at, end_at)
VALUES (1, 1, '%s', '%s')`, start, end)
}

func TestMigrationsGoDownAndUpAgain(t *testing.T) {
	_, p := newDB(t)
	ctx := context.Background()

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	// Down to the last migration of the old model first: going down to 0 drops the
	// whole wfm schema and would hide anything the newer downs leave behind.
	if _, err := p.DownTo(ctx, scheduleVer); err != nil {
		t.Fatalf("down to %d: %v", scheduleVer, err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up from %d: %v", scheduleVer, err)
	}

	if _, err := p.DownTo(ctx, 0); err != nil {
		t.Fatalf("down: %v", err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A database that still has shifts in minutes keeps them: the shift model
// migration fails and leaves the schema as it was.
func TestShiftModelRefusesShiftsInMinutes(t *testing.T) {
	db, p := newDB(t)
	ctx := context.Background()

	if _, err := p.UpTo(ctx, scheduleVer); err != nil {
		t.Fatalf("up to %d: %v", scheduleVer, err)
	}

	old := `INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, schedule_at, start_min, end_min)
VALUES (1, 1, 1, '2026-11-02', 540, 1080)`
	if err := commit(ctx, db, seed, old); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := p.Up(ctx); err == nil {
		t.Fatal("migrated a table that has shifts in minutes")
	}

	if v, err := p.GetDBVersion(ctx); err != nil || v != scheduleVer {
		t.Fatalf("version = %d (%v), want %d", v, err, scheduleVer)
	}

	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(start_min) FROM wfm.agent_working_schedule").Scan(&n); err != nil || n != 1 {
		t.Fatalf("shifts in minutes = %d (%v), want 1", n, err)
	}
}

func TestShiftModel(t *testing.T) {
	db, p := newDB(t)
	ctx := context.Background()

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	if err := commit(ctx, db, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	clean := func(t *testing.T) {
		t.Helper()

		t.Cleanup(func() {
			if err := commit(ctx, db, "DELETE FROM wfm.agent_working_schedule"); err != nil {
				t.Errorf("clean up: %v", err)
			}
		})
	}

	day := shift(1, "2026-11-02 08:00Z", "2026-11-02 16:00Z")
	lunch := pause("2026-11-02 12:00Z", "2026-11-02 13:00Z")
	skill := "INSERT INTO wfm.agent_working_schedule_skill (domain_id, agent_working_schedule_id, skill_id) VALUES (1, 1, 1)"

	cases := []struct {
		name  string
		given []string // committed before stmts
		stmts []string
		want  string // the constraint that refuses the transaction, empty when it commits
	}{
		{
			name:  "a shift of 24 hours",
			stmts: []string{shift(1, "2026-11-02 08:00Z", "2026-11-03 08:00Z")},
		},
		{
			name:  "a shift over 24 hours",
			stmts: []string{shift(1, "2026-11-02 08:00Z", "2026-11-03 08:00:01Z")},
			want:  "agent_working_schedule_duration_check",
		},
		{
			name:  "a shift that ends as it starts",
			stmts: []string{shift(1, "2026-11-02 08:00Z", "2026-11-02 08:00Z")},
			want:  "agent_working_schedule_duration_check",
		},
		{
			name:  "two shifts of one date, back to back",
			stmts: []string{shift(1, "2026-11-02 07:00Z", "2026-11-02 11:00Z"), shift(2, "2026-11-02 11:00Z", "2026-11-02 15:00Z")},
		},
		{
			name: "a shift without a working date",
			stmts: []string{`INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, start_at, end_at)
VALUES (1, 1, 1, '2026-11-02 08:00Z', '2026-11-02 16:00Z')`},
			want: pgerrcode.NotNullViolation,
		},
		{
			name:  "a pause up to the end of its shift",
			stmts: []string{day, pause("2026-11-02 15:00Z", "2026-11-02 16:00Z")},
		},
		{
			name:  "a pause before its shift starts",
			stmts: []string{day, pause("2026-11-02 07:30Z", "2026-11-02 08:30Z")},
			want:  "agent_working_schedule_pause_inside",
		},
		{
			name:  "a pause that ends as it starts",
			stmts: []string{day, pause("2026-11-02 12:00Z", "2026-11-02 12:00Z")},
			want:  "agent_working_schedule_pause_duration_check",
		},
		{
			name:  "a shift cut short of its pause",
			given: []string{day, lunch},
			stmts: []string{"UPDATE wfm.agent_working_schedule SET end_at = '2026-11-02 12:30Z'"},
			want:  "agent_working_schedule_pause_inside",
		},
		{
			name:  "a shift moved away from its pause, then the pause after it",
			given: []string{day, lunch},
			stmts: []string{
				"UPDATE wfm.agent_working_schedule SET start_at = '2026-11-02 18:00Z', end_at = '2026-11-03 02:00Z'",
				"UPDATE wfm.agent_working_schedule_pause SET start_at = '2026-11-02 20:00Z', end_at = '2026-11-02 21:00Z'",
			},
		},
		{
			name:  "a skill without a capacity",
			stmts: []string{day, skill},
		},
		{
			name:  "a skill twice in one shift",
			stmts: []string{day, skill, skill},
			want:  "agent_working_schedule_skill_shift_skill_udx",
		},
		{
			name:  "an agent twice in one schedule",
			stmts: []string{"INSERT INTO wfm.working_schedule_agent (domain_id, working_schedule_id, agent_id) VALUES (1, 1, 1)"},
			want:  "working_schedule_agent_schedule_agent_udx",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean(t)

			if err := commit(ctx, db, tc.given...); err != nil {
				t.Fatalf("given: %v", err)
			}

			if got := refusedBy(t, commit(ctx, db, tc.stmts...)); got != tc.want {
				t.Errorf("refused by %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("a new shift is version 1, written by hand", func(t *testing.T) {
		clean(t)

		if err := commit(ctx, db, day); err != nil {
			t.Fatal(err)
		}

		var ver, source int
		if err := db.QueryRowContext(ctx, "SELECT ver, source FROM wfm.agent_working_schedule").Scan(&ver, &source); err != nil {
			t.Fatal(err)
		}

		if ver != 1 || source != 1 {
			t.Errorf("ver %d, source %d, want 1 and 1 (manual)", ver, source)
		}
	})

	// Pauses and skills are read, checked and deleted by their shift.
	t.Run("pauses and skills are indexed by their shift", func(t *testing.T) {
		for _, table := range []string{"wfm.agent_working_schedule_pause", "wfm.agent_working_schedule_skill"} {
			var ok bool

			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT
               FROM pg_index i
                        JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = i.indkey[0]
               WHERE i.indrelid = $1::REGCLASS
                 AND a.attname = 'agent_working_schedule_id')`, table).Scan(&ok)
			if err != nil {
				t.Fatal(err)
			}

			if !ok {
				t.Errorf("%s has no index that starts with agent_working_schedule_id", table)
			}
		}
	})
}

// An agent saved twice in one schedule, which the code allowed until now, is
// kept once, as its oldest row.
func TestShiftModelDropsDuplicateAgents(t *testing.T) {
	db, p := newDB(t)
	ctx := context.Background()

	if _, err := p.UpTo(ctx, scheduleVer); err != nil {
		t.Fatalf("up to %d: %v", scheduleVer, err)
	}

	again := "INSERT INTO wfm.working_schedule_agent (domain_id, working_schedule_id, agent_id) VALUES (1, 1, 1)"
	if err := commit(ctx, db, seed, again); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	var n, id int
	if err := db.QueryRowContext(ctx, "SELECT count(*), min(id) FROM wfm.working_schedule_agent").Scan(&n, &id); err != nil {
		t.Fatal(err)
	}

	if n != 1 || id != 1 {
		t.Errorf("rows = %d, first id = %d; want the agent once, as row 1", n, id)
	}
}

// Vacation, sick leaves and days off may take the whole year between them, and a pause no more than the workday.
func TestWorkingConditionChecks(t *testing.T) {
	db, p := newDB(t)
	ctx := context.Background()

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	if err := commit(ctx, db, seed, "INSERT INTO wfm.pause_template (id, domain_id, created_by, updated_by, name) VALUES (1, 1, 1, 1, 'pauses')"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	for values, want := range map[string]string{
		"200, 100, 65, null, null":   "",
		"200, 100, 66, null, null":   "working_condition_non_working_days_check",
		"null, null, null, 1, 60":    "",
		"null, null, null, 1, 61":    "working_condition_working_hours_check",
		"null, null, null, 4.5, 270": "",
		"null, null, null, 4.5, 271": "working_condition_working_hours_check",
	} {
		err := commit(ctx, db, `INSERT INTO wfm.working_condition (domain_id, created_by, updated_by, name, pause_template_id, vacation, sick_leaves, days_off, workday_hours, pause_duration)
VALUES (1, 1, 1, 'conditions', 1, `+values+`)`)
		if got := refusedBy(t, err); got != want {
			t.Errorf("%s: refused by %q, want %q", values, got, want)
		}
	}
}

// Older databases still have views the migrations stopped creating, one of them over workday_hours.
func TestWorkdayHoursOverLeftoverViews(t *testing.T) {
	db, p := newDB(t)
	ctx := context.Background()

	if _, err := p.UpTo(ctx, 20261204120000); err != nil {
		t.Fatalf("up to 20261204120000: %v", err)
	}

	if err := commit(ctx, db,
		"CREATE VIEW wfm.working_condition_v AS SELECT id, workday_hours FROM wfm.working_condition",
		"CREATE VIEW wfm.shift_template_v AS SELECT id FROM wfm.shift_template",
		"CREATE VIEW wfm.agent_working_conditions_v AS SELECT 1",
		"CREATE VIEW wfm.agent_absence_v AS SELECT 1",
	); err != nil {
		t.Fatalf("leftover views: %v", err)
	}

	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up: %v", err)
	}

	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_views WHERE schemaname = 'wfm'
AND viewname IN ('working_condition_v', 'shift_template_v', 'agent_working_conditions_v', 'agent_absence_v')`).Scan(&n); err != nil || n != 0 {
		t.Errorf("views left = %d, %v; want none", n, err)
	}
}
