-- Neither seeing a notification nor revealing a ticket awards any money.
-- A notification is optional and at most once. An unread result is durable
-- and remains available in history, even after the campaign ends.
ALTER TABLE recharge_rewards ADD COLUMN IF NOT EXISTS notified_at timestamptz;
ALTER TABLE recharge_rewards ADD COLUMN IF NOT EXISTS revealed_at timestamptz;
-- New rewards store the display name at settlement. For older rewards
-- remember the original title once, on the first edit, without a backfill.
ALTER TABLE recharge_rewards ADD COLUMN IF NOT EXISTS award_title text;
ALTER TABLE recharge_campaigns ADD COLUMN IF NOT EXISTS legacy_title text;
ALTER TABLE recharge_campaigns ADD COLUMN IF NOT EXISTS revision bigint NOT NULL DEFAULT 0;
