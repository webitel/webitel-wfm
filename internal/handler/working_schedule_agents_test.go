package handler

import (
	"context"
	"slices"
	"testing"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
	"github.com/webitel/webitel-wfm/infra/server/grpccontext"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/service"
)

type agentsService struct {
	service.WorkingScheduleManager

	removed []int64
}

func (s *agentsService) UpdateWorkingScheduleRemoveAgents(_ context.Context, _ *options.Read, agentIDs []int64) error {
	s.removed = agentIDs

	return nil
}

func TestRemoveAgentsIsServed(t *testing.T) {
	ctx := grpccontext.SetUser(context.Background(), &model.SignedInUser{ID: 1, DomainID: 2})
	svc := &agentsService{}

	var srv pb.WorkingScheduleServiceServer = NewWorkingSchedule(svc)

	if _, err := srv.UpdateWorkingScheduleRemoveAgents(ctx, &pb.UpdateWorkingScheduleRemoveAgentsRequest{Id: 3, AgentId: []int64{7, 8}}); err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(svc.removed, []int64{7, 8}) {
		t.Errorf("removed %v, want [7 8]", svc.removed)
	}
}
