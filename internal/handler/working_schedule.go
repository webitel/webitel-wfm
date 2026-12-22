package handler

import (
	"context"
	"maps"
	"slices"

	"github.com/webitel/webitel-go-kit/pkg/errors"
	"github.com/webitel/webitel-go-kit/pkg/etag"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
	"github.com/webitel/webitel-wfm/infra/server/grpccontext"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/service"
)

// ErrWorkingScheduleEtag: a missing, malformed or foreign etag carries no usable
// version, so it is a bad request, not the version conflict.
var ErrWorkingScheduleEtag = errors.InvalidArgument("invalid input: the etag of this working schedule is required", errors.WithID("handler.working_schedule.etag"))

type WorkingSchedule struct {
	pb.UnimplementedWorkingScheduleServiceServer

	service service.WorkingScheduleManager
}

func NewWorkingSchedule(service service.WorkingScheduleManager) *WorkingSchedule {
	return &WorkingSchedule{
		service: service,
	}
}

func (w *WorkingSchedule) CreateWorkingSchedule(ctx context.Context, req *pb.CreateWorkingScheduleRequest) (*pb.CreateWorkingScheduleResponse, error) {
	s := grpccontext.FromContext(ctx)

	out, err := w.service.CreateWorkingSchedule(ctx, s.SignedInUser, unmarshalWorkingScheduleProto(req.GetItem()))
	if err != nil {
		return nil, err
	}

	return &pb.CreateWorkingScheduleResponse{Item: out.MarshalProto()}, nil
}

func (w *WorkingSchedule) ReadWorkingSchedule(ctx context.Context, req *pb.ReadWorkingScheduleRequest) (*pb.ReadWorkingScheduleResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()), options.WithFields(req.GetFields()))
	if err != nil {
		return nil, err
	}

	out, err := w.service.ReadWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	return &pb.ReadWorkingScheduleResponse{Item: out.MarshalProto()}, nil
}

func (w *WorkingSchedule) ReadWorkingScheduleForecast(ctx context.Context, req *pb.ReadWorkingScheduleForecastRequest) (*pb.ReadWorkingScheduleForecastResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	date := &model.FilterBetween{}
	if v := req.GetDate(); v != nil {
		date = &model.FilterBetween{
			From: model.TimestampFromMillis(v.GetFrom()),
			To:   model.TimestampFromMillis(v.GetTo()),
		}
	}

	items, err := w.service.ReadWorkingScheduleForecast(ctx, read, date)
	if err != nil {
		return nil, err
	}

	hours := marshalForecastHoursProto(items)

	return &pb.ReadWorkingScheduleForecastResponse{Hours: hours, Days: forecastDays(hours)}, nil
}

// forecastDays keeps for each day the most agents an hour of it needs; the procedure returns hours in any order.
func forecastDays(hours []*pb.ForecastHour) []*pb.ForecastDay {
	days := make(map[int64]int32, len(hours))
	for _, h := range hours {
		if agents, ok := days[h.GetDate()]; !ok || h.GetAgents() > agents {
			days[h.GetDate()] = h.GetAgents()
		}
	}

	out := make([]*pb.ForecastDay, 0, len(days))
	for _, date := range slices.Sorted(maps.Keys(days)) {
		out = append(out, &pb.ForecastDay{Date: date, Agents: days[date]})
	}

	return out
}

func (w *WorkingSchedule) ReadWorkingSchedulePlanned(ctx context.Context, req *pb.ReadWorkingSchedulePlannedRequest) (*pb.ReadWorkingSchedulePlannedResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	date := &model.FilterBetween{
		From: model.DayStart(model.DateFromMillis(req.GetDate().GetFrom())),
		To:   model.DayStart(model.DateFromMillis(req.GetDate().GetTo())),
	}

	slots, days, err := w.service.ReadWorkingSchedulePlanned(ctx, read, date)
	if err != nil {
		return nil, err
	}

	out := &pb.ReadWorkingSchedulePlannedResponse{
		Slots: make([]*pb.PlannedSlot, 0, len(slots)),
		Days:  make([]*pb.PlannedDay, 0, len(days)),
	}

	for _, s := range slots {
		out.Slots = append(out.Slots, &pb.PlannedSlot{StartAt: s.StartAt.UnixMilli(), Agents: s.Agents})
	}

	for _, d := range days {
		out.Days = append(out.Days, &pb.PlannedDay{Date: model.DateMillis(d.Date), Agents: d.Agents})
	}

	return out, nil
}

