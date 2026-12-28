-- Commitment coverage: how much of the usage that Savings Plans and Reserved
-- Instances can cover was covered, per month.
--
-- pricing_category is the FOCUS PricingCategory of the usage: Standard
-- (on-demand), Committed (covered by a Savings Plan or a reservation) or
-- Dynamic (Spot); empty for purchases, credits and tax.
-- commitment_scope groups the usage that commitments can cover: compute (EC2
-- instances, Fargate, Lambda) or database (RDS, ElastiCache, Redshift,
-- OpenSearch instances); empty for everything else. Rows loaded before this
-- migration keep empty values until the next ingest run reloads their period.

-- +goose Up

ALTER TABLE ct.mart_cost_daily
    ADD COLUMN pricing_category text NOT NULL DEFAULT ''
        CHECK (pricing_category IN ('', 'Standard', 'Committed', 'Dynamic')),
    ADD COLUMN commitment_scope text NOT NULL DEFAULT ''
        CHECK (commitment_scope IN ('', 'compute', 'database'));

-- +goose Down

ALTER TABLE ct.mart_cost_daily
    DROP COLUMN commitment_scope,
    DROP COLUMN pricing_category;
