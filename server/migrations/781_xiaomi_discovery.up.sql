CREATE UNLOGGED TABLE xiaomi_discovery (
    workspace_id uuid NOT NULL,
    user_id uuid NOT NULL,
    devices jsonb NOT NULL,
    reported_at timestamptz NOT NULL DEFAULT now()
);
