package storage

import (
	"context"
	"testing"
	"time"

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

CREATE FUNCTION fc_outside() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 $$;

CREATE FUNCTION wfm.fc_twice(int) RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 $$;

CREATE FUNCTION wfm.fc_twice(text) RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 $$;

CREATE FUNCTION wfm.fc_ok() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00' + g * interval '1 hour', 2 FROM generate_series(0, 1) g $$;

CREATE FUNCTION wfm."FcQuoted"() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 $$;

CREATE FUNCTION wfm.fc_full() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 00:00' + g * interval '1 hour', 1 FROM generate_series(1, 10000) g $$;

CREATE FUNCTION wfm.fc_overflow() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 00:00' + g * interval '1 hour', 1 FROM generate_series(1, 10001) g $$;

CREATE FUNCTION wfm.fc_sleep() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE sql
AS $$ SELECT timestamp '2026-10-01 09:00', 1 FROM pg_sleep(5) $$;

CREATE FUNCTION wfm.fc_write() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE plpgsql SECURITY DEFINER
AS $$ BEGIN INSERT INTO written VALUES (1); RETURN QUERY SELECT timestamp '2026-10-01 09:00', 1; END $$;

CREATE FUNCTION wfm.fc_lift() RETURNS TABLE (forecast_at timestamp, agents int) LANGUAGE plpgsql
AS $$ BEGIN
	PERFORM set_config('default_transaction_read_only', 'off', false);
	PERFORM set_config('statement_timeout', '0', false);
	RETURN QUERY SELECT timestamp '2026-10-01 09:00', 1;
END $$;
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

	for proc, want := range map[string]error{
		"wfm.nope":              ErrForecastProcedureNotFound,
		"wfm.fc_ok(); SELECT 1": ErrForecastProcedureNotFound,
		"fc_outside":            ErrForecastProcedureNotFound,
		"public.fc_outside":     ErrForecastProcedureNotFound,
		"wfm.fc_outside":        ErrForecastProcedureNotFound,
		"wfm.pg_sleep":          ErrForecastProcedureNotFound,
		"wfm.fc_twice":          ErrForecastProcedureAmbiguous,
	} {
		if _, err := store.CreateForecastCalculation(ctx, user, &model.ForecastCalculation{Name: proc, Procedure: proc}); !errors.Is(err, want) {
			t.Fatalf("create %q = %v, want %v", proc, err, want)
		}
	}

	ids := map[string]int64{}
	for _, proc := range []string{"wfm.fc_ok", "wfm.FcQuoted", "wfm.fc_full", "wfm.fc_overflow", "wfm.fc_sleep", "wfm.fc_write", "wfm.fc_lift"} {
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
	} {
		start := time.Now()
		out, err := store.ExecuteForecastCalculation(ctx, user, ids[tt.proc], 1, &model.FilterBetween{})

		switch {
		case tt.want != nil && (!errors.Is(err, tt.want) || errors.ID(err) != errors.ID(tt.want)):
			t.Fatalf("%s = %v, want %v", tt.proc, err, tt.want)
		case tt.want == nil && (err != nil || len(out) != tt.rows):
			t.Fatalf("%s = %d rows, %v, want %d rows", tt.proc, len(out), err, tt.rows)
		case tt.after > 0 && time.Since(start) > tt.after:
			t.Fatalf("%s took %s: the database did not cancel it", tt.proc, time.Since(start))
		}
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

	_, err = store.ExecuteForecastCalculation(waitCtx, user, ids["wfm.fc_ok"], 1, &model.FilterBetween{})

	close(release)

	if !errors.Is(err, ErrForecastBusy) || errors.ID(err) != errors.ID(ErrForecastBusy) {
		t.Fatalf("busy pool = %v, want ErrForecastBusy", err)
	}

	if err := <-done; err != nil {
		t.Fatalf("holder: %v", err)
	}
}
