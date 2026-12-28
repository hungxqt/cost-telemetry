-- Google Cloud Billing FOCUS export to the gold FOCUS table.
--
-- The collector writes the BigQuery rows with every value as text, so
-- NUMERIC costs keep all their digits. GCP's conformance gaps (see the Cloud
-- Billing documentation) are kept visible, not filled in:
--   - no ServiceCategory, ResourceType, BillingAccountName, InvoiceIssuer;
--   - no commitment columns: committed use discounts are only in x_Credits;
--   - ChargeCategory is Usage, Tax or Adjustment; BilledCost already
--     includes credits (cost + credits.amount).
-- ServiceCategory is mapped from the service name for common services and
-- left NULL (unclassified) for the others. Tags holds the resource labels
-- (x_Labels) as a JSON object written by the collector.
SELECT
    BillingAccountId                                   AS BillingAccountId,
    CAST(NULL AS VARCHAR)                              AS BillingAccountName,
    SubAccountId                                       AS SubAccountId,
    SubAccountName                                     AS SubAccountName,
    coalesce(ProviderName, 'Google Cloud')             AS ProviderName,
    PublisherName                                      AS PublisherName,
    CAST(NULL AS VARCHAR)                              AS InvoiceIssuerName,
    CAST(NULL AS VARCHAR)                              AS InvoiceId,
    ct_ts(BillingPeriodStart)                          AS BillingPeriodStart,
    ct_ts(BillingPeriodEnd)                            AS BillingPeriodEnd,
    ct_ts(ChargePeriodStart)                           AS ChargePeriodStart,
    ct_ts(ChargePeriodEnd)                             AS ChargePeriodEnd,
    ChargeCategory                                     AS ChargeCategory,
    nullif(ChargeClass, '')                            AS ChargeClass,
    ChargeDescription                                  AS ChargeDescription,
    CAST(NULL AS VARCHAR)                              AS ChargeFrequency,
    ServiceName                                        AS ServiceName,
    {{gcp_service_category}}                           AS ServiceCategory,
    nullif(RegionId, '')                               AS RegionId,
    nullif(RegionName, '')                             AS RegionName,
    nullif(AvailabilityZone, '')                       AS AvailabilityZone,
    nullif(ResourceId, '')                             AS ResourceId,
    nullif(ResourceName, '')                           AS ResourceName,
    CAST(NULL AS VARCHAR)                              AS ResourceType,
    SkuId                                              AS SkuId,
    SkuPriceId                                         AS SkuPriceId,
    PricingUnit                                        AS PricingUnit,
    CAST(nullif(PricingQuantity, '') AS DECIMAL(38,10))  AS PricingQuantity,
    CAST(nullif(ConsumedQuantity, '') AS DECIMAL(38,10)) AS ConsumedQuantity,
    ConsumedUnit                                       AS ConsumedUnit,
    ct_dec(BilledCost)                                 AS BilledCost,
    ct_dec(EffectiveCost)                              AS EffectiveCost,
    ct_dec(ListCost)                                   AS ListCost,
    CAST(nullif(ContractedCost, '') AS DECIMAL(38,10)) AS ContractedCost,
    BillingCurrency                                    AS BillingCurrency,
    nullif(PricingCurrency, '')                        AS PricingCurrency,
    CAST(NULL AS VARCHAR)                              AS CommitmentDiscountId,
    CAST(NULL AS VARCHAR)                              AS CommitmentDiscountType,
    CAST(NULL AS VARCHAR)                              AS CommitmentDiscountStatus,
    CAST(NULL AS VARCHAR)                              AS CommitmentDiscountCategory,
    CASE WHEN PricingCategory IN ('Standard', 'Committed', 'Dynamic', 'Other') THEN PricingCategory END
                                                       AS PricingCategory,
    ct_tags(Tags)                                      AS Tags,
    CAST(NULL AS VARCHAR)                              AS x_ResourceGroup,
    CAST(NULL AS VARCHAR)                              AS x_SkuMeterCategory,
    CAST(NULL AS VARCHAR)                              AS x_SkuMeterId,
    x_ServiceId                                        AS x_ServiceCode,
    CAST(NULL AS VARCHAR)                              AS x_UsageType,
    x_CostType                                         AS x_CostType
FROM focus_src
