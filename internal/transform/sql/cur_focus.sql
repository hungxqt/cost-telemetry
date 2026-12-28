-- CUR 2.0 line items to FOCUS columns (subset v1, schema version 1).
--
-- Cost columns arrive as IEEE doubles. ct_dec converts each one through its
-- shortest round-trip text to DECIMAL(38,10) (ADR-0011), so "0.1" stays 0.1.
-- EffectiveCost is the amortized cost, following the AWS CUR query library:
-- Savings Plans and Reserved Instances spread over the usage they cover, with
-- the unused commitment kept on the fee line.
-- PricingCategory is Committed for usage that a Savings Plan or a reservation
-- covered, Dynamic for Spot and Standard for other on-demand usage; it is null
-- for purchases, credits and tax.
-- ServiceCategory classifies common product codes (servicecategory.go); CUR
-- 2.0 has no such column, so other services stay NULL (unclassified).
SELECT
    bill_payer_account_id                                         AS BillingAccountId,
    bill_payer_account_name                                       AS BillingAccountName,
    line_item_usage_account_id                                    AS SubAccountId,
    line_item_usage_account_name                                  AS SubAccountName,
    'AWS'                                                         AS ProviderName,
    bill_invoicing_entity                                         AS InvoiceIssuerName,
    CAST(bill_billing_period_start_date AS TIMESTAMP)             AS BillingPeriodStart,
    CAST(bill_billing_period_end_date AS TIMESTAMP)               AS BillingPeriodEnd,
    CAST(line_item_usage_start_date AS TIMESTAMP)                 AS ChargePeriodStart,
    CAST(line_item_usage_end_date AS TIMESTAMP)                   AS ChargePeriodEnd,
    CASE line_item_line_item_type
        WHEN 'Tax' THEN 'Tax'
        WHEN 'Credit' THEN 'Credit'
        WHEN 'Refund' THEN 'Credit'
        WHEN 'Discount' THEN 'Credit'
        WHEN 'BundledDiscount' THEN 'Credit'
        WHEN 'Fee' THEN 'Purchase'
        WHEN 'RIFee' THEN 'Purchase'
        WHEN 'SavingsPlanUpfrontFee' THEN 'Purchase'
        WHEN 'SavingsPlanRecurringFee' THEN 'Purchase'
        WHEN 'FlatRateSubscription' THEN 'Purchase'
        ELSE 'Usage'
    END                                                           AS ChargeCategory,
    line_item_line_item_description                               AS ChargeDescription,
    coalesce(product['product_name'], line_item_product_code)     AS ServiceName,
    {{aws_service_category}}                                      AS ServiceCategory,
    nullif(product_region_code, '')                               AS RegionId,
    nullif(line_item_availability_zone, '')                       AS AvailabilityZone,
    nullif(line_item_resource_id, '')                             AS ResourceId,
    product_sku                                                   AS SkuId,
    pricing_unit                                                  AS PricingUnit,
    ct_dec(line_item_usage_amount)                                AS ConsumedQuantity,
    pricing_unit                                                  AS ConsumedUnit,
    ct_dec(line_item_unblended_cost)                              AS BilledCost,
    CASE
        WHEN line_item_line_item_type = 'SavingsPlanCoveredUsage'
            THEN ct_dec(savings_plan_savings_plan_effective_cost)
        WHEN line_item_line_item_type = 'SavingsPlanRecurringFee'
            THEN ct_dec(savings_plan_total_commitment_to_date) - ct_dec(savings_plan_used_commitment)
        WHEN line_item_line_item_type IN ('SavingsPlanNegation', 'SavingsPlanUpfrontFee')
            THEN ct_dec(0)
        WHEN line_item_line_item_type = 'DiscountedUsage'
            THEN ct_dec(reservation_effective_cost)
        WHEN line_item_line_item_type = 'RIFee'
            THEN ct_dec(reservation_unused_amortized_upfront_fee_for_billing_period)
               + ct_dec(reservation_unused_recurring_fee)
        WHEN line_item_line_item_type = 'Fee' AND coalesce(reservation_reservation_a_r_n, '') <> ''
            THEN ct_dec(0)
        ELSE ct_dec(line_item_unblended_cost)
    END                                                           AS EffectiveCost,
    ct_dec(pricing_public_on_demand_cost)                         AS ListCost,
    line_item_currency_code                                       AS BillingCurrency,
    coalesce(nullif(savings_plan_savings_plan_a_r_n, ''), nullif(reservation_reservation_a_r_n, ''))
                                                                  AS CommitmentDiscountId,
    CASE
        WHEN coalesce(savings_plan_savings_plan_a_r_n, '') <> '' THEN 'Savings Plan'
        WHEN coalesce(reservation_reservation_a_r_n, '') <> '' THEN 'Reservation'
    END                                                           AS CommitmentDiscountType,
    CASE
        WHEN line_item_line_item_type IN ('SavingsPlanCoveredUsage', 'DiscountedUsage') THEN 'Committed'
        WHEN line_item_line_item_type = 'Usage' AND line_item_usage_type LIKE '%SpotUsage%' THEN 'Dynamic'
        WHEN line_item_line_item_type = 'Usage' THEN 'Standard'
    END                                                           AS PricingCategory,
    resource_tags                                                 AS Tags,
    identity_line_item_id                                         AS x_LineItemId,
    line_item_line_item_type                                      AS x_LineItemType,
    product_servicecode                                           AS x_ServiceCode,
    line_item_product_code                                        AS x_ProductCode,
    line_item_usage_type                                          AS x_UsageType,
    line_item_operation                                           AS x_Operation
FROM cur_src
