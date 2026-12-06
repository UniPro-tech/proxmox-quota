ALTER TABLE quota_deliveries
    DROP CONSTRAINT quota_deliveries_kind_check,
    ADD CONSTRAINT quota_deliveries_kind_check CHECK (kind IN ('initial', 'reminder', 'resolution')),
    ADD COLUMN resolution_owner text,
    ADD COLUMN resolution_collected_at timestamptz,
    ADD CONSTRAINT quota_deliveries_resolution_snapshot_check CHECK (
        kind <> 'resolution' OR (resolution_owner IS NOT NULL AND resolution_collected_at IS NOT NULL)
    );

DROP INDEX quota_deliveries_pending;
CREATE UNIQUE INDEX quota_deliveries_pending ON quota_deliveries (episode_id)
    WHERE kind <> 'resolution' AND status IN ('queued', 'retry', 'sending');
CREATE UNIQUE INDEX quota_deliveries_resolution ON quota_deliveries (episode_id) WHERE kind = 'resolution';
