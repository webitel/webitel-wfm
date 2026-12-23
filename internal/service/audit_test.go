package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/mock"

	enginepb "buf.build/gen/go/webitel/engine/protocolbuffers/go"

	"github.com/webitel/webitel-go-kit/infra/webitel/logger"
	"github.com/webitel/webitel-go-kit/pkg/errors"

	storagemocks "github.com/webitel/webitel-wfm/gen/go/mocks/internal_/storage"
	"github.com/webitel/webitel-wfm/internal/model"
	"github.com/webitel/webitel-wfm/internal/model/options"
	"github.com/webitel/webitel-wfm/internal/storage"
)

type published struct {
	exchange, key string
	body          []byte
}

type fakePublisher struct {
	sent []published
	err  error
}

func (f *fakePublisher) Publish(_ context.Context, exchange, key string, body []byte, _ amqp.Table) error {
	f.sent = append(f.sent, published{exchange: exchange, key: key, body: body})

	return f.err
}

type auditMessage struct {
	RequiredFields struct {
		UserID int    `json:"userId"` //nolint:tagliatelle // the logger wire format
		UserIP string `json:"userIp"` //nolint:tagliatelle // the logger wire format
		Action string `json:"action"`
	} `json:"requiredFields"` //nolint:tagliatelle // the logger wire format
	Records []struct {
		ID       string          `json:"id"`
		NewState json.RawMessage `json:"newState"` //nolint:tagliatelle // the logger wire format
	} `json:"records"`
}

func newTestAudit(t *testing.T, pub *fakePublisher) *Audit {
	t.Helper()

	cli, err := logger.New(pub)
	if err != nil {
		t.Fatal(err)
	}

	return NewAudit(cli, slog.New(slog.DiscardHandler))
}

// checkMessage wants one message to the logger exchange under the domain and class, from user 1 at 10.0.0.1, and
// returns its records as "id" with "+" when the record carries a state.
func checkMessage(t *testing.T, pub *fakePublisher, key, action string) auditMessage {
	t.Helper()

	if len(pub.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(pub.sent))
	}

	if got := pub.sent[0]; got.exchange != logger.Exchange || got.key != key {
		t.Fatalf("sent to %s %s, want %s %s", got.exchange, got.key, logger.Exchange, key)
	}

	var msg auditMessage
	if err := json.Unmarshal(pub.sent[0].body, &msg); err != nil {
		t.Fatal(err)
	}

	if f := msg.RequiredFields; f.UserID != 1 || f.UserIP != "10.0.0.1" || f.Action != action {
		t.Errorf("author and action = %+v, want user 1 from 10.0.0.1, %s", f, action)
	}

	return msg
}

func recordIDs(msg auditMessage) []string {
	out := make([]string, 0, len(msg.Records))
	for _, r := range msg.Records {
		if len(r.NewState) > 0 && string(r.NewState) != "null" {
			out = append(out, r.ID+"+")
		} else {
			out = append(out, r.ID)
		}
	}

	return out
}

func signedInFrom() (context.Context, *model.SignedInUser) {
	ctx, user := signedIn()
	user.IP = "10.0.0.1"

	return ctx, user
}

// scheduleAuditStore is schedule 5 of agents 3, 7 and 8; adding agent 10 answers with all four.
type scheduleAuditStore struct {
	storage.WorkingScheduleManager
}

func (scheduleAuditStore) ReadWorkingSchedule(context.Context, *options.Read) (*model.WorkingSchedule, error) {
	return &model.WorkingSchedule{
		DomainRecord: model.DomainRecord{ID: 5},
		Team:         model.LookupItem{ID: 9},
		Agents:       []*model.LookupItem{{ID: 3}, {ID: 7}, {ID: 8}},
	}, nil
}

func (scheduleAuditStore) DeleteWorkingSchedule(context.Context, *options.Read) (int64, error) {
	return 5, nil
}

func (scheduleAuditStore) DeactivatedAgents(context.Context, int64, []int64) ([]int64, error) {
	return nil, nil
}

func (scheduleAuditStore) UpdateWorkingScheduleAddAgents(context.Context, *options.Read, []int64) ([]*model.LookupItem, error) {
	return []*model.LookupItem{{ID: 3}, {ID: 7}, {ID: 8}, {ID: 10}}, nil
}

func (scheduleAuditStore) UpdateWorkingScheduleRemoveAgents(context.Context, *options.Read, []int64) error {
	return nil
}

func (scheduleAuditStore) UpdateWorkingScheduleBlockOutsideActivity(context.Context, *options.Read, int32, bool) (*model.WorkingSchedule, error) {
	return &model.WorkingSchedule{DomainRecord: model.DomainRecord{ID: 5}}, nil
}

func (scheduleAuditStore) UpdateWorkingScheduleState(context.Context, *options.Read, int32, model.WorkingScheduleState, *bool) (*model.WorkingSchedule, int32, error) {
	return &model.WorkingSchedule{DomainRecord: model.DomainRecord{ID: 5}}, 0, nil
}