func (w *WorkingSchedule) SearchWorkingSchedule(ctx context.Context, req *pb.SearchWorkingScheduleRequest) (*pb.SearchWorkingScheduleResponse, error) {
	opts := []options.Option{
		options.WithPagination(req.GetPage(), req.GetSize()),
		options.WithSearch(req.GetQ()),
		options.WithFields(req.GetFields()),
		options.WithOrder(req.GetSort()),
	}

	search, err := options.NewSearch(ctx, opts...)
	if err != nil {
		return nil, err
	}

	states := make([]model.WorkingScheduleState, 0, len(req.GetState()))
	for _, s := range req.GetState() {
		states = append(states, model.WorkingScheduleState(s))
	}

	items, next, err := w.service.SearchWorkingSchedule(ctx, search, req.GetTeamId(), states)
	if err != nil {
		return nil, err
	}

	return &pb.SearchWorkingScheduleResponse{Items: marshalWorkingScheduleBulkProto(items), Next: next}, nil
}

func (w *WorkingSchedule) UpdateWorkingSchedule(ctx context.Context, req *pb.UpdateWorkingScheduleRequest) (*pb.UpdateWorkingScheduleResponse, error) {
	s := grpccontext.FromContext(ctx)
	in := unmarshalWorkingScheduleProto(req.GetItem())

	// Required here, not in the contract: the message is shared with create.
	ver, err := scheduleVersion(in.ID, req.GetItem().GetEtag())
	if err != nil {
		return nil, err
	}

	in.Ver = ver

	out, err := w.service.UpdateWorkingSchedule(ctx, s.SignedInUser, in)
	if err != nil {
		return nil, err
	}

	return &pb.UpdateWorkingScheduleResponse{Item: out.MarshalProto()}, nil
}

