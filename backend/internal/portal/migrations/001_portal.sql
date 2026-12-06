CREATE TABLE portal_users (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issuer text NOT NULL,
    subject text NOT NULL,
    name text NOT NULL,
    last_role text NOT NULL CHECK (last_role IN ('admin', 'user')),
    last_seen timestamptz NOT NULL DEFAULT now(),
    max_vms bigint NOT NULL DEFAULT 0 CHECK (max_vms >= 0),
    max_vcpu bigint NOT NULL DEFAULT 0 CHECK (max_vcpu >= 0),
    max_memory bigint NOT NULL DEFAULT 0 CHECK (max_memory >= 0),
    max_disk bigint NOT NULL DEFAULT 0 CHECK (max_disk >= 0),
    UNIQUE (issuer, subject)
);

CREATE TABLE portal_policy (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL DEFAULT 1,
    entries jsonb NOT NULL DEFAULT '[]'
);
INSERT INTO portal_policy DEFAULT VALUES;

CREATE SEQUENCE portal_vmids START 10000 MAXVALUE 999999999;
CREATE TABLE portal_vms (
    id bigint PRIMARY KEY CHECK (id BETWEEN 100 AND 999999999),
    owner_id bigint NOT NULL REFERENCES portal_users,
    node text NOT NULL,
    name text NOT NULL,
    marker text UNIQUE NOT NULL,
    revision bigint NOT NULL DEFAULT 1,
    state text NOT NULL CHECK (state IN ('pending', 'active', 'deleted')),
    vcpu bigint NOT NULL DEFAULT 0 CHECK (vcpu >= 0),
    memory bigint NOT NULL DEFAULT 0 CHECK (memory >= 0),
    disk bigint NOT NULL DEFAULT 0 CHECK (disk >= 0)
);
CREATE INDEX portal_vms_owner ON portal_vms(owner_id, state);

CREATE TABLE portal_operations (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_id bigint NOT NULL REFERENCES portal_users,
    owner_id bigint NOT NULL REFERENCES portal_users,
    vm_id bigint REFERENCES portal_vms,
    action text NOT NULL,
    request_key text,
    request_hash text,
    state text NOT NULL CHECK (state IN
        ('queued', 'dispatching', 'running', 'verifying', 'uncertain', 'succeeded', 'failed')),
    message text NOT NULL DEFAULT '',
    plan jsonb,
    upid text UNIQUE,
    outcome text,
    dispatched_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    reserve_vms bigint NOT NULL DEFAULT 0,
    reserve_vcpu bigint NOT NULL DEFAULT 0,
    reserve_memory bigint NOT NULL DEFAULT 0,
    reserve_disk bigint NOT NULL DEFAULT 0,
    UNIQUE (actor_id, request_key)
);
CREATE INDEX portal_operations_pending ON portal_operations(updated_at)
    WHERE state NOT IN ('succeeded', 'failed');
CREATE INDEX portal_operations_owner ON portal_operations(owner_id, id DESC);
CREATE INDEX portal_operations_vm ON portal_operations(vm_id, id DESC);

CREATE TABLE portal_vm_locks (
    vm_id bigint PRIMARY KEY REFERENCES portal_vms,
    operation_id bigint NOT NULL REFERENCES portal_operations
);

CREATE TABLE portal_backups (
    id bigint PRIMARY KEY REFERENCES portal_operations,
    owner_id bigint NOT NULL REFERENCES portal_users,
    vm_id bigint NOT NULL REFERENCES portal_vms,
    node text NOT NULL,
    storage text NOT NULL,
    volid text NOT NULL,
    config_hash text NOT NULL,
    notes text NOT NULL,
    vcpu bigint NOT NULL,
    memory bigint NOT NULL,
    disk bigint NOT NULL,
    created_at timestamptz NOT NULL,
    UNIQUE (node, volid)
);
CREATE INDEX portal_backups_owner ON portal_backups(owner_id, id DESC);
