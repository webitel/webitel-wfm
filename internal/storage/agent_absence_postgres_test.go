package storage

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"

	"github.com/webitel/webitel-wfm/internal/model"
)

func TestSearchAgentsAbsencesOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, `
INSERT INTO directory.wbt_domain (dc, name) VALUES (1, 'domain'), (2, 'other');
INSERT INTO directory.wbt_user (id, dc, name, username, deleted_at)
VALUES (1, 1, 'bohdan', 'b', NULL), (2, 1, NULL, 'anna', NULL), (3, 1, 'celine', 'c', NULL), (4, 2, 'other', 'o', NULL),
       (5, 1, 'dmytro', 'd', NULL), (6, 1, 'ada', 'e', now());
INSERT INTO call_center.cc_agent (id, domain_id, user_id) VALUES (1, 1, 1), (2, 1, 2), (3, 1, 3), (4, 2, 4), (5, 1, 5), (6, 1, 1), (7, 1, 6);
INSERT INTO wfm.agent_absence (domain_id, created_by, updated_by, absent_at, agent_id, absence_type_id)
VALUES (1, 1, 1, '2026-11-08', 1, 2), (1, 1, 1, '2026-11-02', 1, 1), (1, 1, 1, '2026-11-09', 1, 3),
       (1, 1, 1, '2026-11-01', 2, 3), (1, 1, 1, '2026-11-05', 3, 3), (2, 4, 4, '2026-11-05', 4, 1);`)

	user := &model.SignedInUser{ID: 1, DomainID: 1}
	day := func(s string) pgtype.Timestamp {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}

		return pgtype.Timestamp{Time: d, Valid: true}
	}

	ptr := func(s string) *string { return &s }

	cases := []struct {
		name   string
		search model.SearchItem
		want   []string
		total  int64
	}{
		{
			name:   "every agent given, with the absences of the period",
			search: model.SearchItem{},
			want:   []string{"2 anna:", "1 bohdan: 2026-11-02 dayoff, 2026-11-08 vacation", "6 bohdan:", "3 celine: 2026-11-05 sickday"},
			total:  4,
		},
		{
			name:   "by name descending",
			search: model.SearchItem{Sort: ptr("-name")},
			want:   []string{"3 celine: 2026-11-05 sickday", "1 bohdan: 2026-11-02 dayoff, 2026-11-08 vacation", "6 bohdan:", "2 anna:"},
			total:  4,
		},
		{
			name:   "the first page and a row past it",
			search: model.SearchItem{Size: 2},
			want:   []string{"2 anna:", "1 bohdan: 2026-11-02 dayoff, 2026-11-08 vacation", "6 bohdan:"},
			total:  4,
		},
		{
			name:   "the second page",
			search: model.SearchItem{Size: 2, Page: 2},
			want:   []string{"6 bohdan:", "3 celine: 2026-11-05 sickday"},
			total:  4,
		},
		{
			name:   "searched by name",
			search: model.SearchItem{Search: ptr("BO*")},
			want:   []string{"1 bohdan: 2026-11-02 dayoff, 2026-11-08 vacation", "6 bohdan:"},
			total:  2,
		},
		{
			name:   "an empty search is no search",
			search: model.SearchItem{Search: ptr("")},
			want:   []string{"2 anna:", "1 bohdan: 2026-11-02 dayoff, 2026-11-08 vacation", "6 bohdan:", "3 celine: 2026-11-05 sickday"},
			total:  4,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.search.Date = &model.FilterBetween{From: day("2026-11-02"), To: day("2026-11-08")}

			// 4 is another domain's agent, 5 is not among the agents given, 7 is deactivated.
			items, err := NewAgentAbsence(db).SearchAgentsAbsences(context.Background(), user, []int64{1, 2, 3, 4, 6, 7}, &c.search)
			if err != nil {
				t.Fatal(err)
			}

			got := make([]string, 0, len(items))
			for _, it := range items {
				days := make([]string, 0, len(it.Absence))
				for _, ab := range it.Absence {
					if ab.ID == 0 || !ab.CreatedAt.Valid {
						t.Errorf("agent %d: absence read without its id or creation time: %+v", it.Agent.ID, ab)
					}

					days = append(days, ab.AbsentAt.Time.Format(time.DateOnly)+" "+ab.AbsenceType.String())
				}

				got = append(got, strings.TrimSpace(fmt.Sprintf("%d %s: %s", it.Agent.ID, *it.Agent.Name, strings.Join(days, ", "))))

				if it.Total != c.total {
					t.Errorf("agent %d: total %d, want %d", it.Agent.ID, it.Total, c.total)
				}
			}

			if !slices.Equal(got, c.want) {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

// Agent 1 works in the active schedule 2 on the 10th (with a pause) and the 15th, in the draft 3 on the 12th, and in the
// archived 4 on the 20th (shift 5).
const absenceSeed = shiftSeed + `
INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, schedule_at, start_at, end_at)
VALUES (1, 1, 5, '2026-11-20', '2026-11-20 09:00+02', '2026-11-20 17:00+02');
INSERT INTO wfm.agent_working_schedule_pause (domain_id, created_by, agent_working_schedule_id, pause_cause_id, start_at, end_at)
VALUES (1, 1, 1, 1, '2026-11-10 12:00+02', '2026-11-10 13:00+02');`

func absenceOn(t *testing.T, date string, kind model.AgentAbsenceType) *model.Absence {
	t.Helper()

	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		t.Fatal(err)
	}

	return &model.Absence{AbsentAt: pgtype.Date{Time: d, Valid: true}, AbsenceType: kind}
}

func absencesOf(t *testing.T, conn *pgx.Conn, agent int64) []string {
	t.Helper()

	rows, err := conn.Query(context.Background(), "SELECT absent_at::text || ' ' || absence_type_id FROM wfm.agent_absence WHERE agent_id = $1 ORDER BY absent_at", agent)
	if err != nil {
		t.Fatal(err)
	}

	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func shiftsOf(vs []model.Violation) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, fmt.Sprintf("%d %s shift %d of %s %s", v.AgentID, v.Date.Time.Format(time.DateOnly), v.ShiftID, *v.Schedule.Name, v.Reason))
	}

	return out
}

