package storage

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/webitel/webitel-wfm/internal/model"
)

// Shift 1 is agent 1's in schedule 2 on the 10th, 09:00-17:00 Kyiv (07:00-15:00 UTC), with a 15-minute pause at
// 12:00 and a 20-minute one at 13:00; agent 2 joins it for 09:10-10:00, 11:00-11:05, 11:10-12:00 and 18:00-19:00.
const plannedSeed = shiftSeed + `
INSERT INTO wfm.agent_working_schedule_pause (domain_id, agent_working_schedule_id, pause_cause_id, start_at, end_at)
VALUES (1, 1, NULL, '2026-11-10 12:00+02', '2026-11-10 12:15+02'),
       (1, 1, 1, '2026-11-10 13:00+02', '2026-11-10 13:20+02');
INSERT INTO wfm.working_schedule_agent (id, domain_id, working_schedule_id, agent_id) VALUES (9, 1, 2, 2);
INSERT INTO wfm.agent_working_schedule (domain_id, created_by, working_schedule_agent_id, schedule_at, start_at, end_at)
VALUES (1, 1, 9, '2026-11-10', '2026-11-10 09:10+02', '2026-11-10 10:00+02'),
       (1, 1, 9, '2026-11-10', '2026-11-10 11:00+02', '2026-11-10 11:05+02'),
       (1, 1, 9, '2026-11-10', '2026-11-10 11:10+02', '2026-11-10 12:00+02'),
       (1, 1, 9, '2026-11-10', '2026-11-10 18:00+02', '2026-11-10 19:00+02');`

// slots lists every 15-minute slot from first up to last, in UTC, with agents in each.
func slots(t *testing.T, first, last string, agents int32) map[string]int32 {
	t.Helper()

	out := map[string]int32{}
	for s := at(t, first); !s.After(at(t, last)); s = s.Add(15 * time.Minute) {
		out[s.UTC().Format("01-02 15:04")] = agents
	}

	return out
}

func TestReadWorkingSchedulePlannedOnPostgres(t *testing.T) {
	db, _ := newPostgres(t, plannedSeed)
	ctx := userCtx(1, 1)
	s := &WorkingSchedule{db: db}

	day10 := slots(t, "2026-11-10 07:00+00", "2026-11-10 14:45+00", 1)
	// A pause covering the whole slot takes the agent out; the 20-minute one leaves the second slot.
	delete(day10, "11-10 10:00")
	delete(day10, "11-10 11:00")
	// Agent 2 starts at 09:10, so the 09:00 slot counts them.
	maps.Copy(day10, slots(t, "2026-11-10 07:00+00", "2026-11-10 07:45+00", 2))
	// Two shifts of agent 2 touch the 09:00 slot; the agent counts once.
	maps.Copy(day10, slots(t, "2026-11-10 09:00+00", "2026-11-10 09:45+00", 2))
	maps.Copy(day10, slots(t, "2026-11-10 16:00+00", "2026-11-10 16:45+00", 1))

	for name, c := range map[string]struct {
		schedule int64
		from, to int
		slots    map[string]int32
		days     []string
	}{
		"pauses and a start inside a slot": {2, 10, 10, day10, []string{"2026-11-10 2"}},
		// The night shift of the 15th: its first two hours are the 15th in Kyiv, the rest the 16th.
		"the night shift's own day":     {2, 15, 15, slots(t, "2026-11-15 20:00+00", "2026-11-15 21:45+00", 1), []string{"2026-11-15 1"}},
		"the morning after a night":     {2, 16, 16, slots(t, "2026-11-15 22:00+00", "2026-11-16 03:45+00", 1), nil},
		"another domain's schedule":     {5, 10, 10, map[string]int32{}, nil},
		"agent 1's shift in schedule 3": {3, 12, 12, slots(t, "2026-11-12 07:00+00", "2026-11-12 14:45+00", 1), []string{"2026-11-12 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			date := &model.FilterBetween{From: model.TimestampFromMillis(day(c.from).UnixMilli()), To: model.TimestampFromMillis(day(c.to).UnixMilli())}

			gotSlots, gotDays, err := s.ReadWorkingSchedulePlanned(ctx, readOf(t, ctx, c.schedule), date)
			if err != nil {
				t.Fatal(err)
			}

			got := map[string]int32{}

			for i, slot := range gotSlots {
				if i > 0 && !slot.StartAt.After(gotSlots[i-1].StartAt) {
					t.Errorf("slot %v is not after %v", slot.StartAt, gotSlots[i-1].StartAt)
				}

				got[slot.StartAt.UTC().Format("01-02 15:04")] = slot.Agents
			}

			if !maps.Equal(got, c.slots) {
				t.Errorf("slots %v, want %v", got, c.slots)
			}

			var days []string
			for _, d := range gotDays {
				days = append(days, fmt.Sprintf("%s %d", d.Date.Time.Format(time.DateOnly), d.Agents))
			}

			if !slices.Equal(days, c.days) {
				t.Errorf("days %v, want %v", days, c.days)
			}
		})
	}
}

// Grafana reads the view itself: a paused slot names its pause's cause, by id and by name.
func TestAgentScheduleSlotViewOnPostgres(t *testing.T) {
	_, conn := newPostgres(t, plannedSeed)

	rows, err := conn.Query(t.Context(), `
SELECT to_char(slot_at AT TIME ZONE 'UTC', 'HH24:MI'), paused, coalesce(pause_cause_id, 0), coalesce(pause_cause_name, '')
FROM wfm.agent_working_schedule_slot_v
WHERE working_schedule_id = 2 AND agent_id = 1 AND schedule_at = '2026-11-10' AND slot_at BETWEEN '2026-11-10 10:00+00' AND '2026-11-10 11:15+00'
ORDER BY slot_at`)
	if err != nil {
		t.Fatal(err)
	}

	var got []string

	for rows.Next() {
		var (
			slot, cause string
			paused      bool
			id          int64
		)

		if err := rows.Scan(&slot, &paused, &id, &cause); err != nil {
			t.Fatal(err)
		}

		got = append(got, fmt.Sprintf("%s %t %d %s", slot, paused, id, cause))
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := []string{"10:00 true 0 ", "10:15 false 0 ", "10:30 false 0 ", "10:45 false 0 ", "11:00 true 1 lunch", "11:15 false 0 "}
	if !slices.Equal(got, want) {
		t.Errorf("slots %q, want %q", got, want)
	}
}
