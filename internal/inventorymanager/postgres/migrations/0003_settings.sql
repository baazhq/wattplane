-- Inventory schema, version 3: settings.
--
-- One row per setting a person has stored, such as agent.report_interval.
-- A setting with no row has its default, which the inventory manager knows.
-- The inventory manager checks every value before it stores it, so the value
-- is plain text here: "2s", "150" or "autonomous".
-- Written by UpdateSettings.
CREATE TABLE settings (
    key        text        PRIMARY KEY CHECK (key <> ''),
    value      text        NOT NULL CHECK (value <> ''),
    updated_at timestamptz NOT NULL
);