func TestCreateAgentsAbsencesReplaceTheDayOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, absenceSeed)
	user := &model.SignedInUser{ID: 1, DomainID: 1}

	var before int64
	if err := conn.QueryRow(context.Background(), "SELECT id FROM wfm.agent_absence WHERE agent_id = 2").Scan(&before); err != nil {
		t.Fatal(err)
	}

	days := []*model.Absence{absenceOn(t, "2026-11-02", model.AgentAbsenceTypeSickDay), absenceOn(t, "2026-11-11", model.AgentAbsenceTypeVacation)}

	out, deleted, err := NewAgentAbsence(db).CreateAgentsAbsences(context.Background(), user, []int64{1, 2}, days, false)
	if err != nil {
		t.Fatalf("%v %v", err, violationsOf(err))
	}

	if len(deleted) != 0 || len(out) != 2 || out[0].Agent.ID != 1 || out[1].Agent.ID != 2 || len(out[0].Absence) != 2 || len(out[1].Absence) != 2 {
		t.Fatalf("out = %+v, deleted = %v; want both agents with both days and nothing deleted", out, deleted)
	}

	for agent, want := range map[int64][]string{1: {"2026-11-02 3", "2026-11-11 2"}, 2: {"2026-11-02 3", "2026-11-11 2"}} {
		if got := absencesOf(t, conn, agent); !slices.Equal(got, want) {
			t.Errorf("agent %d: absences %v, want %v", agent, got, want)
		}
	}

	if id := out[1].Absence[1].ID; id != before {
		t.Errorf("agent 2 on the 11th: absence %d, want %d, the one the day had, with the new type", id, before)
	}
}

