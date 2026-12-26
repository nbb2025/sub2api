package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

// A private team depends on its link. Mint it outside the order transaction
// but before calling the payment provider. It stays inaccessible until payment.
func (s *PaymentService) prepareTeamInvite(ctx context.Context, orderID int64, transport http.RoundTripper) (err error) {
	defer func() {
		if err == nil {
			return
		}
		// Preflight did not hand the order off to a payment provider.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, _ = s.entClient.ExecContext(cleanup, `WITH failed AS (
			UPDATE payment_orders SET status='FAILED' WHERE id=$1 AND status='PENDING' AND paid_at IS NULL RETURNING id
		), released AS (
			UPDATE recharge_entries SET state='released' WHERE order_id IN (SELECT id FROM failed) RETURNING team_code
		) UPDATE recharge_teams SET state='expired' WHERE code IN (SELECT team_code FROM released) AND state='opening'`, orderID)
	}()
	var code string
	var uid int64
	err = campaignRow(ctx, s.entClient, "SELECT team_code,user_id FROM recharge_entries WHERE order_id=$1 AND state='reserved'", []any{orderID}, &code, &uid)
	if err != nil {
		return err
	}
	_, err = s.mintRechargeInvite(ctx, uid, code, true, transport)
	return err
}

// Only the session's own counted entry can generate a member invitation.
func (s *PaymentService) ShareRechargeTeam(ctx context.Context, uid int64, code string) (string, error) {
	return s.mintRechargeInvite(ctx, uid, code, false, http.DefaultTransport)
}

func (s *PaymentService) mintRechargeInvite(ctx context.Context, uid int64, code string, opening bool, transport http.RoundTripper) (string, error) {
	if _, err := uuid.Parse(code); err != nil {
		return "", campaignConflict("拼团无效")
	}
	cfg := rechargeLinks()
	if !cfg.configured() {
		return "", infraerrors.ServiceUnavailable("TEAM_LINK_UNCONFIGURED", "短链服务尚未配置")
	}
	var token, cached string
	err := campaignRow(ctx, s.entClient, `INSERT INTO recharge_team_links(team_code,user_id,token)
	SELECT t.code,e.user_id,$4::text
	FROM recharge_teams t JOIN recharge_campaigns c ON c.id=t.campaign_id JOIN recharge_entries e ON e.team_code=t.code
    JOIN `+rechargeOrders+` o ON o.id=e.order_id AND o.user_id=e.user_id
	WHERE t.code=$1 AND e.user_id=$2 AND (
	  ($3 AND t.state='opening' AND e.state='reserved' AND t.host_user_id=$2 AND t.expires_at>now()) OR
	  (NOT $3 AND o.eligible AND e.state='counted' AND ((t.state='open' AND t.expires_at>now() AND c.enabled)
	   OR (t.state='won' AND (c.rules->>'report')::bool))))
	FOR SHARE OF o ON CONFLICT(team_code,user_id) DO UPDATE SET team_code=excluded.team_code
	RETURNING token,coalesce(short_url,'')`, []any{code, uid, opening, uuid.NewString()}, &token, &cached)
	if errors.Is(err, sql.ErrNoRows) {
		return "", campaignConflict("仅已参团成员可分享有效拼团或战报")
	}
	if err != nil {
		return "", err
	}
	if cfg.validInvitation(cached, token) {
		return cached, nil
	}
	claim := uuid.NewString()
	res, err := s.entClient.ExecContext(ctx, `UPDATE recharge_team_links SET claim=$2,retry_after=now()+interval '10 seconds'
	WHERE token=$1 AND (retry_after IS NULL OR retry_after<now()) AND coalesce(short_url,'')=$3`, token, claim, cached)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", campaignConflict("短链生成中，请稍后重试")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	link, err := cfg.create(ctx, transport, token)
	if err != nil {
		return "", err
	}
	res, err = s.entClient.ExecContext(ctx, `UPDATE recharge_team_links l SET short_url=$1,claim=NULL,retry_after=NULL
	FROM recharge_teams t WHERE l.token=$2 AND l.claim=$3 AND t.code=l.team_code
	AND (t.state='won' OR (t.state IN ('opening','open') AND t.expires_at>now()))`, link, token, claim)
	if err != nil {
		return "", infraerrors.ServiceUnavailable("TEAM_LINK_UNAVAILABLE", "短链不可用，请稍后再试")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", campaignConflict("拼团状态已变化")
	}
	return link, nil
}

type rechargeLinkConfig struct{ origin, endpoint, key, host string }

func rechargeLinks() rechargeLinkConfig {
	return rechargeLinkConfig{
		origin:   strings.TrimRight(os.Getenv("RECHARGE_PUBLIC_ORIGIN"), "/"),
		endpoint: os.Getenv("RECHARGE_SHORTLINK_API"),
		key:      os.Getenv("RECHARGE_SHORTLINK_KEY"),
		host:     os.Getenv("RECHARGE_SHORTLINK_HOST"),
	}
}

var inviteWorkerKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{32,128}$`)

func (l rechargeLinkConfig) configured() bool {
	origin := httpsLink(l.origin)
	if l.selfHosted() && !inviteWorkerKey.MatchString(l.key) {
		return false
	}
	return origin != nil && origin.Path == "" && origin.RawQuery == "" && httpsLink(l.endpoint) != nil &&
		l.validLink("https://"+l.host+"/check") && !strings.EqualFold(origin.Host, l.host)
}

func httpsLink(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || u.Port() != "" || u.Fragment != "" {
		return nil
	}
	return u
}
func (l rechargeLinkConfig) validLink(raw string) bool {
	u := httpsLink(raw)
	return u != nil && strings.EqualFold(u.Host, l.host) && len(u.Path) > 1
}

func (l rechargeLinkConfig) selfHosted() bool {
	return l.endpoint == "https://"+l.host+"/v1/links"
}

// The first-party worker has a deterministic mapping. Check even cached
// responses so a stale key or wrong invite can never reassign a referral.
func (l rechargeLinkConfig) validInvitation(raw, token string) bool {
	if !l.validLink(raw) {
		return false
	}
	if !l.selfHosted() {
		return true
	}
	id, err := uuid.Parse(token)
	return err == nil && id.Version() == 4 && id.Variant() == uuid.RFC4122 && raw == "https://"+l.host+"/"+base64.RawURLEncoding.EncodeToString(id[:])
}

// The provider contract lives only here. Do not pass secrets to the browser,
// include them in errors or follow an API redirect with authorization attached.
func (l rechargeLinkConfig) create(ctx context.Context, transport http.RoundTripper, code string) (string, error) {
	if !l.configured() {
		return "", infraerrors.ServiceUnavailable("TEAM_LINK_UNCONFIGURED", "短链服务尚未配置")
	}
	unavailable := infraerrors.ServiceUnavailable("TEAM_LINK_UNAVAILABLE", "短链生成失败，请稍后再试")
	body, err := json.Marshal(map[string]string{"url": l.origin + "/team/" + url.PathEscape(code)})
	if err != nil {
		return "", unavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", unavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", code)
	if l.key != "" {
		req.Header.Set("Authorization", "Bearer "+l.key)
	}
	client := http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", unavailable
	}
	defer func() { _ = resp.Body.Close() }()
	var result struct {
		URL string `json:"short_url"`
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&result) != nil || !l.validInvitation(result.URL, code) {
		return "", unavailable
	}
	return result.URL, nil
}
