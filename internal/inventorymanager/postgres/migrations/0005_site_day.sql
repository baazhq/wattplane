-- Inventory schema, version 5: what replaying a day at a site needs.
--
-- The site's own time of day on each reading, the battery pacing behind
-- each tick's budget, the workload class of each GPU, and the history of
-- GPU samples and node power. Every column added to a table that already
-- exists is nullable, so the rows stored before stay valid.

ALTER TABLE supply_readings
    -- The time at the site when the reading was taken, from the inverters'
    -- own clock. NULL if no inverter reported a time. A day replayed faster
    -- than real time moves this clock, not read_at.
    ADD COLUMN site_time        timestamptz,
    -- Battery energy stored above the reserve, summed over the inverters,
    -- in watt-hours.
    ADD COLUMN usable_wh        double precision CHECK (usable_wh >= 0),
    -- The battery power the plan was allowed to count on.
    ADD COLUMN battery_share_mw bigint CHECK (battery_share_mw >= 0),
    -- What the plan could hand out, before the margin was taken off.
    ADD COLUMN budget_mw        bigint CHECK (budget_mw >= 0),
    -- How the budget was set, as a short stable word: supply,
    -- battery_paced or held.
    ADD COLUMN budget_rule      text CHECK (budget_rule <> '');
-- The new columns are left out of the table's all-or-nothing CHECK: a good
-- reading may have none of them.

ALTER TABLE inverter_readings
    -- The time on this inverter's own clock when it was read. NULL if it
    -- reported none.
    ADD COLUMN site_time timestamptz;

-- More of the latest sample: what the GPU is working for.
ALTER TABLE gpus
    -- 0 unspecified, 1 firm, 2 flexible.
    ADD COLUMN workload_class smallint CHECK (workload_class BETWEEN 0 AND 2),
    -- The pod using the GPU. NULL if no pod is.
    ADD COLUMN pod_namespace  text,
    ADD COLUMN pod_name       text;

ALTER TABLE decisions
    -- The GPU's workload class when the decision was made. Copied, so the
    -- record still reads correctly after the GPU's work changes.
    ADD COLUMN workload_class smallint CHECK (workload_class BETWEEN 0 AND 2);

-- One row per GPU per report of its node: the history of samples, where
-- gpus keeps only the latest. Rows are only ever inserted.
CREATE TABLE gpu_samples (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    gpu_uuid          text        NOT NULL REFERENCES gpus (uuid),
    -- The node the GPU was on.
    node_id           bigint      NOT NULL REFERENCES nodes (id),
    -- When the agent took the sample, by the node's clock.
    sampled_at        timestamptz NOT NULL,
    recorded_at       timestamptz NOT NULL DEFAULT now(),
    power_draw_mw     bigint      NOT NULL,
    enforced_limit_mw bigint      NOT NULL,
    -- The limit wanted for the GPU at that moment. NULL if none had been
    -- decided.
    desired_limit_mw  bigint,
    gpu_temp_c        integer,
    utilization_pct   double precision,
    -- The GPU's lifetime energy counter.
    energy_mj         numeric(20, 0),
    -- 0 unspecified, 1 firm, 2 flexible.
    workload_class    smallint    CHECK (workload_class BETWEEN 0 AND 2)
);

CREATE INDEX gpu_samples_recorded_at_idx ON gpu_samples (recorded_at DESC, id DESC);
CREATE INDEX gpu_samples_gpu_uuid_idx ON gpu_samples (gpu_uuid, recorded_at DESC, id DESC);

-- One row per reading of a node's power from its BMC: the history, where
-- nodes keeps only the latest. Rows are only ever inserted.
CREATE TABLE node_power_samples (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    node_id        bigint      NOT NULL REFERENCES nodes (id),
    -- When the agent read the BMC, by the node's clock.
    read_at        timestamptz NOT NULL,
    recorded_at    timestamptz NOT NULL DEFAULT now(),
    base_power_mw  bigint      NOT NULL CHECK (base_power_mw >= 0),
    total_power_mw bigint      NOT NULL CHECK (total_power_mw >= 0),
    -- Where base_power_mw is from, as nodes.base_power_source.
    source         smallint    NOT NULL DEFAULT 0 CHECK (source BETWEEN 0 AND 2)
);

CREATE INDEX node_power_samples_recorded_at_idx ON node_power_samples (recorded_at DESC, id DESC);
CREATE INDEX node_power_samples_node_id_idx ON node_power_samples (node_id, recorded_at DESC, id DESC);