func (scheduleAuditStore) PlanWorkingSchedule(context.Context, *options.Read, int32) (*model.PlanningJob, error) {
	return &model.PlanningJob{ID: 45}, nil
}

func (scheduleAuditStore) CancelWorkingSchedulePlanning(context.Context, *options.Read) (*model.PlanningJob, error) {
	return &model.PlanningJob{ID: 45}, nil
}

// Agents and planning runs share the schedules' class, so their ids carry the schedule. A delete keeps the last state;
// only the agents a request names are logged, and of the removed ones only those the schedule had.
func TestWorkingScheduleChangesAreLogged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		agents  []int64
		call    func(context.Context, *WorkingSchedule, *options.Read) error
		action  string
		records []string
	}{
		{name: "delete", action: "delete", records: []string{"5+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, err := s.DeleteWorkingSchedule(ctx, read)

			return err
		}},
		{name: "add agents", agents: []int64{10}, action: "create", records: []string{"5/agents/10+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, err := s.UpdateWorkingScheduleAddAgents(ctx, read, []int64{10})

			return err
		}},
		{name: "remove agents", agents: []int64{7, 11}, action: "delete", records: []string{"5/agents/7+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			return s.UpdateWorkingScheduleRemoveAgents(ctx, read, []int64{7, 11})
		}},
		{name: "block outside activity", action: "update", records: []string{"5+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, err := s.UpdateWorkingScheduleBlockOutsideActivity(ctx, read, 1, true)

			return err
		}},
		{name: "state", action: "update", records: []string{"5+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, _, err := s.UpdateWorkingScheduleState(ctx, read, 1, model.WorkingScheduleStateActive, nil)

			return err
		}},
		{name: "plan", action: "create", records: []string{"5/planning/45+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, err := s.PlanWorkingSchedule(ctx, read, 1)

			return err
		}},
		{name: "cancel planning", action: "update", records: []string{"5/planning/45+"}, call: func(ctx context.Context, s *WorkingSchedule, read *options.Read) error {
			_, err := s.CancelWorkingSchedulePlanning(ctx, read)

			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := signedInFrom()
			pub := &fakePublisher{}
			eng := newEngine(t, &fakeEngine{agents: tc.agents, team: &enginepb.AgentTeam{Id: 9, ForecastCalculation: &enginepb.Lookup{Id: 3}}})

			read, err := options.NewRead(ctx, options.WithID(5))
			if err != nil {
				t.Fatal(err)
			}

			if err := tc.call(ctx, NewWorkingSchedule(scheduleAuditStore{}, eng, nil, newTestAudit(t, pub)), read); err != nil {
				t.Fatal(err)
			}

			if got := recordIDs(checkMessage(t, pub, "logger.2.working_schedules", tc.action)); !slices.Equal(got, tc.records) {
				t.Errorf("records = %v, want %v", got, tc.records)
			}
		})
	}
}

// shiftAuditStore answers the template write with the cells of agents 1 and 2.
type shiftAuditStore struct {
	templateStore
}

func (*shiftAuditStore) UpdateShift(context.Context, *model.SignedInUser, int64, int64, int32, *model.Shift) (*model.AgentScheduleShift, error) {
	return &model.AgentScheduleShift{DomainRecord: model.DomainRecord{ID: 991}}, nil
}

func (*shiftAuditStore) DeleteShift(context.Context, *model.SignedInUser, int64, int64, int32) (int64, error) {
	return 991, nil
}

func TestShiftChangesAreLogged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		call    func(context.Context, *model.SignedInUser, *AgentWorkingSchedule) error
		action  string
		records []string
	}{
		{name: "update", action: "update", records: []string{"7/shifts/991+"}, call: func(ctx context.Context, user *model.SignedInUser, s *AgentWorkingSchedule) error {
			_, err := s.UpdateShift(ctx, user, 7, 991, 1, &model.Shift{})

			return err
		}},
		{name: "delete", action: "delete", records: []string{"7/shifts/991"}, call: func(ctx context.Context, user *model.SignedInUser, s *AgentWorkingSchedule) error {
			_, err := s.DeleteShift(ctx, user, 7, 991, 1)

			return err
		}},
		{name: "template", action: "update", records: []string{"7/agents/1+", "7/agents/2+"}, call: func(ctx context.Context, user *model.SignedInUser, s *AgentWorkingSchedule) error {
			_, _, err := s.CreateAgentsWorkingScheduleShifts(ctx, user, 7, &model.WeekTemplate{Agents: []int64{1, 2}, From: periodStart, To: periodEnd})

			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, user := signedInFrom()
			pub := &fakePublisher{}
			store := &shiftAuditStore{templateStore{shiftStore: shiftStore{agents: []*model.AgentWorkingSchedule{
				{Agent: model.LookupItem{ID: 1}}, {Agent: model.LookupItem{ID: 2}},
			}}}}

			if err := tc.call(ctx, user, NewAgentWorkingSchedule(store, nil, nil, newTestAudit(t, pub))); err != nil {
				t.Fatal(err)
			}

			if got := recordIDs(checkMessage(t, pub, "logger.2.working_schedules", tc.action)); !slices.Equal(got, tc.records) {
				t.Errorf("records = %v, want %v", got, tc.records)
			}
		})
	}
}

