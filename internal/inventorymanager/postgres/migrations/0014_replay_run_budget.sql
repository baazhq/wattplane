-- Inventory schema, version 14: the budget from outside a replay applies.
--
-- A run started with "Apply a budget from outside" keeps the two times of
-- day, in seconds since midnight on the trace's clock, and the budget in
-- milliwatts. All NULL for a run with none.
ALTER TABLE replay_runs
    ADD COLUMN budget_from_s integer CHECK (budget_from_s >= 0 AND budget_from_s < 86400),
    ADD COLUMN budget_to_s   integer CHECK (budget_to_s > budget_from_s AND budget_to_s <= 86400),
    ADD COLUMN budget_mw     bigint  CHECK (budget_mw >= 0);
