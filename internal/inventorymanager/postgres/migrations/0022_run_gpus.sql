-- A run keeps what kind of GPUs it was replayed on, and each GPU model with
-- its count: the line under a result is made of them, and of the speed the
-- run already keeps.

ALTER TABLE replay_runs
    -- 1 simulation, 2 real GPUs. NULL for a run stored without a fleet.
    ADD COLUMN gpu_mode smallint CHECK (gpu_mode BETWEEN 1 AND 2),
    -- [{"model": "NVIDIA L40S", "count": 8}], ordered by model. NULL for a
    -- run stored before the models were kept.
    ADD COLUMN gpu_models jsonb;

-- Every run stored until now was replayed on simulated GPUs: no agent
-- could say otherwise.
UPDATE replay_runs SET gpu_mode = 1 WHERE fleet_gpus IS NOT NULL;