// Each absence is logged with its agent, a delete with the last state. A broker that is down does not fail the write,
// and a request that came without an address is not logged: the logger stores it as inet.
func TestAbsenceChangesAreLogged(t *testing.T) {
	day := utcDate(2026, 11, 2)
	absence := func(id int64) *model.Absence {
		return &model.Absence{DomainRecord: model.DomainRecord{ID: id}, AbsentAt: pgtype.Date{Time: day, Valid: true}, AbsenceType: model.AgentAbsenceTypeVacation}
	}

	bulk := func(ctx context.Context, user *model.SignedInUser, st *storagemocks.MockAgentAbsenceManager, s *AgentAbsence) error {
		written := []*model.AgentAbsences{
			{Agent: model.LookupItem{ID: 3}, Absence: []*model.Absence{absence(11)}},
			{Agent: model.LookupItem{ID: 7}, Absence: []*model.Absence{absence(12), absence(13)}},
		}

		st.EXPECT().CreateAgentsAbsences(mock.Anything, user, []int64{3, 7}, mock.Anything, false).Return(written, nil, nil)
		_, _, err := s.CreateAgentsAbsences(ctx, user, []int64{3, 7}, []*model.AbsenceRange{{From: day, To: day, AbsenceType: model.AgentAbsenceTypeVacation}}, false)

		return err
	}

	for _, tc := range []struct {
		name    string
		agents  []int64
		noIP    bool
		broker  error
		call    func(context.Context, *model.SignedInUser, *storagemocks.MockAgentAbsenceManager, *AgentAbsence) error
		action  string
		records []string
	}{
		{name: "create", agents: []int64{3}, action: "create", records: []string{"11@3"}, call: func(ctx context.Context, user *model.SignedInUser, st *storagemocks.MockAgentAbsenceManager, s *AgentAbsence) error {
			st.EXPECT().CreateAgentAbsence(mock.Anything, user, int64(3), mock.Anything, false).Return(absence(11), nil, nil)
			_, _, err := s.CreateAgentAbsence(ctx, user, 3, absence(0), false)

			return err
		}},
		{name: "update", agents: []int64{3}, action: "update", records: []string{"11@3"}, call: func(ctx context.Context, user *model.SignedInUser, st *storagemocks.MockAgentAbsenceManager, s *AgentAbsence) error {
			st.EXPECT().UpdateAgentAbsence(mock.Anything, user, int64(3), mock.Anything).Return(absence(11), nil)
			_, err := s.UpdateAgentAbsence(ctx, user, 3, absence(11))

			return err
		}},
		{name: "delete", agents: []int64{3}, action: "delete", records: []string{"11@3"}, call: func(ctx context.Context, user *model.SignedInUser, st *storagemocks.MockAgentAbsenceManager, s *AgentAbsence) error {
			st.EXPECT().ReadAgentAbsence(mock.Anything, user, int64(3), int64(11)).Return(absence(11), nil)
			st.EXPECT().DeleteAgentAbsence(mock.Anything, user, int64(3), int64(11)).Return(nil)

			return s.DeleteAgentAbsence(ctx, user, 3, 11)
		}},
		{name: "bulk", agents: []int64{3, 7}, action: "create", records: []string{"11@3", "12@7", "13@7"}, call: bulk},
		{name: "broker down", agents: []int64{3, 7}, broker: errors.New("connection closed"), action: "create", records: []string{"11@3", "12@7", "13@7"}, call: bulk},
		{name: "no ip", agents: []int64{3, 7}, noIP: true, call: bulk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, user := signedInFrom()
			if tc.noIP {
				user.IP = ""
			}

			pub := &fakePublisher{err: tc.broker}
			st := storagemocks.NewMockAgentAbsenceManager(t)

			if err := tc.call(ctx, user, st, NewAgentAbsence(st, newTestAudit(t, pub), newEngine(t, &fakeEngine{agents: tc.agents}))); err != nil {
				t.Fatalf("write: %v, want none", err)
			}

			if tc.noIP {
				if len(pub.sent) > 0 {
					t.Errorf("sent %d messages, want none", len(pub.sent))
				}

				return
			}

			msg := checkMessage(t, pub, "logger.2.agent_absences", tc.action)

			got := make([]string, 0, len(msg.Records))
			for _, r := range msg.Records {
				var state model.AgentAbsences
				if err := json.Unmarshal(r.NewState, &state); err != nil || len(state.Absence) != 1 {
					t.Fatalf("state of %s = %s, want the agent with its absence", r.ID, r.NewState)
				}

				got = append(got, fmt.Sprintf("%s@%d", r.ID, state.Agent.ID))
			}

			if !slices.Equal(got, tc.records) {
				t.Errorf("records = %v, want %v", got, tc.records)
			}
		})
	}
}
