-- Azure Cost Management "Cost and usage details (FOCUS)" to the gold FOCUS
-- table. The export is already FOCUS: this only fixes types and keeps the
-- columns the mart and later analysis use.
--
-- Every column arrives as text (focus_src casts it) so that costs keep the
-- exact decimal digits of the file: ct_dec turns text into DECIMAL(38,10).
-- NULL costs are rejected by the data quality checks before this runs, so
-- ct_dec never turns a missing cost into zero. Dates are ISO 8601 with or
-- without seconds (1.0 and 1.0r2); ct_ts reads both as UTC.
-- Tags is a JSON object of resource tags. Azure tag names are not case
-- sensitive; the keys are kept as the export writes them.
SELECT
    BillingAccountId                                   AS BillingAccountId,
    BillingAccountName                                 AS BillingAccountName,
    SubAccountId                                       AS SubAccountId,
    SubAccountName                                     AS SubAccountName,
    coalesce(ProviderName, 'Microsoft')                AS ProviderName,
    PublisherName                                      AS PublisherName,
    InvoiceIssuerName                                  AS InvoiceIssuerName,
    coalesce(InvoiceId, x_InvoiceId)                   AS InvoiceId,
    ct_ts(BillingPeriodStart)                          AS BillingPeriodStart,
    ct_ts(BillingPeriodEnd)                            AS BillingPeriodEnd,
    ct_ts(ChargePeriodStart)                           AS ChargePeriodStart,
    ct_ts(ChargePeriodEnd)                             AS ChargePeriodEnd,
    ChargeCategory                                     AS ChargeCategory,
    nullif(ChargeClass, '')                            AS ChargeClass,
    ChargeDescription                                  AS ChargeDescription,
    ChargeFrequency                                    AS ChargeFrequency,
    ServiceName                                        AS ServiceName,
    nullif(ServiceCategory, '')                        AS ServiceCategory,
    nullif(RegionId, '')                               AS RegionId,
    nullif(RegionName, '')                             AS RegionName,
    nullif(AvailabilityZone, '')                       AS AvailabilityZone,
    nullif(ResourceId, '')                             AS ResourceId,
    nullif(ResourceName, '')                           AS ResourceName,
    nullif(ResourceType, '')                           AS ResourceType,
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
    coalesce(nullif(PricingCurrency, ''), nullif(x_PricingCurrency, '')) AS PricingCurrency,
    nullif(CommitmentDiscountId, '')                   AS CommitmentDiscountId,
    nullif(CommitmentDiscountType, '')                 AS CommitmentDiscountType,
    nullif(CommitmentDiscountStatus, '')               AS CommitmentDiscountStatus,
    nullif(CommitmentDiscountCategory, '')             AS CommitmentDiscountCategory,
    CASE WHEN PricingCategory IN ('Standard', 'Committed', 'Dynamic', 'Other') THEN PricingCategory END
                                                       AS PricingCategory,
    ct_tags(Tags)                                      AS Tags,
    nullif(x_ResourceGroupName, '')                    AS x_ResourceGroup,
    x_SkuMeterCategory                                 AS x_SkuMeterCategory,
    x_SkuMeterId                                       AS x_SkuMeterId,
    CAST(NULL AS VARCHAR)                              AS x_ServiceCode,
    CAST(NULL AS VARCHAR)                              AS x_UsageType,
    CAST(NULL AS VARCHAR)                              AS x_CostType
FROM focus_src
