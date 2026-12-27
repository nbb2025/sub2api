-- Invitation-only until both the campaign and the team have opted in.
ALTER TABLE recharge_campaigns ADD COLUMN IF NOT EXISTS plaza_enabled boolean NOT NULL DEFAULT false;
ALTER TABLE recharge_teams ADD COLUMN IF NOT EXISTS listing text NOT NULL DEFAULT 'private'
    CHECK (listing IN ('private','public','hidden'));
ALTER TABLE recharge_teams ADD COLUMN IF NOT EXISTS admin_note text NOT NULL DEFAULT '';
ALTER TABLE recharge_teams ADD COLUMN IF NOT EXISTS revision bigint NOT NULL DEFAULT 0;
ALTER TABLE recharge_teams ADD COLUMN IF NOT EXISTS opened_at timestamptz;
CREATE UNIQUE INDEX IF NOT EXISTS recharge_team_display_id ON recharge_teams(display_id);
CREATE INDEX IF NOT EXISTS recharge_team_admin_page ON recharge_teams(campaign_id,created_at DESC,display_id);
CREATE INDEX IF NOT EXISTS recharge_team_plaza ON recharge_teams(campaign_id,expires_at,display_id)
    WHERE state='open' AND listing='public';
CREATE TABLE IF NOT EXISTS recharge_team_events (
    id bigserial PRIMARY KEY,
    campaign_id bigint NOT NULL REFERENCES recharge_campaigns(id),
    team_id uuid,
    actor_id bigint NOT NULL,
    actor_role text NOT NULL,
    action text NOT NULL,
    changes jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS recharge_event_team ON recharge_team_events(campaign_id,team_id,id DESC);
