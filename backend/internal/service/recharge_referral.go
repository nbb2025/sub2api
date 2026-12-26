package service

import (
	"context"
	"database/sql"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
)

// Stop new permanent referrals when enrollment closes. Existing bindings
// remain valid. A successful report can recruit until its campaign ends.
const teamReferralWindow = `(c.enabled AND (c.rules->>'end')::timestamptz>now() AND
    ((t.state='open' AND t.expires_at>now()) OR
     (t.state='won' AND coalesce((c.rules->>'report')::boolean,false))))`

// Only the new-account transaction invokes this. The link, inviter, invite
// counter and permanent status are committed atomically with the new account.
func (s *AuthService) bindTeamSignup(ctx context.Context, uid int64, token string) error {
	tx := dbent.TxFromContext(ctx)
	if tx == nil {
		return ErrServiceUnavailable
	}
	var inviter int64
	var permanent bool
	err := campaignRow(ctx, tx.Client(), `SELECT l.user_id,coalesce((c.rules->>'permanent_aff')::bool AND `+teamReferralWindow+`,false)
	FROM recharge_team_links l JOIN recharge_teams t ON t.code=l.team_code
	JOIN recharge_campaigns c ON c.id=t.campaign_id
	JOIN recharge_entries e ON e.team_code=l.team_code AND e.user_id=l.user_id AND e.state='counted'
	JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id AND o.eligible
	JOIN users u ON u.id=l.user_id AND u.deleted_at IS NULL AND u.status='active'
    WHERE l.token=$1 AND l.short_url IS NOT NULL FOR SHARE OF c,o`, []any{token}, &inviter, &permanent)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAffiliateCodeInvalid
	}
	if err != nil {
		return err
	}
	if !permanent {
		return nil
	}
	if inviter <= 0 || uid == inviter {
		return ErrAffiliateCodeInvalid
	}
	if s.affiliateService == nil || s.affiliateService.repo == nil || s.affiliateService.settingService == nil {
		return ErrServiceUnavailable
	}
	enabled, err := s.affiliateService.settingService.settingRepo.GetValue(ctx, SettingKeyAffiliateEnabled)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return err
	}
	if enabled != "true" {
		return nil
	}
	bound, err := s.affiliateService.repo.BindInviter(ctx, uid, inviter)
	if err != nil {
		return err
	}
	if !bound {
		return ErrAffiliateAlreadyBound
	}
	_, err = tx.Client().ExecContext(ctx, "INSERT INTO recharge_permanent_invites(invitee_id,inviter_id,token) VALUES($1,$2,$3)", uid, inviter, token)
	return err
}
