-- Daily cost mart. CREATE TABLE AS can use a parallel plan; INSERT ... SELECT
-- cannot, so the aggregate is built first and then appended to the mart.
CREATE UNLOGGED TABLE mart_cost_tmp AS
SELECT
    (charge_period_start AT TIME ZONE 'UTC')::date AS usage_date,
    billing_account_id,
    sub_account_id,
    service_name,
    region_id,
    charge_category,
    coalesce(tags ->> 'user_project', '')           AS tag_project,
    sum(billed_cost)                                AS billed_cost,
    sum(effective_cost)                             AS effective_cost,
    sum(list_cost)                                  AS list_cost,
    count(*)                                        AS line_items
FROM focus_cost
GROUP BY 1, 2, 3, 4, 5, 6, 7;

INSERT INTO spike_mart_cost_daily
SELECT $1, * FROM mart_cost_tmp;
