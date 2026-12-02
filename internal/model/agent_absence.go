package model

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	pb "github.com/webitel/webitel-wfm/gen/go/api/wfm"
)

type AgentAbsenceType int32

const (
	AgentAbsenceTypeUnspecified AgentAbsenceType = iota
	AgentAbsenceTypeDayOff
	AgentAbsenceTypeVacation
	AgentAbsenceTypeSickDay
)

func (s AgentAbsenceType) String() string {
	return []string{"unspecified", "dayoff", "vacation", "sickday"}[s]
}

type Absence struct {
	DomainRecord

	AbsentAt    pgtype.Date      `json:"absent_at" db:"absent_at,json"`
	AbsenceType AgentAbsenceType `json:"absence_type_id" db:"absence_type_id"`
}

// AbsenceRange is an absence over the dates From to To, at 00:00 UTC and both included.
type AbsenceRange struct {
	From, To    time.Time
	AbsenceType AgentAbsenceType
}

func (a *Absence) MarshalProto() *pb.Absence {
	return &pb.Absence{
		Id:        a.ID,
		DomainId:  a.DomainID,
		TypeId:    pb.AbsenceType(a.AbsenceType),
		AbsentAt:  DateMillis(a.AbsentAt),
		CreatedAt: a.CreatedAt.Time.UnixMilli(),
		CreatedBy: a.CreatedBy.MarshalProto(),
		UpdatedAt: a.UpdatedAt.Time.UnixMilli(),
		UpdatedBy: a.UpdatedBy.MarshalProto(),
	}
}

type AgentAbsences struct {
	Agent   LookupItem `json:"agent" db:"agent,json"`
	Absence []*Absence `json:"absence" db:"absence,json"`

	// Total is the number of agents that match the search, on all pages.
	Total int64 `json:"-" db:"total"`
}

func (a *AgentAbsences) MarshalProto() *pb.AgentAbsences {
	absences := make([]*pb.Absence, 0, len(a.Absence))
	for _, absence := range a.Absence {
		absences = append(absences, absence.MarshalProto())
	}

	return &pb.AgentAbsences{
		Agent:    a.Agent.MarshalProto(),
		Absences: absences,
	}
}
