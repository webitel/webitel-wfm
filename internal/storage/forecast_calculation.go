package storage

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/config"
	"github.com/webitel/webitel-wfm/infra/storage/dbsql"
	"github.com/webitel/webitel-wfm/infra/storage/dbsql/builder"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/pkg/fields"
)

const (
	forecastCalculationTable = "wfm.forecast_calculation"
	forecastCalculationView  = forecastCalculationTable + "_v"

	// forecastSchema is the only schema a procedure resolves in; the contract admits only wfm.<name>.
	forecastSchema = "wfm"

	// forecastTimeoutMargin lets the database cancel the procedure first, so the connection stays usable.
	forecastTimeoutMargin = 5 * time.Second

	// maxForecastRows bounds a forecast; the row past it tells an overflow from an exact fit.
	maxForecastRows = 10000

	// forecastReturns are the types of forecast_at and agents, as pg_typeof names them.
	forecastReturns = "timestamp with time zone, integer"
)

var (
	ErrForecastProcedureNotFound  = errors.NotFound("requested forecast calculation procedure does not exists", errors.WithID("storage.forecast_calculation.procedure"))
	ErrForecastProcedureAmbiguous = errors.FailedPrecondition("several forecast calculation procedures have this name", errors.WithID("storage.forecast_calculation.procedure_ambiguous"))
	ErrForecastTimeout            = errors.FailedPrecondition("forecast calculation procedure did not finish in time", errors.WithID("storage.forecast_calculation.timeout"))
	ErrForecastReadOnly           = errors.FailedPrecondition("forecast calculation procedure may only read", errors.WithID("storage.forecast_calculation.read_only"))
	ErrForecastTooManyRows        = errors.FailedPrecondition("forecast calculation procedure returned too many rows", errors.WithID("storage.forecast_calculation.too_many_rows"))
	ErrForecastBusy               = errors.Unavailable("forecast database is busy", errors.WithID("storage.forecast_calculation.busy"))
	ErrForecastContract           = errors.FailedPrecondition("forecast calculation procedure must take the domain id and its arguments and return forecast_at timestamptz and agents integer", errors.WithID("storage.forecast_calculation.contract"))
)

type ForecastCalculationManager interface {
	CreateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error)
	ReadForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) (*model.ForecastCalculation, error)
	SearchForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) ([]*model.ForecastCalculation, error)
	UpdateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error)
	DeleteForecastCalculation(ctx context.Context, user *model.SignedInUser, id int64) (int64, error)

	ExecuteForecastCalculation(ctx context.Context, user *model.SignedInUser, item *model.ForecastCalculation, teamID int64, forecast *model.FilterBetween, zone *time.Location) ([]*model.ForecastCalculationResult, error)
}

type ForecastCalculation struct {
	db         dbsql.Store
	forecastDB dbsql.ForecastStore
	timeout    time.Duration
}

func NewForecastCalculation(db dbsql.Store, forecastDB dbsql.ForecastStore, cfg *config.Config) *ForecastCalculation {
	return &ForecastCalculation{
		db:         db,
		forecastDB: forecastDB,
		timeout:    cfg.Forecast.Timeout,
	}
}

func (f *ForecastCalculation) CreateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error) {
	if _, err := checkProcedure(ctx, f.forecastDB.Primary(), in.Procedure); err != nil {
		return nil, err
	}

	var id int64

	columns := []map[string]any{
		{
			"domain_id":   user.DomainID,
			"created_by":  user.ID,
			"updated_by":  user.ID,
			"name":        in.Name,
			"description": in.Description,
			"procedure":   in.Procedure,
			"args":        in.Args,
		},
	}

	sql, args := builder.Insert(forecastCalculationTable, columns).SQL("RETURNING id").Build()
	if err := f.db.Primary().Get(ctx, &id, sql, args...); err != nil {
		return nil, err
	}

	// The row was just committed; a standby may not have it yet.
	out, err := f.read(ctx, f.db.Primary(), user, &model.SearchItem{ID: id})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (f *ForecastCalculation) ReadForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) (*model.ForecastCalculation, error) {
	return f.read(ctx, f.db.StandbyPreferred(), user, search)
}

