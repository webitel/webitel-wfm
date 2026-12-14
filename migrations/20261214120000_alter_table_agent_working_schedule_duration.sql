-- +goose Up
-- +goose StatementBegin
-- The code holds a shift to a day of the calendar's zone, which lasts 25 hours the night the clocks go back.
ALTER TABLE wfm.agent_working_schedule
    DROP CONSTRAINT agent_working_schedule_duration_check,
    ADD CONSTRAINT agent_working_schedule_duration_check
        CHECK ( start_at < end_at AND end_at - start_at <= INTERVAL '25 hours' );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.agent_working_schedule
    DROP CONSTRAINT agent_working_schedule_duration_check,
    ADD CONSTRAINT agent_working_schedule_duration_check
        CHECK ( start_at < end_at AND end_at - start_at <= INTERVAL '24 hours' );
-- +goose StatementEnd
