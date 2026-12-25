-- Hourly network mart; same logic as sql/duckdb/flow_hourly.sql.
CREATE UNLOGGED TABLE mart_flow_tmp AS
SELECT
    account_id,
    vpc_id,
    interface_id,
    flow_direction,
    CASE
        WHEN srcaddr ~ '{{private}}' AND dstaddr ~ '{{private}}' THEN 'private'
        ELSE 'internet'
    END                                  AS traffic_class,
    to_timestamp(start - start % 3600)   AS hour_start,
    sum(bytes)::bigint                   AS bytes,
    sum(packets)::bigint                 AS packets,
    count(*)                             AS flows
FROM stg_flow
WHERE action = 'ACCEPT'
GROUP BY 1, 2, 3, 4, 5, 6;

INSERT INTO spike_mart_flow_hourly
SELECT $1, * FROM mart_flow_tmp;
