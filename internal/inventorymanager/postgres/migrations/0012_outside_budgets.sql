-- Inventory schema, version 12: budgets from outside.
--
-- A system outside WattPlane, such as a site power controller, says how
-- much power all of compute may use until a time (BudgetService). Every
-- budget received is kept. The one in force is the last one received,
-- until it ends or is cleared: a budget that was replaced does not come
-- back. Rows are inserted, and updated only to note when a budget was
-- cleared and when it was first met.
CREATE TABLE outside_budgets (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- When the inventory manager received it.
    received_at  timestamptz NOT NULL,
    -- What compute may use: every server's base power plus its GPUs.
    budget_mw    bigint      NOT NULL CHECK (budget_mw >= 0),
    -- When it ends. A budget always ends.
    valid_until  timestamptz NOT NULL,
    -- Who sent it, in the sender's words. Empty if it did not say.
    source       text        NOT NULL DEFAULT '',
    -- When ClearBudget ended it. NULL if it was not cleared.
    cleared_at   timestamptz,
    -- When base power plus the limits the GPUs enforce was first at or
    -- under it, while it was in force. NULL if that has not happened.
    first_met_at timestamptz,

    CHECK (valid_until > received_at)
);
