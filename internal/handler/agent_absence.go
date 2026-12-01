package handler

import (
	"context"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
	"github.com/webitel/webitel-wfm/infra/server/grpccontext"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/service"
)

type AgentAbsence struct {
	pb.UnimplementedAgentAbsenceServiceServer

	service service.AgentAbsenceManager
}

func NewAgentAbsence(service service.AgentAbsenceManager) *AgentAbsence {
	return &AgentAbsence{
		service: service,
	}
}

func (a *AgentAbsence) CreateAgentAbsence(ctx context.Context, req *pb.CreateAgentAbsenceRequest) (*pb.CreateAgentAbsenceResponse, error) {
	out, deleted, err := a.service.CreateAgentAbsence(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentId(), unmarshalAbsenceProto(req.GetItem()), req.GetDeleteShifts())
	if err != nil {
		return nil, err
	}

	return &pb.CreateAgentAbsenceResponse{Item: out.MarshalProto(), DeletedShifts: marshalDeletedShifts(deleted)}, nil
}

func (a *AgentAbsence) ReadAgentAbsence(ctx context.Context, req *pb.ReadAgentAbsenceRequest) (*pb.ReadAgentAbsenceResponse, error) {
	out, err := a.service.ReadAgentAbsence(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentId(), req.GetId())
	if err != nil {
		return nil, err
	}

	return &pb.ReadAgentAbsenceResponse{Item: out.MarshalProto()}, nil
}

func (a *AgentAbsence) SearchAgentAbsence(ctx context.Context, req *pb.SearchAgentAbsenceRequest) (*pb.SearchAgentAbsenceResponse, error) {
	search := &model.SearchItem{Page: req.GetPage(), Size: req.GetSize(), Sort: req.Sort}

	out, err := a.service.SearchAgentAbsence(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentId(), search)
	if err != nil {
		return nil, err
	}

	return &pb.SearchAgentAbsenceResponse{Items: marshalAbsenceBulkProto(out)}, nil
}

func (a *AgentAbsence) UpdateAgentAbsence(ctx context.Context, req *pb.UpdateAgentAbsenceRequest) (*pb.UpdateAgentAbsenceResponse, error) {
	out, err := a.service.UpdateAgentAbsence(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentId(), unmarshalAbsenceProto(req.GetItem()))
	if err != nil {
		return nil, err
	}

	return &pb.UpdateAgentAbsenceResponse{Item: out.MarshalProto()}, nil
}

func (a *AgentAbsence) DeleteAgentAbsence(ctx context.Context, req *pb.DeleteAgentAbsenceRequest) (*pb.DeleteAgentAbsenceResponse, error) {
	if err := a.service.DeleteAgentAbsence(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentId(), req.GetId()); err != nil {
		return nil, err
	}

	return &pb.DeleteAgentAbsenceResponse{Id: req.GetId()}, nil
}

func (a *AgentAbsence) CreateAgentsAbsences(ctx context.Context, req *pb.CreateAgentsAbsencesRequest) (*pb.CreateAgentsAbsencesResponse, error) {
	out, deleted, err := a.service.CreateAgentsAbsences(ctx, grpccontext.FromContext(ctx).SignedInUser, req.GetAgentIds(), unmarshalAbsenceRanges(req.GetItems()), req.GetDeleteShifts())
	if err != nil {
		return nil, err
	}

	return &pb.CreateAgentsAbsencesResponse{Items: marshalAgentsAbsences(out), DeletedShifts: marshalDeletedShifts(deleted)}, nil
}

func (a *AgentAbsence) SearchAgentsAbsences(ctx context.Context, req *pb.SearchAgentsAbsencesRequest) (*pb.SearchAgentsAbsencesResponse, error) {
	agents := &model.AgentSearch{SupervisorIDs: req.GetSupervisorId(), TeamIDs: req.GetTeamId(), SkillIDs: req.GetSkillId()}
	search := &model.SearchItem{
		Page:   req.GetPage(),
		Size:   req.GetSize(),
		Search: req.Q,
		Sort:   req.Sort,
		Date: &model.FilterBetween{
			From: model.DayStart(model.DateFromMillis(req.GetDate().GetFrom())),
			To:   model.DayStart(model.DateFromMillis(req.GetDate().GetTo())),
		},
	}

	out, next, err := a.service.SearchAgentsAbsences(ctx, grpccontext.FromContext(ctx).SignedInUser, agents, search)
	if err != nil {
		return nil, err
	}

	var total int64
	if len(out) > 0 {
		total = out[0].Total
	}

	return &pb.SearchAgentsAbsencesResponse{Items: marshalAgentsAbsences(out), Next: next, Total: total}, nil
}

func unmarshalAbsenceProto(in *pb.Absence) *model.Absence {
	return &model.Absence{
		DomainRecord: model.DomainRecord{
			ID: in.GetId(),
		},
		AbsentAt:    model.DateFromMillis(in.GetAbsentAt()),
		AbsenceType: model.AgentAbsenceType(in.GetTypeId()),
	}
}

func unmarshalAbsenceRanges(in []*pb.CreateAgentsAbsencesRequestAbsentType) []*model.AbsenceRange {
	out := make([]*model.AbsenceRange, 0, len(in))
	for _, r := range in {
		out = append(out, &model.AbsenceRange{
			From:        model.DateFromMillis(r.GetDateFrom()).Time,
			To:          model.DateFromMillis(r.GetDateTo()).Time,
			AbsenceType: model.AgentAbsenceType(r.GetTypeId()),
		})
	}

	return out
}

func marshalDeletedShifts(in []model.Violation) []*pb.DeletedShift {
	out := make([]*pb.DeletedShift, 0, len(in))
	for _, s := range in {
		out = append(out, &pb.DeletedShift{
			Id:       s.ShiftID,
			Agent:    &pb.LookupEntity{Id: s.AgentID},
			Schedule: s.Schedule.MarshalProto(),
			Date:     model.DateMillis(s.Date),
			StartAt:  s.StartAt.UnixMilli(),
			EndAt:    s.EndAt.UnixMilli(),
		})
	}

	return out
}

func marshalAgentsAbsences(in []*model.AgentAbsences) []*pb.AgentAbsences {
	out := make([]*pb.AgentAbsences, 0, len(in))
	for _, it := range in {
		out = append(out, it.MarshalProto())
	}

	return out
}

func marshalAbsenceBulkProto(in []*model.Absence) []*pb.Absence {
	out := make([]*pb.Absence, 0, len(in))
	for _, t := range in {
		out = append(out, t.MarshalProto())
	}

	return out
}
