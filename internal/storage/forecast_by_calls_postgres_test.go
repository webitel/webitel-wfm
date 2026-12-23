package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/infra/pgw"

	"github.com/webitel/webitel-wfm/config"
	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/migrations"
	"github.com/webitel/webitel-wfm/migrations/migrationstest"
)

// Team 1 of domain 1 had inbound calls yesterday and a week before it, in Kyiv: 25 and 15 at 10:05, 21
// and 20 at 11:05. Each other call at 10:05 is another team's, another domain's, outbound, an agent's leg or older than
// the history, and any of them counted would lift 10:00 above 2 agents.
const callsHistory = `
INSERT INTO call_center.cc_queue (id, domain_id, team_id) VALUES (1, 1, 1), (2, 1, 2);

CREATE FUNCTION pg_temp.at(weeks int, hour int) RETURNS timestamptz LANGUAGE sql
AS $$ SELECT ((now() AT TIME ZONE 'Europe/Kyiv')::date - 7 * (weeks - 1) - 1 + make_time(hour, 5, 0)) AT TIME ZONE 'Europe/Kyiv' $$;

INSERT INTO call_center.cc_calls_history (domain_id, direction, parent_id, queue_id, created_at)
SELECT 1, 'inbound', NULL::uuid, 1, pg_temp.at(1, 10) FROM generate_series(1, 25)
UNION ALL SELECT 1, 'inbound', NULL, 1, pg_temp.at(2, 10) FROM generate_series(1, 15)
UNION ALL SELECT 1, 'inbound', NULL, 1, pg_temp.at(1, 11) FROM generate_series(1, 21)
UNION ALL SELECT 1, 'inbound', NULL, 1, pg_temp.at(2, 11) FROM generate_series(1, 20)
UNION ALL SELECT 1, 'inbound', NULL, 2, pg_temp.at(1, 10)
UNION ALL SELECT 2, 'inbound', NULL, 1, pg_temp.at(1, 10)
UNION ALL SELECT 1, 'outbound', NULL, 1, pg_temp.at(1, 10)
UNION ALL SELECT 1, 'inbound', gen_random_uuid(), 1, pg_temp.at(1, 10)
UNION ALL SELECT 1, 'inbound', NULL, 1, pg_temp.at(3, 10);`

// The base forecast keeps to the contract of a procedure: on the same weekday of the next week, at 10 calls an agent
// takes an hour, 20 calls on average need 2 agents at 10:00 and 20.5 need 3 at 11:00; no other hour has demand.
func TestForecastByCallsOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}

	dsn, conn, provider := migrationstest.New(t, migrations.Embed)
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	if _, err := conn.ExecContext(ctx, callsHistory); err != nil {
		t.Fatalf("history: %v", err)
	}

	pm, err := pgw.NewPoolManager(ctx, pgw.WithPrimaryConfig(pgw.PrimaryConfig{DSN: dsn, MaxConns: 1}))
	if err != nil {
		t.Fatalf("pool manager: %v", err)
	}

	forecastDB := dbsql.New(pm)

	t.Cleanup(func() { _ = forecastDB.Close() })

	store := NewForecastCalculation(db, forecastDB, &config.Config{Forecast: config.Forecast{Timeout: 5 * time.Second}})

	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().In(kyiv)
	day := time.Date(now.Year(), now.Month(), now.Day()+6, 0, 0, 0, 0, kyiv)
	period := &model.FilterBetween{
		From: pgtype.Timestamp{Time: day, Valid: true},
		To:   pgtype.Timestamp{Time: day.AddDate(0, 0, 1), Valid: true},
	}

	run := func(weeks, calls string) ([]*model.ForecastCalculationResult, error) {
		item := &model.ForecastCalculation{
			Procedure: "wfm.forecast_by_calls",
			Args:      []string{"$__teamId()", "$__timeFrom()", "$__timeTo()", "$__timezone()", weeks, calls},
		}

		return store.ExecuteForecastCalculation(ctx, user, item, 1, period, kyiv)
	}

	out, err := run("2", "10")
	if err != nil {
		t.Fatal(err)
	}

	got := make(map[int]int32, len(out))
	for _, r := range out {
		got[r.Timestamp.Time.In(kyiv).Hour()] = *r.Agents
		if at := r.Timestamp.Time.In(kyiv); at.Day() != day.Day() || at.Minute() != 0 {
			t.Errorf("hour %s is not on the hour of %s", at, day)
		}
	}

	if len(out) != 2 || got[10] != 2 || got[11] != 3 {
		t.Errorf("forecast by hour = %v, want 2 agents at 10 and 3 at 11", got)
	}

	for _, args := range [][2]string{{"0", "10"}, {"2", "0"}, {"-1", "10"}} {
		if _, err := run(args[0], args[1]); err == nil {
			t.Errorf("weeks %s and calls %s: no error, want a refusal", args[0], args[1])
		}
	}
}
