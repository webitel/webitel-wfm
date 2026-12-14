-- +goose Up
-- +goose StatementBegin
-- Left on older databases after the migrations stopped creating them; working_condition_v blocks the type change.
DROP VIEW IF EXISTS wfm.working_condition_v, wfm.shift_template_v, wfm.agent_working_conditions_v, wfm.agent_absence_v;

ALTER TABLE wfm.working_condition ALTER COLUMN workday_hours TYPE NUMERIC(4, 2);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.working_condition ALTER COLUMN workday_hours TYPE INT2 USING ceil(workday_hours);
-- +goose StatementEnd
