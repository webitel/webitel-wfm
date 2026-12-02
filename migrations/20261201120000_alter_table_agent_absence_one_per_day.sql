-- +goose Up
-- +goose StatementBegin
ALTER TABLE wfm.agent_absence
    DROP CONSTRAINT agent_absence_absent_at_agent_id_absence_type_id_key,
    ADD CONSTRAINT agent_absence_domain_id_agent_id_absent_at_key UNIQUE (domain_id, agent_id, absent_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.agent_absence
    DROP CONSTRAINT agent_absence_domain_id_agent_id_absent_at_key,
    ADD CONSTRAINT agent_absence_absent_at_agent_id_absence_type_id_key UNIQUE (absent_at, agent_id, absence_type_id);
-- +goose StatementEnd
