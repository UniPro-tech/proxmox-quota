CREATE TABLE quota_collection (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    cluster_id text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'waiting'
        CHECK (status IN ('waiting', 'ok', 'error', 'not_configured', 'confirming')),
    last_attempt_at timestamptz,
    last_success_at timestamptz,
    error text NOT NULL DEFAULT '',
    missing_ids integer[] NOT NULL DEFAULT '{}'
);

INSERT INTO quota_collection DEFAULT VALUES;

CREATE TABLE quota_observed_pools (
    id text PRIMARY KEY
);

CREATE TABLE quota_vms (
    id integer PRIMARY KEY,
    uid text NOT NULL,
    name text NOT NULL,
    node text NOT NULL,
    pool_id text NOT NULL,
    status text NOT NULL,
    template boolean NOT NULL,
    cpu bigint NOT NULL CHECK (cpu > 0),
    memory_mib bigint NOT NULL CHECK (memory_mib > 0)
);
CREATE INDEX quota_vms_pool ON quota_vms (pool_id, id);

CREATE TABLE quota_pools (
    id text PRIMARY KEY,
    proxmox_user text UNIQUE NOT NULL,
    unique_user text NOT NULL DEFAULT '',
    cpu_limit bigint NOT NULL CHECK (cpu_limit >= 0),
    memory_limit bigint NOT NULL CHECK (memory_limit >= 0),
    vm_limit bigint NOT NULL CHECK (vm_limit >= 0),
    cpu_used bigint NOT NULL DEFAULT 0,
    memory_used bigint NOT NULL DEFAULT 0,
    vms_used bigint NOT NULL DEFAULT 0,
    exceeded jsonb NOT NULL DEFAULT '[]',
    collected_at timestamptz,
    discord_id text NOT NULL DEFAULT '',
    link_status text NOT NULL DEFAULT 'pending'
        CHECK (link_status IN ('pending', 'ok', 'unlinked', 'error')),
    link_error text NOT NULL DEFAULT '',
    link_checked_at timestamptz,
    link_success_at timestamptz
);
CREATE UNIQUE INDEX quota_pools_unique_user ON quota_pools (unique_user) WHERE unique_user <> '';

CREATE TABLE quota_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    enabled boolean NOT NULL DEFAULT false,
    reminder_hours integer NOT NULL DEFAULT 72 CHECK (reminder_hours BETWEEN 1 AND 8760),
    webhook_key text NOT NULL DEFAULT '',
    webhook_pause_until timestamptz,
    webhook_error text NOT NULL DEFAULT ''
);

INSERT INTO quota_settings DEFAULT VALUES;

CREATE TABLE quota_episodes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    pool_id text NOT NULL,
    opened_at timestamptz NOT NULL,
    closed_at timestamptz,
    last_terminal_at timestamptz,
    next_reminder_at timestamptz
);
CREATE UNIQUE INDEX quota_episodes_active ON quota_episodes (pool_id) WHERE closed_at IS NULL;

CREATE TABLE quota_deliveries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    episode_id bigint NOT NULL REFERENCES quota_episodes (id),
    kind text NOT NULL CHECK (kind IN ('initial', 'reminder')),
    status text NOT NULL CHECK (status IN ('queued', 'sending', 'retry', 'sent', 'unknown', 'failed', 'canceled')),
    next_attempt_at timestamptz,
    attempts integer NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX quota_deliveries_pending ON quota_deliveries (episode_id)
    WHERE status IN ('queued', 'retry', 'sending');
CREATE INDEX quota_deliveries_by_episode ON quota_deliveries (episode_id, id DESC);

CREATE TABLE quota_delivery_attempts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    delivery_id bigint NOT NULL REFERENCES quota_deliveries (id),
    attempt integer NOT NULL,
    pool_id text NOT NULL,
    proxmox_user text NOT NULL,
    discord_id text NOT NULL,
    started_at timestamptz NOT NULL,
    finished_at timestamptz,
    status text NOT NULL CHECK (status IN ('sending', 'retry', 'sent', 'unknown', 'failed', 'blocked')),
    retry_at timestamptz,
    reason text NOT NULL DEFAULT '',
    message_id text NOT NULL DEFAULT '',
    collected_at timestamptz NOT NULL,
    exceeded jsonb NOT NULL,
    UNIQUE (delivery_id, attempt)
);

CREATE TABLE quota_admin_audit (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    happened_at timestamptz NOT NULL DEFAULT now(),
    caller text NOT NULL,
    oidc_issuer text NOT NULL,
    oidc_subject text NOT NULL,
    session_id text NOT NULL,
    request_id text UNIQUE NOT NULL,
    action text NOT NULL,
    target text NOT NULL
);
