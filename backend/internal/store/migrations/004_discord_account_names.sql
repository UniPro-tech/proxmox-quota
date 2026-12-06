-- Current writes omit these historical identity columns.
ALTER TABLE quota_delivery_attempts ALTER COLUMN discord_id SET DEFAULT '';
ALTER TABLE quota_pool_provisions ALTER COLUMN unique_user SET DEFAULT '';
