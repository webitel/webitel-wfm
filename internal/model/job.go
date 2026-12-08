package model

import (
	"encoding/json"
	"strings"
	"time"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
)

type JobKind string

const (
	JobKindPlanning       JobKind = "planning"
	JobKindDailyAggregate JobKind = "daily_aggregate"
)

type JobState string

const (
	JobStateQueued   JobState = "queued"
	JobStateRunning  JobState = "running"
	JobStateDone     JobState = "done"
	JobStateFailed   JobState = "failed"
	JobStateCanceled JobState = "canceled"
)

type Job struct {
	ID                int64           `db:"id"`
	Kind              JobKind         `db:"kind"`
	State             JobState        `db:"state"`
	DomainID          *int64          `db:"domain_id"`
	WorkingScheduleID *int64          `db:"working_schedule_id"`
	CreatedBy         *int64          `db:"created_by"`
	CreatedIP         *string         `db:"created_ip"`
	CreatedAt         time.Time       `db:"created_at"`
	ScheduledFor      *time.Time      `db:"scheduled_for"`
	LockedBy          *string         `db:"locked_by"`
	LockedUntil       *time.Time      `db:"locked_until"`
	Attempts          int             `db:"attempts"`
	StartedAt         *time.Time      `db:"started_at"`
	FinishedAt        *time.Time      `db:"finished_at"`
	Error             *string         `db:"error"`
	ErrorCode         *string         `db:"error_code"`
	Result            json.RawMessage `db:"result"`
}

// PlanningJob is a schedule's planning job as the schedule shows it.
type PlanningJob struct {
	ID         int64       `json:"id"`
	State      JobState    `json:"state"`
	CreatedBy  *LookupItem `json:"created_by"`
	CreatedAt  time.Time   `json:"created_at"`
	FinishedAt *time.Time  `json:"finished_at"`
	ErrorCode  *string     `json:"error_code"`
}

func (j *PlanningJob) MarshalProto() *pb.PlanningJob {
	if j == nil {
		return nil
	}

	out := &pb.PlanningJob{
		Id:        j.ID,
		State:     pb.PlanningJobState(pb.PlanningJobState_value["PLANNING_JOB_STATE_"+strings.ToUpper(string(j.State))]),
		CreatedBy: j.CreatedBy.MarshalProto(),
		CreatedAt: j.CreatedAt.UnixMilli(),
	}

	if j.FinishedAt != nil {
		out.FinishedAt = j.FinishedAt.UnixMilli()
	}

	if j.ErrorCode != nil {
		out.ErrorCode = *j.ErrorCode
	}

	return out
}