func (f *ForecastCalculation) read(ctx context.Context, node dbsql.Node, user *model.SignedInUser, search *model.SearchItem) (*model.ForecastCalculation, error) {
	items, err := f.search(ctx, node, user, search)
	if err != nil {
		return nil, err
	}

	if len(items) > 1 {
		return nil, errors.Wrap(dbsql.ErrEntityConflict, errors.WithID("storage.forecast_calculation.read.conflict"))
	}

	if len(items) == 0 {
		return nil, errors.Wrap(dbsql.ErrNoRows, errors.WithID("storage.forecast_calculation.read"))
	}

	return items[0], nil
}

func (f *ForecastCalculation) SearchForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) ([]*model.ForecastCalculation, error) {
	return f.search(ctx, f.db.StandbyPreferred(), user, search)
}

func (f *ForecastCalculation) search(ctx context.Context, node dbsql.Node, user *model.SignedInUser, search *model.SearchItem) ([]*model.ForecastCalculation, error) {
	var (
		items   []*model.ForecastCalculation
		columns []string
	)

	columns = []string{fields.Wildcard(model.ForecastCalculation{})}
	if len(search.Fields) > 0 {
		columns = search.Fields
	}

	sb := builder.Select(columns...).From(forecastCalculationView)
	sql, args := sb.Where(sb.Equal("domain_id", user.DomainID)).
		AddWhereClause(&search.Where("name").WhereClause).
		OrderBy(search.OrderBy(forecastCalculationView)).
		Limit(int(search.Limit())).
		Offset(int(search.Offset())).
		Build()

	if err := node.Select(ctx, &items, sql, args...); err != nil {
		return nil, err
	}

	return items, nil
}

