package handler

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
	"github.com/webitel/webitel-wfm/infra/server/grpccontext"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/service"
)

type ForecastCalculation struct {
	pb.UnimplementedForecastCalculationServiceServer

	service service.ForecastCalculationManager
}

func NewForecastCalculation(service service.ForecastCalculationManager) *ForecastCalculation {
	return &ForecastCalculation{
		service: service,
	}
}

func (f *ForecastCalculation) CreateForecastCalculation(ctx context.Context, req *pb.CreateForecastCalculationRequest) (*pb.CreateForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)

	out, err := f.service.CreateForecastCalculation(ctx, s.SignedInUser, unmarshalForecastCalculationProto(req.GetItem()))
	if err != nil {
		return nil, err
	}

	return &pb.CreateForecastCalculationResponse{Item: out.MarshalProto()}, nil
}

func (f *ForecastCalculation) ReadForecastCalculation(ctx context.Context, req *pb.ReadForecastCalculationRequest) (*pb.ReadForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)

	out, err := f.service.ReadForecastCalculation(ctx, s.SignedInUser, &model.SearchItem{ID: req.GetId(), Fields: req.GetFields()})
	if err != nil {
		return nil, err
	}

	return &pb.ReadForecastCalculationResponse{Item: out.MarshalProto()}, nil
}

func (f *ForecastCalculation) SearchForecastCalculation(ctx context.Context, req *pb.SearchForecastCalculationRequest) (*pb.SearchForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)
	search := &model.SearchItem{
		Page:   req.GetPage(),
		Size:   req.GetSize(),
		Search: req.Q,
		Sort:   req.Sort,
		Fields: req.GetFields(),
	}

	items, next, err := f.service.SearchForecastCalculation(ctx, s.SignedInUser, search)
	if err != nil {
		return nil, err
	}

	return &pb.SearchForecastCalculationResponse{Items: marshalForecastCalculationBulkProto(items), Next: next}, nil
}

func (f *ForecastCalculation) UpdateForecastCalculation(ctx context.Context, req *pb.UpdateForecastCalculationRequest) (*pb.UpdateForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)

	out, err := f.service.UpdateForecastCalculation(ctx, s.SignedInUser, unmarshalForecastCalculationProto(req.GetItem()))
	if err != nil {
		return nil, err
	}

	return &pb.UpdateForecastCalculationResponse{Item: out.MarshalProto()}, nil
}

func (f *ForecastCalculation) DeleteForecastCalculation(ctx context.Context, req *pb.DeleteForecastCalculationRequest) (*pb.DeleteForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)

	id, err := f.service.DeleteForecastCalculation(ctx, s.SignedInUser, req.GetId())
	if err != nil {
		return nil, err
	}

	return &pb.DeleteForecastCalculationResponse{Id: id}, nil
}

func (f *ForecastCalculation) ExecuteForecastCalculation(ctx context.Context, req *pb.ExecuteForecastCalculationRequest) (*pb.ExecuteForecastCalculationResponse, error) {
	s := grpccontext.FromContext(ctx)
	date := &model.FilterBetween{
		From: model.TimestampFromMillis(req.GetDate().GetFrom()),
		To:   model.TimestampFromMillis(req.GetDate().GetTo()),
	}

	out, total, err := f.service.PreviewForecastCalculation(ctx, s.SignedInUser, unmarshalForecastCalculationProto(req.GetItem()), req.GetTeamId(), date, req.GetTimeZone(), int(req.GetSize()))
	if err != nil {
		return nil, err
	}

	return &pb.ExecuteForecastCalculationResponse{Items: marshalForecastHoursProto(out), Total: int64(total)}, nil
}

func unmarshalForecastCalculationProto(in *pb.ForecastCalculation) *model.ForecastCalculation {
	return &model.ForecastCalculation{
		DomainRecord: model.DomainRecord{ID: in.GetId()},
		Name:         in.GetName(),
		Description:  in.Description,
		Procedure:    in.GetProcedure(),
		Args:         in.GetArgs(),
	}
}

func marshalForecastCalculationBulkProto(in []*model.ForecastCalculation) []*pb.ForecastCalculation {
	out := make([]*pb.ForecastCalculation, 0, len(in))
	for _, i := range in {
		out = append(out, i.MarshalProto())
	}

	return out
}

// marshalForecastHoursProto takes hours already in their zone, so the date is the day there.
func marshalForecastHoursProto(in []*model.ForecastCalculationResult) []*pb.ForecastHour {
	out := make([]*pb.ForecastHour, 0, len(in))
	for _, i := range in {
		out = append(out, &pb.ForecastHour{
			Date:    model.DateMillis(pgtype.Date{Time: i.Timestamp.Time, Valid: true}),
			StartAt: i.Timestamp.Time.UnixMilli(),
			Agents:  *i.Agents,
		})
	}

	return out
}
