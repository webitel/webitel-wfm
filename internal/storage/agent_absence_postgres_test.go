package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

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
