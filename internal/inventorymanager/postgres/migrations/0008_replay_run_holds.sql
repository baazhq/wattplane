-- Inventory schema, version 8: what a replay is compared with.
--
-- The fleet a run was replayed on, and what two fixed limits on every GPU
-- give for the same days by the simulator's model: the GPUs' highest
-- limit, and the best fixed limit. All NULL for runs stored before this
-- version; the two answers are NULL until the console has asked for them.
ALTER TABLE replay_runs
    ADD COLUMN fleet_gpus         integer          CHECK (fleet_gpus >= 0),
    ADD COLUMN fleet_base_w       double precision,
    ADD COLUMN gpu_min_w          double precision,
    ADD COLUMN gpu_max_w          double precision,
    ADD COLUMN reserve_margin_pct double precision,
    -- Each as {"found": true, "limit_w": 350, "hours": 24,
    -- "dark_seconds": 0, "gpu_energy_wh": 0, "lowest_charge_pct": 0}, or
    -- {"found": false, "reason": "..."}.
    ADD COLUMN full_power         jsonb,
    ADD COLUMN best_fixed         jsonb;
