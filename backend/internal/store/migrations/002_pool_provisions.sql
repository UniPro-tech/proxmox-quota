CREATE TABLE quota_pool_provisions (
    proxmox_user text PRIMARY KEY,
    pool_id text UNIQUE NOT NULL,
    unique_user text NOT NULL,
    roles text[] NOT NULL,
    marker text NOT NULL,
    cpu_limit bigint NOT NULL CHECK (cpu_limit >= 0),
    memory_limit bigint NOT NULL CHECK (memory_limit >= 0),
    vm_limit bigint NOT NULL CHECK (vm_limit >= 0),
    completed boolean NOT NULL DEFAULT false,
    last_attempt_at timestamptz,
    error text NOT NULL DEFAULT ''
);

CREATE TABLE quota_pool_provision_status (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    last_attempt_at timestamptz,
    error text NOT NULL DEFAULT ''
);

INSERT INTO quota_pool_provision_status DEFAULT VALUES;
