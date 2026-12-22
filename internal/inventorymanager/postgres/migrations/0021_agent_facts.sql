-- Inventory schema, version 21: what each agent says it is, and a third
-- limit mode.
--
-- nodes.limit_mode takes 3, restore: the agent sets every GPU to its default
-- limit once and then acts as in recommend mode.
--
-- A node keeps whether its agent makes up the power its GPUs draw
-- (simulated GPUs) and whether the agent can set a limit. NULL in a row
-- stored before this, until the node registers again: nothing is known.
--
-- A GPU keeps where its limit range came from, 1 the driver and 2 the
-- agent's table of GPU products; 0 in a row stored before this. It also
-- keeps what the driver said when it refused the last limit the agent tried
-- to set, with the latest sample: NULL when the last set went through or
-- none was tried.
ALTER TABLE nodes
    ADD COLUMN simulated_power boolean,
    ADD COLUMN can_set_limits  boolean;

ALTER TABLE gpus
    ADD COLUMN limit_range_source smallint NOT NULL DEFAULT 0,
    ADD COLUMN limit_error        text;

ALTER TABLE nodes
    DROP CONSTRAINT nodes_limit_mode_check,
    ADD CONSTRAINT nodes_limit_mode_check CHECK (limit_mode BETWEEN 0 AND 3);
