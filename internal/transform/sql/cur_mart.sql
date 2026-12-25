-- Daily cost mart (ADR-0002) from the gold FOCUS file of one billing period.
-- Dates and amounts are written as text so that the loader passes them to
-- PostgreSQL without any binary conversion.
SELECT
    strftime(CAST(ChargePeriodStart AS DATE), '%Y-%m-%d') AS usage_date,
    BillingAccountId                                      AS billing_account_id,
    SubAccountId                                          AS sub_account_id,
    coalesce(max(SubAccountName), '')                     AS sub_account_name,
    coalesce(x_ServiceCode, x_ProductCode, '')            AS service_code,
    coalesce(ServiceName, '')                             AS service_name,
    coalesce(RegionId, '')                                AS region_id,
    ChargeCategory                                        AS charge_category,
    coalesce(x_UsageType, '')                             AS usage_type,
    {{tags_json}}                                         AS allocation_tags,
    BillingCurrency                                       AS currency,
    CAST(sum(BilledCost) AS VARCHAR)                      AS billed_cost,
    CAST(sum(EffectiveCost) AS VARCHAR)                   AS effective_cost,
    CAST(sum(ListCost) AS VARCHAR)                        AS list_cost,
    count(*)                                              AS line_items
FROM read_parquet({{focus}})
GROUP BY ALL
ORDER BY ALL
