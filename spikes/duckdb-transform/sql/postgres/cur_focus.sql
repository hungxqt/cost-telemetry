-- Same mapping as sql/duckdb/cur_focus.sql, in PostgreSQL. float8::text gives
-- the shortest exact form (extra_float_digits = 1), matching DuckDB.
CREATE UNLOGGED TABLE focus_cost AS
SELECT
    bill_payer_account_id                                     AS billing_account_id,
    line_item_usage_account_id                                AS sub_account_id,
    line_item_usage_account_name                              AS sub_account_name,
    bill_billing_period_start_date                            AS billing_period_start,
    bill_billing_period_end_date                              AS billing_period_end,
    line_item_usage_start_date                                AS charge_period_start,
    line_item_usage_end_date                                  AS charge_period_end,
    CASE line_item_line_item_type
        WHEN 'Tax' THEN 'Tax'
        WHEN 'Credit' THEN 'Credit'
        WHEN 'Refund' THEN 'Credit'
        WHEN 'Fee' THEN 'Purchase'
        WHEN 'RIFee' THEN 'Purchase'
        WHEN 'SavingsPlanUpfrontFee' THEN 'Purchase'
        WHEN 'SavingsPlanRecurringFee' THEN 'Purchase'
        ELSE 'Usage'
    END                                                       AS charge_category,
    line_item_line_item_type                                  AS x_line_item_type,
    coalesce(product ->> 'product_name', line_item_product_code) AS service_name,
    product_servicecode                                       AS x_service_code,
    coalesce(product_region_code, '')                         AS region_id,
    line_item_availability_zone                               AS availability_zone,
    line_item_resource_id                                     AS resource_id,
    line_item_usage_type                                      AS x_usage_type,
    pricing_unit                                              AS pricing_unit,
    ct_dec(line_item_usage_amount)                    AS consumed_quantity,
    ct_dec(line_item_unblended_cost)                  AS billed_cost,
    ct_dec(pricing_public_on_demand_cost)             AS list_cost,
    CASE line_item_line_item_type
        WHEN 'SavingsPlanCoveredUsage' THEN ct_dec(savings_plan_savings_plan_effective_cost)
        WHEN 'SavingsPlanNegation' THEN ct_dec(0)
        WHEN 'SavingsPlanUpfrontFee' THEN ct_dec(0)
        WHEN 'SavingsPlanRecurringFee'
            THEN ct_dec(savings_plan_total_commitment_to_date) - ct_dec(savings_plan_used_commitment)
        WHEN 'DiscountedUsage' THEN ct_dec(reservation_effective_cost)
        WHEN 'RIFee'
            THEN ct_dec(reservation_unused_amortized_upfront_fee_for_billing_period)
               + ct_dec(reservation_unused_recurring_fee)
        ELSE ct_dec(line_item_unblended_cost)
    END                                                       AS effective_cost,
    line_item_currency_code                                   AS billing_currency,
    resource_tags                                             AS tags
FROM stg_cur;
