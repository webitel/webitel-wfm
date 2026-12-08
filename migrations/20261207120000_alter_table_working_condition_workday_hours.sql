-- +goose Up
-- +goose StatementBegin
ALTER TABLE wfm.working_condition ALTER COLUMN workday_hours TYPE NUMERIC(4, 2);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.working_condition ALTER COLUMN workday_hours TYPE INT2 USING ceil(workday_hours);
-- +goose StatementEnd
