CREATE TABLE quota_collection_requests (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    status text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'ok', 'error', 'not_configured', 'confirming')),
    error text NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX quota_collection_requests_pending ON quota_collection_requests (status)
    WHERE status = 'pending';
