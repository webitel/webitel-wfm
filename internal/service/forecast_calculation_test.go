package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	enginepb "buf.build/gen/go/webitel/engine/protocolbuffers/go"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/internal/model"
)

// Execute runs the form over its days in the zone of the request and gives the first hours in time order, with how
// many there are, also when the procedure returns them in another order.
func TestPreviewForecastCalculation(t *testing.T) {
	kyiv, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		t.Fatal(err)
	}

	from := time.Date(2026, 11, 2, 0, 0, 0, 0, kyiv)
	agents := int32(1)

	var rows []*model.ForecastCalculationResult
	for h := 20; h >= 0; h-- {
		rows = append(rows, &model.ForecastCalculationResult{Timestamp: pgtype.Timestamptz{Time: from.Add(time.Duration(h) * time.Hour), Valid: true}, Agents: &agents})
	}

	days := &model.FilterBetween{
		From: pgtype.Timestamp{Time: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), Valid: true},
		To:   pgtype.Timestamp{Time: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), Valid: true},
	}
	form := &model.ForecastCalculation{Procedure: "wfm.fc", Args: []string{"$__teamId()"}}
	eng := newEngine(t, &fakeEngine{team: &enginepb.AgentTeam{Id: 5}})

	for name, c := range map[string]struct{ size, want int }{
		"the size asked":         {size: 2, want: 2},
		"20 when not asked":      {size: 0, want: 20},
		"all when fewer than it": {size: 50, want: 21},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, user := signedIn()

			var (
				period model.FilterBetween
				ran    model.ForecastCalculation
			)

			store := forecastStore{rows: append([]*model.ForecastCalculationResult(nil), rows...), period: &period, item: &ran}

			out, total, err := NewForecastCalculation(store, eng).PreviewForecastCalculation(ctx, user, form, 5, days, "Europe/Kyiv", c.size)
			if err != nil {
				t.Fatal(err)
			}

			if !period.From.Time.Equal(from) || !period.To.Time.Equal(from.AddDate(0, 0, 1)) || ran.Procedure != form.Procedure {
				t.Errorf("ran %q over %s..%s, want the form over November 2 in Kyiv", ran.Procedure, period.From.Time, period.To.Time)
			}

			if total != 21 || len(out) != c.want || !out[0].Timestamp.Time.Equal(from) || !out[len(out)-1].Timestamp.Time.Equal(from.Add(time.Duration(c.want-1)*time.Hour)) {
				t.Errorf("got %d hours of %d from %s, want %d of 21 from %s in order", len(out), total, out[0].Timestamp.Time, c.want, from)
			}
		})
	}
}

// A zone the server does not know is the caller's mistake, and a team the caller cannot read is not found.
func TestPreviewForecastCalculationRefusals(t *testing.T) {
	days := &model.FilterBetween{
		From: pgtype.Timestamp{Time: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), Valid: true},
		To:   pgtype.Timestamp{Time: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), Valid: true},
	}
	form := &model.ForecastCalculation{Procedure: "wfm.fc"}

	for name, c := range map[string]struct {
		team *enginepb.AgentTeam
		zone string
		want codes.Code
	}{
		"an unknown zone":     {team: &enginepb.AgentTeam{Id: 5}, zone: "Europe/Atlantis", want: codes.InvalidArgument},
		"a team not readable": {zone: "Europe/Kyiv", want: codes.NotFound},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, user := signedIn()

			_, _, err := NewForecastCalculation(forecastStore{}, newEngine(t, &fakeEngine{team: c.team})).PreviewForecastCalculation(ctx, user, form, 5, days, c.zone, 0)
			if got := errors.Code(err); got != c.want {
				t.Errorf("err = %v (%s), want %s", err, got, c.want)
			}
		})
	}
}