func TestCreateAgentsAbsencesOnWorkingDaysOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, absenceSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}
	days := []*model.Absence{
		absenceOn(t, "2026-11-10", model.AgentAbsenceTypeVacation),
		absenceOn(t, "2026-11-12", model.AgentAbsenceTypeVacation),
		absenceOn(t, "2026-11-20", model.AgentAbsenceTypeVacation),
	}
	want := []string{
		"1 2026-11-10 shift 1 of active storage.absence.shift",
		"1 2026-11-12 shift 3 of other draft storage.absence.shift",
	}

	_, _, err := NewAgentAbsence(db).CreateAgentsAbsences(ctx, user, []int64{1, 2}, days, false)
	if !errors.Is(err, ErrAbsenceShiftsToDelete) {
		t.Fatalf("err = %v, want %v", err, ErrAbsenceShiftsToDelete)
	}

	if got := shiftsOf(model.ViolationsOf(err)); !slices.Equal(got, want) {
		t.Errorf("refusal lists %v, want %v: the archived schedule's shift stays out", got, want)
	}

	if got := absencesOf(t, conn, 1); len(got) != 0 {
		t.Errorf("a refused write wrote %v", got)
	}

	_, deleted, err := NewAgentAbsence(db).CreateAgentsAbsences(ctx, user, []int64{1, 2}, days, true)
	if err != nil {
		t.Fatalf("confirmed: %v", err)
	}

	if got := shiftsOf(deleted); !slices.Equal(got, want) {
		t.Errorf("deleted %v, want %v", got, want)
	}

	var shifts, pauses []int64

	for q, dest := range map[string]*[]int64{
		"SELECT id FROM wfm.agent_working_schedule WHERE domain_id = 1 ORDER BY id": &shifts,
		"SELECT agent_working_schedule_id FROM wfm.agent_working_schedule_pause":    &pauses,
	} {
		rows, err := conn.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}

		if *dest, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
			t.Fatal(err)
		}
	}

	if !slices.Equal(shifts, []int64{2, 5}) || len(pauses) != 0 {
		t.Errorf("shifts %v, pauses of %v; want 2 and the archived 5 left, and the deleted shift's pause gone", shifts, pauses)
	}

	if got := absencesOf(t, conn, 1); len(got) != 3 {
		t.Errorf("absences %v, want the three days", got)
	}
}

