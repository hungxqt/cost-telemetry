-- Daily cost mart from the gold FOCUS rows (ADR-0002 dimensions).
SELECT
    CAST(charge_period_start AS DATE)   AS usage_date,
    billing_account_id,
    sub_account_id,
    service_name,
    region_id,
    charge_category,
    coalesce(tags['user_project'], '')  AS tag_project,
    CAST(sum(billed_cost) AS VARCHAR)    AS billed_cost,
    CAST(sum(effective_cost) AS VARCHAR) AS effective_cost,
    CAST(sum(list_cost) AS VARCHAR)      AS list_cost,
    count(*)                             AS line_items
FROM read_parquet('{{gold}}')
GROUP BY ALL
