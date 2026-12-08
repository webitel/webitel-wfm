package service

import (
	"context"

	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/internal/model"
)

var ErrPlanningUnavailable = errors.New("automatic planning is not available yet", errors.WithCode(codes.Unimplemented), errors.WithID("service.planning.unavailable"))

// Planning runs the planning jobs Plan queues.
type Planning struct{}

func NewPlanning() *Planning {
	return &Planning{}
}

func (*Planning) Kind() model.JobKind { return model.JobKindPlanning }

// shortcut: fails every job, so the schedule is writable again at once; replace with the planner once it is written.
func (*Planning) Run(context.Context, *model.Job) error {
	return ErrPlanningUnavailable
}
