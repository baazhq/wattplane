-- Inventory schema, version 11: the history of GPU samples keeps the pod.

ALTER TABLE gpu_samples
    -- The pod that was using the GPU when the sample was taken, as
    -- gpus.pod_namespace and gpus.pod_name. NULL if no pod was, and in
    -- every row stored before this version.
    ADD COLUMN pod_namespace text,
    ADD COLUMN pod_name      text;
