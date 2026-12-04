-- +goose Up
-- +goose StatementBegin
-- One row per agent and 15-minute slot a shift touches. It is read outside the service: a breaking change gets a new name.
-- An agent is paused in a slot only when one pause covers all of it.
CREATE VIEW wfm.agent_working_schedule_slot_v AS
SELECT s.domain_id                AS domain_id
     , wsa.working_schedule_id    AS working_schedule_id
     , wsa.agent_id               AS agent_id
     , s.schedule_at              AS schedule_at
     , slot.at                    AS slot_at
     , coalesce(p.paused, false)  AS paused
     , p.pause_cause_id           AS pause_cause_id
     , pc.name                    AS pause_cause_name
FROM wfm.agent_working_schedule s
         INNER JOIN wfm.working_schedule_agent wsa
                    ON wsa.domain_id = s.domain_id AND wsa.id = s.working_schedule_agent_id
         CROSS JOIN LATERAL generate_series(
        date_bin('15 minutes', s.start_at, TIMESTAMPTZ '2000-01-01 00:00:00+00'), s.end_at,
        INTERVAL '15 minutes') slot(at)
         LEFT JOIN LATERAL (
    SELECT true AS paused, p.pause_cause_id
    FROM wfm.agent_working_schedule_pause p
    WHERE p.domain_id = s.domain_id
      AND p.agent_working_schedule_id = s.id
      AND p.start_at <= slot.at
      AND p.end_at >= slot.at + INTERVAL '15 minutes'
    ORDER BY p.start_at
    LIMIT 1
    ) p ON true
         LEFT JOIN call_center.cc_pause_cause pc ON pc.domain_id = s.domain_id AND pc.id = p.pause_cause_id
WHERE slot.at < s.end_at;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP VIEW wfm.agent_working_schedule_slot_v;
-- +goose StatementEnd
