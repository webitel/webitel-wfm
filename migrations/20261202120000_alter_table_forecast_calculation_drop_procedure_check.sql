-- +goose Up
-- +goose StatementBegin
ALTER TABLE wfm.forecast_calculation
    DROP CONSTRAINT forecast_calculation_procedure_check;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE wfm.forecast_calculation
    ADD CONSTRAINT forecast_calculation_procedure_check CHECK ( to_regproc(procedure) notnull );
-- +goose StatementEnd