func TestUpdateReadAndDeleteAgentAbsenceOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, absenceSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}
	s := NewAgentAbsence(db)

	out, _, err := s.CreateAgentsAbsences(ctx, user, []int64{1}, []*model.Absence{
		absenceOn(t, "2026-11-02", model.AgentAbsenceTypeVacation),
		absenceOn(t, "2026-11-03", model.AgentAbsenceTypeDayOff),
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	moved := absenceOn(t, "2026-11-03", model.AgentAbsenceTypeSickDay)
	moved.ID = out[0].Absence[0].ID

	got, err := s.UpdateAgentAbsence(ctx, user, 1, moved)
	if err != nil {
		t.Fatalf("move onto a day with an absence: %v", err)
	}

	if got.ID != moved.ID || got.AbsenceType != model.AgentAbsenceTypeSickDay || got.CreatedBy.Name == nil || *got.CreatedBy.Name != "user" {
		t.Errorf("updated %+v, want absence %d, a sick day, created by user", got, moved.ID)
	}

	if days := absencesOf(t, conn, 1); !slices.Equal(days, []string{"2026-11-03 3"}) {
		t.Errorf("absences %v, want the moved one alone on the 3rd", days)
	}

	onShift := absenceOn(t, "2026-11-10", model.AgentAbsenceTypeSickDay)
	onShift.ID = moved.ID

	if _, err := s.UpdateAgentAbsence(ctx, user, 1, onShift); !errors.Is(err, ErrAbsenceShiftsToDelete) || len(model.ViolationsOf(err)) != 1 {
		t.Errorf("move onto a working day: err = %v %v, want %v with the shift", err, model.ViolationsOf(err), ErrAbsenceShiftsToDelete)
	}

	missing := absenceOn(t, "2026-11-05", model.AgentAbsenceTypeSickDay)
	missing.ID = 999

	if _, err := s.UpdateAgentAbsence(ctx, user, 1, missing); errors.Code(err) != codes.NotFound {
		t.Errorf("update of a missing absence: err = %v, want not found", err)
	}

	if _, err := s.UpdateAgentAbsence(ctx, &model.SignedInUser{ID: 1, DomainID: 2}, 1, moved); errors.Code(err) != codes.NotFound {
		t.Errorf("update from another domain: err = %v, want not found", err)
	}

	if read, err := s.ReadAgentAbsence(ctx, user, 1, moved.ID); err != nil || read.AbsentAt.Time.Format(time.DateOnly) != "2026-11-03" {
		t.Errorf("read = %+v, %v; want the absence on the 3rd", read, err)
	}

	if _, err := s.ReadAgentAbsence(ctx, user, 2, moved.ID); errors.Code(err) != codes.NotFound {
		t.Errorf("read through another agent: err = %v, want not found", err)
	}

	created, _, err := s.CreateAgentAbsence(ctx, user, 1, absenceOn(t, "2026-11-01", model.AgentAbsenceTypeVacation), false)
	if err != nil {
		t.Fatal(err)
	}

	if read, err := s.ReadAgentAbsence(ctx, user, 1, created.ID); err != nil || created.CreatedBy.Name == nil || !reflect.DeepEqual(read, created) {
		t.Errorf("created %+v, read back %+v, %v; want the same absence, created by user", created, read, err)
	}

	if _, _, err := s.CreateAgentAbsence(ctx, user, 1, absenceOn(t, "2026-11-10", model.AgentAbsenceTypeVacation), false); !errors.Is(err, ErrAbsenceShiftsToDelete) {
		t.Errorf("one absence on a working day: err = %v, want %v", err, ErrAbsenceShiftsToDelete)
	}

	sort := "-absent_at"
	for search, want := range map[*model.SearchItem]string{
		{Size: 1}:              "2026-11-01",
		{Size: 1, Page: 2}:     "2026-11-03",
		{Size: 1, Sort: &sort}: "2026-11-03",
	} {
		list, err := s.SearchAgentAbsence(ctx, user, 1, search)
		if err != nil || len(list) == 0 || list[0].AbsentAt.Time.Format(time.DateOnly) != want {
			t.Errorf("search %+v: %v, %v; want %s first", search, list, err, want)
		}
	}

	if err := s.DeleteAgentAbsence(ctx, user, 1, moved.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if err := s.DeleteAgentAbsence(ctx, user, 1, moved.ID); errors.Code(err) != codes.NotFound {
		t.Errorf("delete again: err = %v, want not found", err)
	}
}

// Without the agent's lock an absence and a shift on the same day would both pass their checks and both be written.
func TestAbsenceAndShiftSerializeOnTheAgentOnPostgres(t *testing.T) {
	db, conn := newPostgres(t, absenceSeed)
	ctx := context.Background()
	user := &model.SignedInUser{ID: 1, DomainID: 1}

	const rounds = 30

	for day := 1; day <= rounds; day++ {
		date := time.Date(2026, 10, day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)

		var (
			wg                   sync.WaitGroup
			absenceErr, shiftErr error
			absence              = absenceOn(t, date, model.AgentAbsenceTypeVacation)
			shift                = shiftAt(t, 2, date+" 09:00+03", date+" 17:00+03")
		)

		wg.Go(func() {
			_, _, absenceErr = NewAgentAbsence(db).CreateAgentsAbsences(ctx, user, []int64{2}, []*model.Absence{absence}, false)
		})
		wg.Go(func() {
			_, shiftErr = NewAgentWorkingSchedule(db).CreateShifts(ctx, user, 1, []*model.Shift{shift})
		})
		wg.Wait()

		switch {
		case absenceErr == nil && slices.Equal(violationsOf(shiftErr), []string{violation(2, date, ReasonShiftAbsence)}):
		case shiftErr == nil && errors.Is(absenceErr, ErrAbsenceShiftsToDelete):
		default:
			t.Errorf("%s: absence %v, shift %v %v; want exactly one written", date, absenceErr, shiftErr, violationsOf(shiftErr))
		}
	}

	var both int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM wfm.agent_absence a
INNER JOIN wfm.agent_working_schedule s ON s.schedule_at = a.absent_at AND s.working_schedule_agent_id = 2
WHERE a.agent_id = 2`).Scan(&both); err != nil {
		t.Fatal(err)
	}

	if both != 0 {
		t.Errorf("%d days have both an absence and a shift", both)
	}
}
