-- Inventory schema, version 23: the agent's test switch shows.
--
-- A node keeps whether its agent runs with the test switch: its GPUs are
-- simulated and it reports their power as real. NULL in a row stored
-- before this, until the node registers again.
--
-- replay_runs.gpu_mode takes 3: a run on servers that reported real GPUs
-- by the test switch.
ALTER TABLE nodes
    ADD COLUMN test_switch boolean;

ALTER TABLE replay_runs
    DROP CONSTRAINT replay_runs_gpu_mode_check,
    ADD CONSTRAINT replay_runs_gpu_mode_check CHECK (gpu_mode BETWEEN 1 AND 3);
