package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/webitel/webitel-go-kit/infra/webitel/logger"

	"github.com/webitel/webitel-wfm/internal/model"
)

// Object classes of the change log, as the logger service and its configs in Admin name them.
const (
	auditSchedules = "working_schedules"
	auditAbsences  = "agent_absences"
)

// Audit publishes the change log of schedules and absences to the logger service once a change has committed.
type Audit struct {
	cli *logger.Client
	log *slog.Logger
}

func NewAudit(cli *logger.Client, log *slog.Logger) *Audit {
	return &Audit{cli: cli, log: log}
}

// publish never fails the request, because the change has already committed: a record it could not send is logged.
// A nil Audit publishes nothing.
func (a *Audit) publish(ctx context.Context, user *model.SignedInUser, objClass string, action logger.Action, records ...*logger.Record) {
	if a == nil || len(records) == 0 {
		return
	}

	msg := &logger.Message{
		RequiredFields: logger.RequiredFields{UserID: int(user.ID), UserIP: user.IP, Date: time.Now().Unix(), Action: action.String()},
		Records:        records,
	}

	// A client that went away after the commit must not take the record with it.
	if _, err := a.cli.Send(context.WithoutCancel(ctx), user.DomainID, objClass, msg); err != nil {
		a.log.WarnContext(ctx, "change log not published", "err", err, "objclass", objClass, "action", action.String(), "records", len(records))
	}
}

func scheduleRecord(scheduleID int64, state any) *logger.Record {
	return &logger.Record{ID: strconv.FormatInt(scheduleID, 10), NewState: state}
}

// Agents, shifts and planning runs share the schedules' class, so their ids carry the schedule and the kind.
func scheduleItemRecord(scheduleID int64, kind string, id int64, state any) *logger.Record {
	return &logger.Record{ID: fmt.Sprintf("%d/%s/%d", scheduleID, kind, id), NewState: state}
}

// agentRecords are the schedule's agents the request named: the schedule answers with all of them.
func agentRecords(scheduleID int64, agents []*model.LookupItem, named []int64) []*logger.Record {
	var records []*logger.Record

	for _, agent := range agents {
		if slices.Contains(named, agent.ID) {
			records = append(records, scheduleItemRecord(scheduleID, "agents", agent.ID, agent))
		}
	}

	return records
}

func absenceRecord(agent model.LookupItem, absence *model.Absence) *logger.Record {
	return &logger.Record{ID: strconv.FormatInt(absence.ID, 10), NewState: &model.AgentAbsences{Agent: agent, Absence: []*model.Absence{absence}}}
}
