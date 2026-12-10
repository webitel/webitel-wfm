package service

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/storage"
)

var (
	ErrForecastCalculationEmptyTime      = errors.FailedPrecondition("forecast calculation procedure returned a row without a finite time", errors.WithID("service.forecast_calculation.empty_time"))
	ErrForecastCalculationEmptyAgents    = errors.New("forecast calculation procedure returned an hour without a number of agents", errors.WithCode(codes.FailedPrecondition), errors.WithID("service.forecast_calculation.empty_agents"))
	ErrForecastCalculationNegativeAgents = errors.FailedPrecondition("forecast calculation procedure returned a negative number of agents", errors.WithID("service.forecast_calculation.negative_agents"))
	ErrForecastCalculationHour           = errors.FailedPrecondition("forecast calculation procedure returned a time that is not the start of an hour of the period in its time zone", errors.WithID("service.forecast_calculation.hour"))
	ErrForecastCalculationDuplicateHour  = errors.FailedPrecondition("forecast calculation procedure returned an hour twice", errors.WithID("service.forecast_calculation.duplicate_hour"))
)

type ForecastCalculationManager interface {
	CreateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error)
	ReadForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) (*model.ForecastCalculation, error)
	SearchForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) ([]*model.ForecastCalculation, bool, error)
	UpdateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error)
	DeleteForecastCalculation(ctx context.Context, user *model.SignedInUser, id int64) (int64, error)

	ExecuteForecastCalculation(ctx context.Context, user *model.SignedInUser, id, teamID int64, forecast *model.FilterBetween, zone *time.Location) ([]*model.ForecastCalculationResult, error)
}
type ForecastCalculation struct {
	storage storage.ForecastCalculationManager
}

func NewForecastCalculation(svc storage.ForecastCalculationManager) *ForecastCalculation {
	return &ForecastCalculation{
		storage: svc,
	}
}

func (f *ForecastCalculation) CreateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error) {
	out, err := f.storage.CreateForecastCalculation(ctx, user, in)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (f *ForecastCalculation) ReadForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) (*model.ForecastCalculation, error) {
	out, err := f.storage.ReadForecastCalculation(ctx, user, search)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (f *ForecastCalculation) SearchForecastCalculation(ctx context.Context, user *model.SignedInUser, search *model.SearchItem) ([]*model.ForecastCalculation, bool, error) {
	out, err := f.storage.SearchForecastCalculation(ctx, user, search)
	if err != nil {
		return nil, false, err
	}

	next, out := model.ListResult(search.Limit(), out)

	return out, next, nil
}

func (f *ForecastCalculation) UpdateForecastCalculation(ctx context.Context, user *model.SignedInUser, in *model.ForecastCalculation) (*model.ForecastCalculation, error) {
	out, err := f.storage.UpdateForecastCalculation(ctx, user, in)
	if err != nil {
		return nil, err
	}

	return out, nil
}

func (f *ForecastCalculation) DeleteForecastCalculation(ctx context.Context, user *model.SignedInUser, id int64) (int64, error) {
	out, err := f.storage.DeleteForecastCalculation(ctx, user, id)
	if err != nil {
		return 0, err
	}

	return out, nil
}

// ExecuteForecastCalculation runs the procedure for the period [forecast.From, forecast.To) and gives its hours in zone.
func (f *ForecastCalculation) ExecuteForecastCalculation(ctx context.Context, user *model.SignedInUser, id, teamID int64, forecast *model.FilterBetween, zone *time.Location) ([]*model.ForecastCalculationResult, error) {
	out, err := f.storage.ExecuteForecastCalculation(ctx, user, id, teamID, forecast, zone)
	if err != nil {
		return nil, err
	}

	// One bad hour rejects the whole forecast: it is not taken in part.
	hours := make(map[int64]bool, len(out))
	for _, i := range out {
		at := i.Timestamp.Time.In(zone)

		switch {
		case !i.Timestamp.Valid || i.Timestamp.InfinityModifier != pgtype.Finite:
			return nil, ErrForecastCalculationEmptyTime
		case i.Agents == nil:
			return nil, errors.Wrap(ErrForecastCalculationEmptyAgents, errors.WithValue("forecast_at", at.Format(time.RFC3339)))
		case *i.Agents < 0:
			return nil, errors.Wrap(ErrForecastCalculationNegativeAgents, errors.WithValue("forecast_at", at.Format(time.RFC3339)))
		case at.Before(forecast.From.Time) || !at.Before(forecast.To.Time) || at.Minute() != 0 || at.Second() != 0 || at.Nanosecond() != 0:
			return nil, errors.Wrap(ErrForecastCalculationHour, errors.WithValue("forecast_at", at.Format(time.RFC3339)), errors.WithValue("time_zone", zone.String()))
		case hours[at.Unix()]:
			return nil, errors.Wrap(ErrForecastCalculationDuplicateHour, errors.WithValue("forecast_at", at.Format(time.RFC3339)))
		}

		hours[at.Unix()] = true
		i.Timestamp.Time = at
	}

	return out, nil
}
