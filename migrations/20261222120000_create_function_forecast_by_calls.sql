-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION wfm.forecast_by_calls(_domain_id bigint, _team_id bigint, _from timestamptz, _to timestamptz, _zone text,
                                      _weeks text, _calls_per_agent text)
    RETURNS TABLE (forecast_at timestamptz, agents integer)
    LANGUAGE plpgsql
    STABLE
AS
$$
BEGIN
    IF _weeks::integer <= 0 OR _calls_per_agent::numeric <= 0 THEN
        RAISE EXCEPTION 'weeks of history and calls per agent must be above zero, got % and %', _weeks, _calls_per_agent
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    RETURN QUERY
        WITH profile AS (SELECT extract(isodow FROM h.created_at AT TIME ZONE _zone) AS dow,
                                extract(hour FROM h.created_at AT TIME ZONE _zone)   AS hour,
                                count(*)::numeric / _weeks::integer                  AS calls
                         FROM call_center.cc_calls_history h
                         WHERE h.domain_id = _domain_id
                           AND h.created_at >= date_trunc('day', now(), _zone) - make_interval(weeks => _weeks::integer)
                           AND h.created_at < date_trunc('day', now(), _zone)
                           AND h.direction = 'inbound'
                           AND h.parent_id IS NULL
                           AND h.queue_id IN (SELECT q.id
                                              FROM call_center.cc_queue q
                                              WHERE q.domain_id = _domain_id
                                                AND q.team_id = _team_id)
                         GROUP BY 1, 2)
        -- Steps of an hour of real time: a day the clocks change has 23 or 25 hours, each once.
        SELECT g.at, ceil(p.calls / _calls_per_agent::numeric)::integer
        FROM generate_series(date_trunc('hour', _from, _zone), _to, interval '1 hour') g(at)
                 JOIN profile p ON p.dow = extract(isodow FROM g.at AT TIME ZONE _zone)
            AND p.hour = extract(hour FROM g.at AT TIME ZONE _zone)
        WHERE g.at >= _from
          AND g.at < _to
        ORDER BY 1;
END
$$;

COMMENT ON FUNCTION wfm.forecast_by_calls IS 'Arguments: $__teamId(), $__timeFrom(), $__timeTo(), $__timezone(), weeks of history, calls an agent takes an hour.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP FUNCTION wfm.forecast_by_calls;
-- +goose StatementEnd
