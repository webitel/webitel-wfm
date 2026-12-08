package model

import (
	"testing"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
)

// The contract's states are the table's, by name.
func TestPlanningJobStateProto(t *testing.T) {
	for state, want := range map[JobState]pb.PlanningJobState{
		JobStateQueued:   pb.PlanningJobState_PLANNING_JOB_STATE_QUEUED,
		JobStateRunning:  pb.PlanningJobState_PLANNING_JOB_STATE_RUNNING,
		JobStateDone:     pb.PlanningJobState_PLANNING_JOB_STATE_DONE,
		JobStateFailed:   pb.PlanningJobState_PLANNING_JOB_STATE_FAILED,
		JobStateCanceled: pb.PlanningJobState_PLANNING_JOB_STATE_CANCELED,
	} {
		if got := (&PlanningJob{State: state}).MarshalProto().GetState(); got != want {
			t.Errorf("%s: %s, want %s", state, got, want)
		}
	}
}
