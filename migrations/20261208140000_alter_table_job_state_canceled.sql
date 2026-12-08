-- +goose Up
-- +goose StatementBegin
ALTER TABLE wfm.job
    DROP CONSTRAINT job_state_check,
    ADD CONSTRAINT job_state_check CHECK ( state IN ('queued', 'running', 'done', 'failed', 'canceled') );
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
UPDATE wfm.job SET state = 'failed', error = 'canceled' WHERE state = 'canceled';

ALTER TABLE wfm.job
    DROP CONSTRAINT job_state_check,
    ADD CONSTRAINT job_state_check CHECK ( state IN ('queued', 'running', 'done', 'failed') );
-- +goose StatementEnd
