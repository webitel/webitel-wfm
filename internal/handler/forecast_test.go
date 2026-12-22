package handler

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/service"
)

type forecastRecorder struct {
	service.WorkingScheduleManager
	service.ForecastCalculationManager

	period *model.FilterBetween
	rows   []*model.ForecastCalculationResult
	item   *model.ForecastCalculation
	zone   string
}

func (f *forecastRecorder) ReadWorkingScheduleForecast(_ context.Context, _ *options.Read, date *model.FilterBetween) ([]*model.ForecastCalculationResult, error) {
	f.period = date

	return f.rows, nil
}

func (f *forecastRecorder) PreviewForecastCalculation(_ context.Context, _ *model.SignedInUser, item *model.ForecastCalculation, _ int64, date *model.FilterBetween, timeZone string, _ int) ([]*model.ForecastCalculationResult, int, error) {
	f.period, f.item, f.zone = date, item, timeZone

	return f.rows, 9, nil
}

// The forecast takes its period in epoch milliseconds, like every moment on the platform,
// and gives each hour of its answer with its day in the calendar's zone as UTC midnight, both in milliseconds.
func TestForecastPeriodIsInMillis(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}

	from := time.Date(2026, 11, 1, 22, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 2, 21, 59, 59, 999e6, time.UTC)
	agents := int32(3)
	hour := time.Date(2026, 11, 2, 0, 0, 0, 0, kyiv)
	svc := &forecastRecorder{rows: []*model.ForecastCalculationResult{{Timestamp: pgtype.Timestamptz{Time: hour, Valid: true}, Agents: &agents}}}

	got := func(name string) {
		t.Helper()

		// In UTC: pgx sends a timestamp by its wall clock.
		if !svc.period.From.Time.Equal(from) || !svc.period.To.Time.Equal(to) || svc.period.From.Time.Location() != time.UTC {
			t.Errorf("%s: period = %s..%s, want %s..%s", name, svc.period.From.Time, svc.period.To.Time, from, to)
		}
	}

	out, err := NewWorkingSchedule(svc).ReadWorkingScheduleForecast(searchCtx(), &pb.ReadWorkingScheduleForecastRequest{Id: 7, Date: &pb.DateRange{From: from.UnixMilli(), To: to.UnixMilli()}})
	if err != nil {
		t.Fatal(err)
	}

	got("schedule forecast")

	day := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC).UnixMilli()
	if h := out.GetHours(); len(h) != 1 || h[0].GetDate() != day || h[0].GetStartAt() != hour.UnixMilli() || h[0].GetAgents() != 3 {
		t.Errorf("forecast = %v, want 3 agents at %d on %d", h, hour.UnixMilli(), day)
	}

	form := &pb.ForecastCalculation{Name: "draft", Procedure: "wfm.fc", Args: []string{"$__teamId()"}}

	res, err := NewForecastCalculation(svc).ExecuteForecastCalculation(searchCtx(), &pb.ExecuteForecastCalculationRequest{
		Item: form, TeamId: 5, Date: &pb.DateRange{From: from.UnixMilli(), To: to.UnixMilli()}, TimeZone: "Europe/Kyiv",
	})
	if err != nil {
		t.Fatal(err)
	}

	got("forecast calculation")

	if svc.item.Procedure != "wfm.fc" || len(svc.item.Args) != 1 || svc.zone != "Europe/Kyiv" {
		t.Errorf("execute ran %+v in %q, want the form in Europe/Kyiv", svc.item, svc.zone)
	}

	if h := res.GetItems(); res.GetTotal() != 9 || len(h) != 1 || h[0].GetDate() != day || h[0].GetStartAt() != hour.UnixMilli() {
		t.Errorf("execute = %v of %d, want the hour on %d of 9", h, res.GetTotal(), day)
	}
}

// Week and Month show one number a day: the busiest hour of it, whatever order the procedure returns hours in.
func TestForecastDaysKeepTheBusiestHour(t *testing.T) {
	hour := func(day, agents int32) *pb.ForecastHour { return &pb.ForecastHour{Date: int64(day), Agents: agents} }

	got := forecastDays([]*pb.ForecastHour{hour(2, 4), hour(1, 3), hour(2, 7), hour(1, 5), hour(2, 0)})
	if len(got) != 2 || got[0].GetDate() != 1 || got[0].GetAgents() != 5 || got[1].GetDate() != 2 || got[1].GetAgents() != 7 {
		t.Errorf("days = %v, want 5 on day 1 and 7 on day 2", got)
	}
}
