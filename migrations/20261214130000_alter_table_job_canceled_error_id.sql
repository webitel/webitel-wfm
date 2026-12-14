-- +goose Up
-- +goose StatementBegin
ALTER TABLE wfm.job
    DROP CONSTRAINT job_state_check,
    ADD CONSTRAINT job_state_check CHECK ( state IN ('queued', 'running', 'done', 'failed', 'canceled') );

ALTER TABLE wfm.job
    RENAME COLUMN error_code TO error_id;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.job
    RENAME COLUMN error_id TO error_code;

UPDATE wfm.job SET state = 'failed', error = 'canceled' WHERE state = 'canceled';

ALTER TABLE wfm.job
    DROP CONSTRAINT job_state_check,
    ADD CONSTRAINT job_state_check CHECK ( state IN ('queued', 'running', 'done', 'failed') );
-- +goose StatementEnd
