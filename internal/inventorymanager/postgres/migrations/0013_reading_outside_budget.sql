-- Inventory schema, version 13: the budget from outside on each reading.

ALTER TABLE supply_readings
    -- The budget from outside in force when the reading was taken, and what
    -- it allowed. Both NULL if none was in force. They are set whether or
    -- not that budget was the lower figure. budget_rule takes two more
    -- words with them: outside, on a reading where the budget from outside
    -- was lower than what the site's own supply allowed, so that budget_mw
    -- is that budget; and outside_missing, on a reading where one was
    -- required (controller.outside_budget_required) and none was in force.
    ADD COLUMN outside_budget_id bigint REFERENCES outside_budgets (id) ON DELETE SET NULL,
    ADD COLUMN outside_budget_mw bigint CHECK (outside_budget_mw >= 0);

CREATE INDEX supply_readings_outside_budget_id_idx ON supply_readings (outside_budget_id)
    WHERE outside_budget_id IS NOT NULL;
