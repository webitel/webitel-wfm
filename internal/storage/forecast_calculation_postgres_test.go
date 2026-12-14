package storage

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/webitel/webitel-go-kit/infra/pgw"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/config"
	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/migrations"
	"github.com/webitel/webitel-wfm/migrations/migrationstest"
)

// The procedures live only in the forecast database, apart from the lookups that name them.
const forecastProcedures = `
CREATE SCHEMA wfm;
CREATE TABLE written (n int);

CREATE FUNCTION fc_outside(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_twice(int) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_twice(text) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE PROCEDURE wfm.fc_procedure(bigint) LANGUAGE sql AS $$ SELECT 1 $$;

CREATE FUNCTION wfm.fc_ok(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z' + g * interval '1 hour', 2 FROM generate_series(0, 1) g $$;

CREATE FUNCTION wfm."FcQuoted"(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_full(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 00:00Z' + g * interval '1 hour', 1 FROM generate_series(1, 10000) g $$;

CREATE FUNCTION wfm.fc_overflow(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 00:00Z' + g * interval '1 hour', 1 FROM generate_series(1, 10001) g $$;

CREATE FUNCTION wfm.fc_sleep(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 FROM pg_sleep(5) $$;

CREATE FUNCTION wfm.fc_write(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE plpgsql SECURITY DEFINER
AS $$ BEGIN INSERT INTO written VALUES (1); RETURN QUERY SELECT timestamptz '2026-10-01 09:00Z', 1; END $$;

CREATE FUNCTION wfm.fc_lift(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE plpgsql
AS $$ BEGIN
	PERFORM set_config('default_transaction_read_only', 'off', false);
	PERFORM set_config('statement_timeout', '0', false);
	RETURN QUERY SELECT timestamptz '2026-10-01 09:00Z', 1;
END $$;

CREATE FUNCTION wfm.fc_args(domain_id bigint, team_id bigint, time_from timestamptz, time_to timestamptz, zone text, extra text)
    RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT time_from, (domain_id * 100 + team_id)::int WHERE time_to - time_from = interval '1 day' AND zone = 'Europe/Kyiv' AND extra = 'x' $$;

CREATE FUNCTION wfm.fc_no_domain() RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_naive(bigint) RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 WHERE false $$;

CREATE FUNCTION wfm.fc_date(bigint) RETURNS TABLE (forecast_at date, agents int) LANGUAGE sql
AS $$ SELECT date '2026-10-01', 1 $$;

CREATE FUNCTION wfm.fc_count(bigint) RETURNS TABLE (forecast_at timestamptz, agents bigint) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', count(*) FROM pg_class $$;

CREATE FUNCTION wfm.fc_fraction(bigint) RETURNS TABLE (forecast_at timestamptz, agents numeric) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 2.5 $$;

CREATE FUNCTION wfm.fc_scalar(bigint) RETURNS int LANGUAGE sql AS $$ SELECT 1 $$;

CREATE FUNCTION wfm.fc_int_domain(int) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_int_team(bigint, int) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_naive_period(bigint, timestamp, timestamp) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_int_extra(bigint, int) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

-- Fails when it runs twice in a transaction.
CREATE FUNCTION wfm.fc_once(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE plpgsql
AS $$ BEGIN
	IF current_setting('wfm.ran', true) = 'yes' THEN RAISE EXCEPTION 'ran twice'; END IF;
	PERFORM set_config('wfm.ran', 'yes', true);
	RETURN QUERY SELECT timestamptz '2026-10-01 09:00Z', 1;
END $$;

CREATE FUNCTION wfm.fc_edges(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ VALUES (timestamptz 'infinity', 1), (NULL, NULL), (timestamptz '2026-10-01 09:00:00.000001Z', 2147483647) $$;

CREATE FUNCTION wfm.fc_columns(bigint) RETURNS TABLE (hour timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$;

CREATE FUNCTION wfm.fc_inner(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE plpgsql
AS $$ BEGIN RETURN QUERY EXECUTE 'SELECT nope, 1'; END $$;

CREATE FUNCTION wfm.fc_inner_call(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE plpgsql
AS $$ BEGIN RETURN QUERY EXECUTE 'SELECT nope(), 1'; END $$;

CREATE TABLE gone (at timestamptz, n int);
CREATE FUNCTION wfm.fc_gone(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT at, n FROM gone $$;
ALTER TABLE gone DROP COLUMN n;
`

func TestExecuteForecastCalculationOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, shiftSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}

	dsn, conn, _ := migrationstest.New(t, migrations.Embed)
	if _, err := conn.ExecContext(ctx, forecastProcedures); err != nil {
		t.Fatalf("procedures: %v", err)
	}

	// One connection: every call below reuses the session the call before it left.
	pm, err := pgw.NewPoolManager(ctx, pgw.WithPrimaryConfig(pgw.PrimaryConfig{DSN: dsn, MaxConns: 1}))
	if err != nil {
		t.Fatalf("pool manager: %v", err)
	}

	forecastDB := dbsql.New(pm)

	t.Cleanup(func() { _ = forecastDB.Close() })

	store := NewForecastCalculation(db, forecastDB, &config.Config{Forecast: config.Forecast{Timeout: time.Second}})

	lookup := func(t *testing.T, procedure string) int64 {
		t.Helper()

		out, err := store.CreateForecastCalculation(ctx, user, &model.ForecastCalculation{Name: procedure, Procedure: procedure})
		if err != nil {
			t.Fatalf("create %s: %v", procedure, err)
		}

		return out.ID
	}

	saved := func(id int64) *model.ForecastCalculation {
		return &model.ForecastCalculation{DomainRecord: model.DomainRecord{ID: id}}
	}

	for proc, want := range map[string]error{
		"wfm.nope":              ErrForecastProcedureNotFound,
		"wfm.fc_ok(); SELECT 1": ErrForecastProcedureNotFound,
		"fc_outside":            ErrForecastProcedureNotFound,
		"public.fc_outside":     ErrForecastProcedureNotFound,
		"wfm.fc_outside":        ErrForecastProcedureNotFound,
		"wfm.pg_sleep":          ErrForecastProcedureNotFound,
		"wfm.fc_twice":          ErrForecastProcedureAmbiguous,
		"wfm.fc_procedure":      ErrForecastProcedureNotFound,
	} {
		if _, err := store.CreateForecastCalculation(ctx, user, &model.ForecastCalculation{Name: proc, Procedure: proc}); !errors.Is(err, want) {
			t.Fatalf("create %q = %v, want %v", proc, err, want)
		}
	}

	ids := map[string]int64{}
	for _, proc := range []string{
		"wfm.fc_ok", "wfm.FcQuoted", "wfm.fc_full", "wfm.fc_overflow", "wfm.fc_sleep", "wfm.fc_write", "wfm.fc_lift",
		"wfm.fc_no_domain", "wfm.fc_naive", "wfm.fc_columns", "wfm.fc_inner", "wfm.fc_inner_call", "wfm.fc_gone",
		"wfm.fc_date", "wfm.fc_count", "wfm.fc_fraction", "wfm.fc_scalar", "wfm.fc_once", "wfm.fc_edges",
	} {
		ids[proc] = lookup(t, proc)
	}

	for _, tt := range []struct {
		proc  string
		rows  int
		want  error
		after time.Duration
	}{
		{proc: "wfm.fc_ok", rows: 2},
		{proc: "wfm.FcQuoted", rows: 1},
		{proc: "wfm.fc_full", rows: 10000},
		{proc: "wfm.fc_overflow", want: ErrForecastTooManyRows},
		{proc: "wfm.fc_write", want: ErrForecastReadOnly},
		{proc: "wfm.fc_sleep", want: ErrForecastTimeout, after: 2 * time.Second},
		{proc: "wfm.fc_ok", rows: 2},
		{proc: "wfm.fc_lift", rows: 1},
		{proc: "wfm.fc_write", want: ErrForecastReadOnly},
		{proc: "wfm.fc_sleep", want: ErrForecastTimeout, after: 2 * time.Second},
		{proc: "wfm.fc_no_domain", want: ErrForecastContract},
		{proc: "wfm.fc_naive", want: ErrForecastContract},
		{proc: "wfm.fc_columns", want: ErrForecastContract},
		{proc: "wfm.fc_date", want: ErrForecastContract},
		{proc: "wfm.fc_count", want: ErrForecastContract},
		{proc: "wfm.fc_fraction", want: ErrForecastContract},
		{proc: "wfm.fc_scalar", want: ErrForecastContract},
		{proc: "wfm.fc_once", rows: 1},
		{proc: "wfm.fc_edges", rows: 3},
	} {
		start := time.Now()
		out, err := store.ExecuteForecastCalculation(ctx, user, saved(ids[tt.proc]), 1, &model.FilterBetween{}, time.UTC)

		switch {
		case tt.want != nil && (!errors.Is(err, tt.want) || errors.ID(err) != errors.ID(tt.want)):
			t.Fatalf("%s = %v, want %v", tt.proc, err, tt.want)
		case tt.want == nil && (err != nil || len(out) != tt.rows):
			t.Fatalf("%s = %d rows, %v, want %d rows", tt.proc, len(out), err, tt.rows)
		case tt.after > 0 && time.Since(start) > tt.after:
			t.Fatalf("%s took %s: the database did not cancel it", tt.proc, time.Since(start))
		}
	}

	// A column or a function missing inside the procedure is its own fault, not a call against the contract.
	for _, proc := range []string{"wfm.fc_inner", "wfm.fc_inner_call", "wfm.fc_gone"} {
		if _, err := store.ExecuteForecastCalculation(ctx, user, saved(ids[proc]), 1, &model.FilterBetween{}, time.UTC); err == nil || errors.Is(err, ErrForecastContract) {
			t.Fatalf("%s = %v, want the procedure's own error", proc, err)
		}
	}

	// An argument goes by its type of the contract, whatever the procedure declares.
	for proc, args := range map[string][]string{
		"wfm.fc_int_domain":   nil,
		"wfm.fc_int_team":     {"$__teamId()"},
		"wfm.fc_naive_period": {"$__timeFrom()", "$__timeTo()"},
		"wfm.fc_int_extra":    {"5"},
	} {
		form, err := store.CreateForecastCalculation(ctx, user, &model.ForecastCalculation{Name: proc, Procedure: proc, Args: args})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := store.ExecuteForecastCalculation(ctx, user, saved(form.ID), 1, &model.FilterBetween{}, time.UTC); !errors.Is(err, ErrForecastContract) {
			t.Fatalf("%s = %v, want %v", proc, err, ErrForecastContract)
		}
	}

	// A procedure fixed after a refusal runs on the same connection.
	if _, err := conn.ExecContext(ctx, `DROP FUNCTION wfm.fc_naive(bigint);
CREATE FUNCTION wfm.fc_naive(bigint) RETURNS TABLE (forecast_at timestamptz, agents int) LANGUAGE sql
AS $$ SELECT timestamptz '2026-10-01 09:00Z', 1 $$`); err != nil {
		t.Fatal(err)
	}

	if out, err := store.ExecuteForecastCalculation(ctx, user, saved(ids["wfm.fc_naive"]), 1, &model.FilterBetween{}, time.UTC); err != nil || len(out) != 1 {
		t.Fatalf("fixed wfm.fc_naive = %v, %v, want one hour", out, err)
	}

	// The domain comes first, then the form's arguments with the tags filled in.
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}

	from := time.Date(2026, 11, 10, 0, 0, 0, 0, kyiv)
	day := &model.FilterBetween{From: pgtype.Timestamp{Time: from, Valid: true}, To: pgtype.Timestamp{Time: from.AddDate(0, 0, 1), Valid: true}}

	// A form runs as it is, not as saved: here over a saved one with another procedure and no arguments.
	form := &model.ForecastCalculation{
		DomainRecord: model.DomainRecord{ID: ids["wfm.fc_ok"]},
		Procedure:    "wfm.fc_args",
		Args:         []string{"$__teamId()", "$__timeFrom()", "$__timeTo()", "$__timezone()", "x"},
	}

	out, err := store.ExecuteForecastCalculation(ctx, user, form, 7, day, kyiv)
	if err != nil || len(out) != 1 || !out[0].Timestamp.Time.Equal(from) || *out[0].Agents != 107 {
		t.Fatalf("wfm.fc_args = %v, %v, want one hour at %s with 107 agents", out, err, from)
	}

	var written int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM written").Scan(&written); err != nil || written != 0 {
		t.Fatalf("written = %d, %v, want 0", written, err)
	}

	// Another call holds the only connection: the wait for it is not the procedure's timeout.
	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)

	go func() {
		done <- forecastDB.InTx(ctx, func(context.Context, dbsql.Tx) error {
			close(held)
			<-release

			return nil
		})
	}()

	<-held

	waitCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()

	_, err = store.ExecuteForecastCalculation(waitCtx, user, saved(ids["wfm.fc_ok"]), 1, &model.FilterBetween{}, time.UTC)

	close(release)

	if !errors.Is(err, ErrForecastBusy) || errors.ID(err) != errors.ID(ErrForecastBusy) {
		t.Fatalf("busy pool = %v, want ErrForecastBusy", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("holder: %v", err)
	}
}