func (w *WorkingSchedule) DeleteWorkingSchedule(ctx context.Context, req *pb.DeleteWorkingScheduleRequest) (*pb.DeleteWorkingScheduleResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	id, err := w.service.DeleteWorkingSchedule(ctx, read)
	if err != nil {
		return nil, err
	}

	return &pb.DeleteWorkingScheduleResponse{Id: id}, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleAddAgents(ctx context.Context, req *pb.UpdateWorkingScheduleAddAgentsRequest) (*pb.UpdateWorkingScheduleAddAgentsResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	agents := make([]int64, 0, len(req.GetAgents()))
	for _, agent := range req.GetAgents() {
		agents = append(agents, agent.GetId())
	}

	items, err := w.service.UpdateWorkingScheduleAddAgents(ctx, read, agents)
	if err != nil {
		return nil, err
	}

	out := make([]*pb.LookupEntity, 0, len(items))
	for _, item := range items {
		out = append(out, item.MarshalProto())
	}

	return &pb.UpdateWorkingScheduleAddAgentsResponse{Agents: out}, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleRemoveAgents(ctx context.Context, req *pb.UpdateWorkingScheduleRemoveAgentsRequest) (*pb.UpdateWorkingScheduleRemoveAgentsResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	if err := w.service.UpdateWorkingScheduleRemoveAgents(ctx, read, req.GetAgentId()); err != nil {
		return nil, err
	}

	return &pb.UpdateWorkingScheduleRemoveAgentsResponse{}, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleBlockOutsideActivity(ctx context.Context, req *pb.UpdateWorkingScheduleBlockOutsideActivityRequest) (*pb.UpdateWorkingScheduleBlockOutsideActivityResponse, error) {
	ver, err := scheduleVersion(req.GetId(), req.GetEtag())
	if err != nil {
		return nil, err
	}

	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	out, err := w.service.UpdateWorkingScheduleBlockOutsideActivity(ctx, read, ver, req.GetBlockOutsideActivity())
	if err != nil {
		return nil, err
	}

	return &pb.UpdateWorkingScheduleBlockOutsideActivityResponse{Item: out.MarshalProto()}, nil
}

func (w *WorkingSchedule) UpdateWorkingScheduleState(ctx context.Context, req *pb.UpdateWorkingScheduleStateRequest) (*pb.UpdateWorkingScheduleStateResponse, error) {
	ver, err := scheduleVersion(req.GetId(), req.GetEtag())
	if err != nil {
		return nil, err
	}

	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	out, filled, err := w.service.UpdateWorkingScheduleState(ctx, read, ver, model.WorkingScheduleState(req.GetState().Number()), req.FillDaysOff)
	if err != nil {
		return nil, err
	}

	return &pb.UpdateWorkingScheduleStateResponse{Item: out.MarshalProto(), FilledDays: filled}, nil
}

func (w *WorkingSchedule) PlanWorkingSchedule(ctx context.Context, req *pb.PlanWorkingScheduleRequest) (*pb.PlanWorkingScheduleResponse, error) {
	ver, err := scheduleVersion(req.GetId(), req.GetEtag())
	if err != nil {
		return nil, err
	}

	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	out, err := w.service.PlanWorkingSchedule(ctx, read, ver)
	if err != nil {
		return nil, err
	}

	return &pb.PlanWorkingScheduleResponse{Job: out.MarshalProto()}, nil
}

func (w *WorkingSchedule) CancelWorkingSchedulePlanning(ctx context.Context, req *pb.CancelWorkingSchedulePlanningRequest) (*pb.CancelWorkingSchedulePlanningResponse, error) {
	read, err := options.NewRead(ctx, options.WithID(req.GetId()))
	if err != nil {
		return nil, err
	}

	out, err := w.service.CancelWorkingSchedulePlanning(ctx, read)
	if err != nil {
		return nil, err
	}

	return &pb.CancelWorkingSchedulePlanningResponse{Job: out.MarshalProto()}, nil
}

// scheduleVersion is the version in the etag of schedule id; any other etag is a bad request, not a conflict.
func scheduleVersion(id int64, tag string) (int32, error) {
	t, err := etag.ExpectEtag(etag.EtagWorkingSchedule, tag)
	if err != nil || t.GetOid() != id {
		return 0, errors.Wrap(ErrWorkingScheduleEtag, errors.WithCause(err))
	}

	return t.GetVer(), nil
}

func unmarshalWorkingScheduleProto(in *pb.WorkingSchedule) *model.WorkingSchedule {
	skills := make([]*model.LookupItem, 0, len(in.GetExtraSkills()))
	for _, skill := range in.GetExtraSkills() {
		skills = append(skills, &model.LookupItem{ID: skill.GetId()})
	}

	agents := make([]*model.LookupItem, 0, len(in.GetAgents()))
	for _, agent := range in.GetAgents() {
		agents = append(agents, &model.LookupItem{ID: agent.GetId()})
	}

	// An empty time scale is the whole day.
	endTime := in.GetEndTimeAt()
	if in.GetStartTimeAt() == 0 && endTime == 0 {
		endTime = 1440
	}

	return &model.WorkingSchedule{
		DomainRecord:         model.DomainRecord{ID: in.GetId()},
		Name:                 in.GetName(),
		Team:                 model.LookupItem{ID: in.GetTeam().GetId()},
		Calendar:             model.LookupItem{ID: in.GetCalendar().GetId()},
		StartDateAt:          model.DateFromMillis(in.GetStartDateAt()),
		EndDateAt:            model.DateFromMillis(in.GetEndDateAt()),
		StartTimeAt:          in.GetStartTimeAt(),
		EndTimeAt:            endTime,
		ExtraSkills:          skills,
		BlockOutsideActivity: in.GetBlockOutsideActivity(),
		Agents:               agents,
	}
}

func marshalWorkingScheduleBulkProto(in []*model.WorkingSchedule) []*pb.WorkingSchedule {
	out := make([]*pb.WorkingSchedule, 0, len(in))
	for _, i := range in {
		out = append(out, i.MarshalProto())
	}

	return out
}
