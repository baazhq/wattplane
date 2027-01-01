-- Inventory schema, version 15: the settings a program is running with.
--
-- One row per setting whose value a program reported: today the site
-- controller's controller.* settings. The value is the one in force in
-- that program, whether it came from the settings table, the program's
-- config file or its built-in default, as text in the form the settings
-- table uses. The console shows it for a setting with no stored value.
-- Written by ReportRunningSettings, which the controller calls when it
-- starts and when a value changes. reported_at is when the value last
-- changed, not when the program last reported.
CREATE TABLE running_settings (
    key         text        PRIMARY KEY CHECK (key <> ''),
    value       text        NOT NULL CHECK (value <> ''),
    reported_at timestamptz NOT NULL
);
