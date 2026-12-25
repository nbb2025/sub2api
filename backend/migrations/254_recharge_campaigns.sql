-- The published terms never change. Disabling a campaign stops new teams, not existing obligations.
CREATE TABLE IF NOT EXISTS recharge_campaigns (
    id BIGSERIAL PRIMARY KEY,
    rules JSONB NOT NULL,
    remaining JSONB NOT NULL DEFAULT '[]'::jsonb,
    enabled BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS recharge_one_draw ON recharge_campaigns ((rules->>'currency'))
    WHERE enabled AND rules->>'kind' = 'draw';

CREATE TABLE IF NOT EXISTS recharge_teams (
    code TEXT PRIMARY KEY,
    campaign_id BIGINT NOT NULL REFERENCES recharge_campaigns(id),
    host_user_id BIGINT NOT NULL REFERENCES users(id),
    display_id UUID NOT NULL DEFAULT gen_random_uuid(),
    price JSONB NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('opening','open','won','expired')),
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    won_at TIMESTAMPTZ,
    sprint_until TIMESTAMPTZ,
    sprint_won BOOLEAN NOT NULL DEFAULT false,
    relay_roll INTEGER,
    shared_roll INTEGER,
    leader_roll INTEGER,
    bonus_rate INTEGER
);
CREATE INDEX IF NOT EXISTS recharge_teams_active ON recharge_teams(campaign_id,state,expires_at);
CREATE TABLE IF NOT EXISTS recharge_entries (
    order_id BIGINT PRIMARY KEY REFERENCES payment_orders(id),
    campaign_id BIGINT NOT NULL REFERENCES recharge_campaigns(id),
    user_id BIGINT NOT NULL,
    team_code TEXT REFERENCES recharge_teams(code),
    state TEXT NOT NULL CHECK (state IN ('reserved','counted','released')),
    hold_until TIMESTAMPTZ NOT NULL,
    draws INTEGER NOT NULL DEFAULT 0,
    draw_campaign_id BIGINT REFERENCES recharge_campaigns(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX IF NOT EXISTS recharge_team_member ON recharge_entries(team_code,user_id)
    WHERE state <> 'released';
CREATE INDEX IF NOT EXISTS recharge_entries_draw_cap ON recharge_entries(user_id,coalesce(draw_campaign_id,campaign_id)) WHERE state='counted' AND draws>0;
CREATE INDEX IF NOT EXISTS recharge_entries_campaign ON recharge_entries(campaign_id);
CREATE INDEX IF NOT EXISTS recharge_entries_user ON recharge_entries(user_id,campaign_id,order_id DESC);
CREATE INDEX IF NOT EXISTS recharge_entries_pending ON recharge_entries(campaign_id,order_id) WHERE state='reserved';

-- slot=-1: leader bonus. slot=0: group credit. slot>0: one draw, including non-winning outcomes.
CREATE TABLE IF NOT EXISTS recharge_rewards (
    order_id BIGINT NOT NULL REFERENCES recharge_entries(order_id),
    slot INTEGER NOT NULL CHECK (slot BETWEEN -1 AND 100),
    cents BIGINT NOT NULL CHECK (cents >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    credited_at TIMESTAMPTZ,
    retry_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(order_id,slot)
);
CREATE INDEX IF NOT EXISTS recharge_rewards_pending ON recharge_rewards(order_id) WHERE credited_at IS NULL;

CREATE TABLE IF NOT EXISTS recharge_team_links (
    token TEXT PRIMARY KEY,
    team_code TEXT NOT NULL REFERENCES recharge_teams(code),
    user_id BIGINT NOT NULL REFERENCES users(id),
    short_url TEXT UNIQUE,
    claim TEXT,
    retry_after TIMESTAMPTZ,
    UNIQUE(team_code,user_id),
    UNIQUE(token,user_id)
);
CREATE TABLE IF NOT EXISTS recharge_permanent_invites (
    invitee_id BIGINT PRIMARY KEY REFERENCES users(id),
    inviter_id BIGINT NOT NULL REFERENCES users(id),
    token TEXT NOT NULL,
    FOREIGN KEY(token,inviter_id) REFERENCES recharge_team_links(token,user_id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (invitee_id <> inviter_id)
);
CREATE INDEX IF NOT EXISTS recharge_invites_parent ON recharge_permanent_invites(inviter_id);
-- At most one team card per ordinary order, usable once. Card rewards are
-- separate from the ordinary draw even if both ran for the same payment.
CREATE TABLE IF NOT EXISTS recharge_cards (
    order_id BIGINT PRIMARY KEY REFERENCES payment_orders(id),
    campaign_id BIGINT NOT NULL REFERENCES recharge_campaigns(id),
    user_id BIGINT NOT NULL,
    price JSONB NOT NULL,
    hold_until TIMESTAMPTZ NOT NULL,
    state TEXT NOT NULL CHECK (state IN ('pending','ready','used','void')),
    token TEXT NOT NULL UNIQUE,
    claim_until TIMESTAMPTZ,
    team_code TEXT UNIQUE REFERENCES recharge_teams(code),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((state = 'used') = (team_code IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS recharge_card_owner ON recharge_cards(user_id,campaign_id);
CREATE INDEX IF NOT EXISTS recharge_card_stock ON recharge_cards(campaign_id,state);
