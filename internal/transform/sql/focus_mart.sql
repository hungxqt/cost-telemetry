-- Daily cost mart (ADR-0002) from a gold FOCUS file of Azure or GCP. The
-- output columns are those of cur_mart.sql, so one loader serves every
-- provider. Dates and amounts are text so that the loader passes them to
-- PostgreSQL without binary conversion.
--
-- The commitment scope expression is the provider's definition of the usage
-- that commitments can cover (ADR-0014); the provider is a literal.
SELECT
    strftime(CAST(ChargePeriodStart AS DATE), '%Y-%m-%d') AS usage_date,
    BillingAccountId                                      AS billing_account_id,
    SubAccountId                                          AS sub_account_id,
    coalesce(max(SubAccountName), '')                     AS sub_account_name,
    coalesce(x_ServiceCode, '')                           AS service_code,
    coalesce(ServiceName, '')                             AS service_name,
    coalesce(RegionId, '')                                AS region_id,
    ChargeCategory                                        AS charge_category,
    coalesce(x_UsageType, '')                             AS usage_type,
    coalesce(PricingCategory, '')                         AS pricing_category,
    {{commitment_scope}}                                  AS commitment_scope,
    {{tags_json}}                                         AS allocation_tags,
    BillingCurrency                                       AS currency,
    CAST(sum(BilledCost) AS VARCHAR)                      AS billed_cost,
    CAST(sum(EffectiveCost) AS VARCHAR)                   AS effective_cost,
    CAST(sum(ListCost) AS VARCHAR)                        AS list_cost,
    count(*)                                              AS line_items,
    {{provider}}                                          AS provider,
    coalesce(ServiceCategory, '')                         AS service_category,
    coalesce(x_ResourceGroup, '')                         AS resource_group,
    CASE WHEN ChargeClass = 'Correction' THEN 'Correction' ELSE '' END AS charge_class
FROM read_parquet({{focus}})
GROUP BY ALL
ORDER BY ALL
