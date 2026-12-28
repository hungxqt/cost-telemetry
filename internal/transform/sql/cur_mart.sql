-- Daily cost mart (ADR-0002) from the gold FOCUS file of one billing period.
-- Dates and amounts are written as text so that the loader passes them to
-- PostgreSQL without any binary conversion.
--
-- commitment_scope marks the usage that commitments can cover: compute (EC2
-- instance hours, Fargate, Lambda duration; Compute Savings Plans, EC2
-- Instance Savings Plans and EC2 reservations) and database (RDS, ElastiCache,
-- Redshift and OpenSearch instances; reservations).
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
    coalesce(PricingCategory, '')                         AS pricing_category,
    CASE
        WHEN PricingCategory IS NULL THEN ''
        WHEN x_ServiceCode = 'AmazonEC2' AND (x_UsageType LIKE '%BoxUsage%'
             OR x_UsageType LIKE '%DedicatedUsage%' OR x_UsageType LIKE '%HostUsage%') THEN 'compute'
        WHEN x_ServiceCode IN ('AmazonECS', 'AmazonEKS') AND x_UsageType LIKE '%Fargate%' THEN 'compute'
        WHEN x_ServiceCode = 'AWSLambda' AND (x_UsageType LIKE '%Lambda-GB-Second%'
             OR x_UsageType LIKE '%Lambda-Provisioned%') THEN 'compute'
        WHEN x_ServiceCode = 'AmazonRDS' AND (x_UsageType LIKE '%InstanceUsage%'
             OR x_UsageType LIKE '%Multi-AZUsage%') THEN 'database'
        WHEN x_ServiceCode = 'AmazonElastiCache' AND x_UsageType LIKE '%NodeUsage%' THEN 'database'
        WHEN x_ServiceCode = 'AmazonRedshift' AND x_UsageType LIKE '%Node%' THEN 'database'
        WHEN x_ServiceCode = 'AmazonES' AND x_UsageType LIKE '%ESInstance%' THEN 'database'
        ELSE ''
    END                                                   AS commitment_scope,
    {{tags_json}}                                         AS allocation_tags,
    BillingCurrency                                       AS currency,
    CAST(sum(BilledCost) AS VARCHAR)                      AS billed_cost,
    CAST(sum(EffectiveCost) AS VARCHAR)                   AS effective_cost,
    CAST(sum(ListCost) AS VARCHAR)                        AS list_cost,
    count(*)                                              AS line_items,
    'aws'                                                 AS provider,
    coalesce(ServiceCategory, '')                         AS service_category,
    ''                                                    AS resource_group,
    ''                                                    AS charge_class
FROM read_parquet({{focus}})
GROUP BY ALL
ORDER BY ALL
