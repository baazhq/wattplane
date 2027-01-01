-- Inventory schema, version 2: limit recommendations.

-- What the node's agent does with the limits it is handed, as it said when
-- it registered: 0 not said, 1 recommend (a person applies them), 2
-- autonomous (the agent applies them).
ALTER TABLE nodes
    ADD COLUMN limit_mode smallint NOT NULL DEFAULT 0 CHECK (limit_mode BETWEEN 0 AND 2);

-- One row per limit recommended for one GPU on a node in recommend mode.
-- Written by ReportSamples, which also resolves it; DismissRecommendation
-- sets dismissed. A row is inserted as pending and changes status once.
CREATE TABLE recommendations (
    id                   bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at           timestamptz NOT NULL,
    gpu_uuid             text        NOT NULL REFERENCES gpus (uuid),
    -- Copied, so the record still reads correctly if the GPU moves nodes.
    cluster              text        NOT NULL,
    node_name            text        NOT NULL,
    -- The limit the GPU was enforcing when the recommendation was made.
    current_limit_mw     bigint      NOT NULL,
    recommended_limit_mw bigint      NOT NULL CHECK (recommended_limit_mw >= 0),
    -- Copied from the decision that set the recommended limit.
    reason               text        NOT NULL DEFAULT '',
    decision_id          bigint      REFERENCES decisions (id) ON DELETE SET NULL,
    --   pending:    waiting for a person
    --   applied:    the GPU reported the recommended limit as enforced
    --   dismissed:  a person dismissed it
    --   superseded: the wanted limit changed, the GPU was removed, or its
    --               node left recommend mode
    --   expired:    the site controller stopped renewing limits
    status               text        NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'applied', 'dismissed', 'superseded', 'expired')),
    -- When it stopped being pending.
    resolved_at          timestamptz,

    CHECK ((status = 'pending') = (resolved_at IS NULL))
);

-- A GPU has at most one pending recommendation.
CREATE UNIQUE INDEX recommendations_pending_gpu_idx ON recommendations (gpu_uuid) WHERE status = 'pending';
CREATE INDEX recommendations_created_at_idx ON recommendations (created_at DESC, id DESC);
CREATE INDEX recommendations_gpu_uuid_idx ON recommendations (gpu_uuid, created_at DESC, id DESC);
CREATE INDEX recommendations_decision_id_idx ON recommendations (decision_id);
