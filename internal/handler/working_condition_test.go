package handler

import (
	"errors"
	"math"
	"testing"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
)

// Every number of the working conditions may be left out; days off and pauses may be 0, a workday may not, and it takes
// hundredths of an hour.
func TestValidatorTakesLookupBounds(t *testing.T) {
	v, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}

	wc := func(c *pb.WorkingCondition) *pb.WorkingCondition {
		c.Name = "conditions"

		return c
	}
	pauses := func(minutes int64) *pb.PauseTemplate {
		return &pb.PauseTemplate{Name: "pauses", Causes: []*pb.PauseTemplateCause{{Duration: &minutes}}}
	}
	shifts := func(start, end int32) *pb.ShiftTemplate {
		return &pb.ShiftTemplate{Name: "shifts", Times: []*pb.ShiftTemplateTime{{Start: start, End: end}}}
	}
	shift := func(ms int64) *pb.AgentScheduleShift { return &pb.AgentScheduleShift{StartAt: 1, EndAt: 1 + ms} }

	for name, tc := range map[string]struct {
		msg proto.Message
		ok  bool
	}{
		"all left out":                 {msg: wc(&pb.WorkingCondition{}), ok: true},
		"no days off and no pause":     {msg: wc(&pb.WorkingCondition{Vacation: ptr(int32(0)), SickLeaves: ptr(int32(0)), DaysOff: ptr(int32(0)), PauseDuration: ptr(int32(0))}), ok: true},
		"a workday of 0 hours":         {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(0.0)})},
		"a workday of 4.5 hours":       {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(4.5)}), ok: true},
		"a workday of 0.29 hours":      {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(0.29)}), ok: true},
		"a workday of 24 hours":        {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(24.0)}), ok: true},
		"three decimal places":         {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(6.755)})},
		"over 24 hours":                {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(24.01)})},
		"an infinite workday":          {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(math.Inf(1))})},
		"a pause as long as 4.5 hours": {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(4.5), PauseDuration: ptr(int32(270))}), ok: true},
		"a pause past 4.5 hours":       {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(4.5), PauseDuration: ptr(int32(271))})},
		"0 workdays a month":           {msg: wc(&pb.WorkingCondition{WorkdaysPerMonth: ptr(int32(0))})},
		"a pause without a workday":    {msg: wc(&pb.WorkingCondition{PauseDuration: ptr(int32(90))}), ok: true},
		"a pause as long as the day":   {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(1.0), PauseDuration: ptr(int32(60))}), ok: true},
		"a pause a minute longer":      {msg: wc(&pb.WorkingCondition{WorkdayHours: ptr(1.0), PauseDuration: ptr(int32(61))})},
		"the whole year off":           {msg: wc(&pb.WorkingCondition{Vacation: ptr(int32(200)), SickLeaves: ptr(int32(100)), DaysOff: ptr(int32(65))}), ok: true},
		"more than a year off":         {msg: wc(&pb.WorkingCondition{Vacation: ptr(int32(200)), SickLeaves: ptr(int32(100)), DaysOff: ptr(int32(66))})},
		"a template pause of 0":        {msg: pauses(0), ok: true},
		"a template pause of a day":    {msg: pauses(1440), ok: true},
		"a template pause over a day":  {msg: pauses(1441)},
		"a day shift":                  {msg: shifts(540, 1080), ok: true},
		"a night shift":                {msg: shifts(1320, 360), ok: true},
		"a shift to midnight":          {msg: shifts(1080, 0), ok: true},
		"a whole day":                  {msg: shifts(0, 1440), ok: true},
		"a shift with no length":       {msg: shifts(540, 540)},
		"a start at the next midnight": {msg: shifts(1440, 0)},
		"a shift of 25 hours":          {msg: shift(90000000), ok: true},
		"a shift over 25 hours":        {msg: shift(90000001)},
	} {
		// A refusal is a validation error; a runtime error of a rule would reach the client as a server error.
		var verr *protovalidate.ValidationError
		if err := v.Validate(tc.msg); (err == nil) != tc.ok || err != nil && !errors.As(err, &verr) {
			t.Errorf("%s: err = %v, want valid %v", name, err, tc.ok)
		}
	}
}