func (f *ForecastCalculation) UpdateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error) {
	if _, err := checkProcedure(ctx, f.forecastDB.Primary(), in.Procedure); err != nil {
		return nil, err
	}

	columns := map[string]any{
		"updated_by":  user.ID,
		"name":        in.Name,
		"description": in.Description,
		"procedure":   in.Procedure,
		"args":        in.Args,
	}

	ub := builder.Update(forecastCalculationTable, columns)
	clauses := []string{
		ub.Equal("domain_id", user.DomainID),
		ub.Equal("id", in.ID),
	}

	sql, args := ub.Where(clauses...).Build()
	if err := f.db.Primary().Exec(ctx, sql, args...); err != nil {
		return nil, err
	}

	// The row was just updated; a standby may still hold the old one.
	out, err := f.read(ctx, f.db.Primary(), user, &model.SearchItem{ID: in.ID})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (f *ForecastCalculation) DeleteForecastCalculation(ctx context.Context, user *model.SignedInUser, id int64) (int64, error) {
	db := builder.Delete(forecastCalculationTable)
	clauses := []string{
		db.Equal("domain_id", user.DomainID),
		db.Equal("id", id),
	}

	sql, args := db.Where(clauses...).Build()
	if err := f.db.Primary().Exec(ctx, sql, args...); err != nil {
		return 0, err
	}

	return id, nil
}

func (f *ForecastCalculation) ExecuteForecastCalculation(ctx context.Context, user *model.SignedInUser, item *model.ForecastCalculation, teamID int64, forecast *model.FilterBetween, zone *time.Location) ([]*model.ForecastCalculationResult, error) {
	// Only an id is the Forecast block, which runs the procedure as it was last saved; a standby may still hold the
	// previous one. A form always has a procedure.
	if item.Procedure == "" {
		var err error
		if item, err = f.read(ctx, f.db.Primary(), user, &model.SearchItem{ID: item.ID}); err != nil {
			return nil, err
		}
	}

	par, args := interpolateArguments(item.Args, user.DomainID, teamID, forecast, zone)

	ctx, cancel := context.WithTimeout(ctx, f.timeout+forecastTimeoutMargin)
	defer cancel()

	var out []*model.ForecastCalculationResult

	err := f.forecastDB.InTx(ctx, func(ctx context.Context, tx dbsql.Tx) error {
		// Per transaction, so a procedure cannot lift either for the next call; read only holds in SECURITY DEFINER too.
		if err := tx.Primary().Exec(ctx, "SET TRANSACTION READ ONLY"); err != nil {
			return err
		}

		if err := tx.Primary().Exec(ctx, "SELECT set_config('statement_timeout', $1, true)", strconv.FormatInt(f.timeout.Milliseconds(), 10)); err != nil {
			return err
		}

		proc, err := checkProcedure(ctx, tx.Primary(), item.Procedure)
		if err != nil {
			return err
		}

		call := proc + "(" + par + ") f"

		// The join keeps no row of the procedure, so it does not run: the types come from its signature, for an empty
		// forecast too. Any other type would fail the scan or, as a time without a zone, read as UTC.
		var returns string
		if err := tx.Primary().Get(ctx, &returns, "SELECT format('%s, %s', pg_typeof(f.forecast_at), pg_typeof(f.agents)) FROM "+
			call+" RIGHT JOIN (SELECT 1) one ON false", args...); err != nil {
			return err
		}

		if returns != forecastReturns {
			return errors.Wrap(ErrForecastContract, errors.WithValue("returns", returns))
		}

		return tx.Primary().Select(ctx, &out, "SELECT f.forecast_at, f.agents FROM "+call+" LIMIT "+strconv.Itoa(maxForecastRows+1), args...)
	})

	var pgErr *pgconn.PgError
	switch {
	case err == nil:
	// Raised by the call, not inside the procedure: it takes other arguments or returns other columns.
	case errors.As(err, &pgErr) && pgErr.Where == "" && (pgErr.Code == pgerrcode.UndefinedFunction || pgErr.Code == pgerrcode.UndefinedColumn):
		return nil, errors.Wrap(ErrForecastContract, errors.WithCause(err), errors.WithValue("detail", pgErr.Message))
	case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.ReadOnlySQLTransaction:
		return nil, errors.Wrap(ErrForecastReadOnly, errors.WithCause(err))
	case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.QueryCanceled:
		return nil, errors.Wrap(ErrForecastTimeout, errors.WithCause(err), errors.WithValue("timeout", f.timeout.String()))
	// The database cancels a slow procedure first: this is a wait for a pool connection or a silent database.
	case errors.Is(err, context.DeadlineExceeded):
		return nil, errors.Wrap(ErrForecastBusy, errors.WithCause(err))
	default:
		return nil, err
	}

	if len(out) > maxForecastRows {
		return nil, errors.Wrap(ErrForecastTooManyRows, errors.WithValue("limit", maxForecastRows))
	}

	return out, nil
}

// checkProcedure resolves proc in forecastSchema on db and returns the name as the server quotes it, so the text an
// admin typed never reaches SQL.
func checkProcedure(ctx context.Context, db dbsql.Node, proc string) (string, error) {
	var names []string
	if name, ok := strings.CutPrefix(proc, forecastSchema+"."); ok {
		if err := db.Select(ctx, &names, "SELECT format('%I.%I', n.nspname, p.proname) FROM pg_proc p "+
			"JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = $1 AND p.proname = $2 AND p.prokind = 'f'", forecastSchema, name); err != nil {
			return "", err
		}
	}

	switch len(names) {
	case 1:
		return names[0], nil
	case 0:
		return "", errors.Wrap(ErrForecastProcedureNotFound, errors.WithCause(dbsql.ErrNoRows),
			errors.WithValue("procedure", proc),
		)
	default:
		return "", errors.Wrap(ErrForecastProcedureAmbiguous, errors.WithValue("procedure", proc))
	}
}

// interpolateArguments generates SQL parameters list ($1::bigint, $2::text, ...) and replaces argument placeholder
// with value. The first is always the domain, which the form cannot set, so a procedure can keep to it. Each is cast
// to its type of the contract, so a procedure declared with other types does not resolve.
//
//	$__teamId() => 1
//	$__timeFrom() => 2026-11-01 00:00:00+02
//	$__timeTo() => 2026-12-01 00:00:00+02
//	$__timezone() => Europe/Kyiv
func interpolateArguments(args []string, domainID, teamID int64, forecast *model.FilterBetween, zone *time.Location) (string, []any) {
	parameters := "$1::bigint"

	out := make([]any, 0, len(args)+1)
	out = append(out, domainID)

	for i, a := range args {
		var (
			value any = a
			cast      = "text"
		)

		switch a {
		case "$__teamId()":
			value, cast = teamID, "bigint"
		case "$__timeFrom()":
			value, cast = forecast.From.Time, "timestamptz"
		case "$__timeTo()":
			value, cast = forecast.To.Time, "timestamptz"
		case "$__timezone()":
			value = zone.String()
		}

		parameters += ", $" + strconv.Itoa(i+2) + "::" + cast

		out = append(out, value)
	}

	return parameters, out
}
