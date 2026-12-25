-- Hourly network mart from raw VPC Flow Logs.
SELECT
    account_id,
    vpc_id,
    interface_id,
    flow_direction,
    CASE
        WHEN regexp_matches(srcaddr, '{{private}}') AND regexp_matches(dstaddr, '{{private}}') THEN 'private'
        ELSE 'internet'
    END                                  AS traffic_class,
    to_timestamp(start - start % 3600)   AS hour_start,
    CAST(sum(bytes) AS BIGINT)           AS bytes,
    CAST(sum(packets) AS BIGINT)         AS packets,
    count(*)                             AS flows
FROM read_parquet('{{input}}')
WHERE action = 'ACCEPT'
GROUP BY ALL
