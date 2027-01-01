-- Inventory schema, version 6: the night the day's plan saves for.

ALTER TABLE supply_readings
    -- The energy the batteries should hold for the night the plan was
    -- looking at, in watt-hours. NULL unless a time to be ready for the
    -- night by is stored (controller.ready_by) and the battery is paced.
    -- budget_rule takes one more word with it: night_saving, on a reading
    -- whose usable energy was below this.
    ADD COLUMN night_need_wh double precision CHECK (night_need_wh >= 0);
