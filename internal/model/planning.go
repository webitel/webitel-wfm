package model

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// PlanningInput is what a planning job reads of its schedule.
type PlanningInput struct {
	Team     int64     `db:"team_id"`
	Forecast int64     `db:"forecast_calculation_id"` // the team's; 0 = none
	Start    time.Time `db:"start_date_at"`
	End      time.Time `db:"end_date_at"`
	Calendar *ScheduleCalendar
	Holidays []time.Time
	Agents   []*PlanningAgent
}

// PlanningAgent is an active agent of the schedule with their working conditions.
type PlanningAgent struct {
	ID               int64                `db:"id"`
	WorkdayHours     *float64             `db:"workday_hours"`
	WorkdaysPerMonth *int32               `db:"workdays_per_month"`
	Template         []ShiftTemplateTime  `db:"template"`
	Pauses           []PauseTemplateCause `db:"pauses"` // the agent's own pause template, else their working condition's
	Absences         []time.Time          `db:"absences"`
	Busy             []BusyShift          `db:"busy"`
}

// BusyShift is the agent's shift in another active schedule; its working date is taken there.
type BusyShift struct {
	Date  pgtype.Date `json:"date"`
	Start time.Time   `json:"start"`
	End   time.Time   `json:"end"`
}
