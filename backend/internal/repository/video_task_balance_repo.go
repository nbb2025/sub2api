package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *usageBillingRepository) ReserveVideoTaskBalance(ctx context.Context, id string, userID, apiKeyID int64, amount float64) error {
	if id == "" || userID <= 0 || apiKeyID <= 0 || amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return errors.New("invalid video task balance hold")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `INSERT INTO video_task_balance_holds (id, user_id, api_key_id, amount)
		VALUES ($1, $2, $3, $4)`, id, userID, apiKeyID, amount)
	if err != nil {
		return err
	}
	_, err = reserveUsageBillingBatchImageBalance(ctx, tx, &service.BatchImageBalanceHoldCommand{UserID: userID, HoldAmount: amount})
	if errors.Is(err, service.ErrBatchImageInsufficientBalance) {
		return service.ErrInsufficientBalance
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ReleaseUnboundVideoTaskBalance refunds only a hold that never acquired a
// durable task. It is safe to call after a SaveBailianVideoTask commit timeout.
func (r *usageBillingRepository) ReleaseUnboundVideoTaskBalance(ctx context.Context, id string) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	userID, err := refundVideoTaskBalance(ctx, tx, `DELETE FROM video_task_balance_holds
		WHERE id=$1 AND task_key IS NULL RETURNING user_id, amount`, id)
	if err != nil || userID == 0 {
		return userID, err
	}
	return userID, tx.Commit()
}

func (r *usageBillingRepository) ExpiredUnboundVideoTaskBalanceIDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM video_task_balance_holds
		WHERE task_key IS NULL AND created_at<=NOW()-INTERVAL '24 hours' ORDER BY created_at LIMIT 32`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func refundVideoTaskBalance(ctx context.Context, tx *sql.Tx, query, key string) (int64, error) {
	var userID int64
	var amount float64
	err := tx.QueryRowContext(ctx, query, key).Scan(&userID, &amount)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	_, err = settleVideoTaskBalance(ctx, tx, userID, amount, 0)
	return userID, err
}

func captureVideoTaskBalance(ctx context.Context, tx *sql.Tx, cmd *service.UsageBillingCommand) (*float64, error) {
	var amount float64
	err := tx.QueryRowContext(ctx, `DELETE FROM video_task_balance_holds
		WHERE id=$1 AND user_id=$2 AND api_key_id=$3 AND task_key=$4 RETURNING amount`,
		cmd.VideoBalanceHoldID, cmd.UserID, cmd.APIKeyID, cmd.AcceptedVideoTaskKey).Scan(&amount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("missing balance hold for accepted video task")
	}
	if err != nil {
		return nil, err
	}
	return settleVideoTaskBalance(ctx, tx, cmd.UserID, amount, cmd.BalanceCost)
}

func settleVideoTaskBalance(ctx context.Context, tx *sql.Tx, userID int64, held, cost float64) (*float64, error) {
	var balance float64
	err := tx.QueryRowContext(ctx, `UPDATE users SET balance=balance+$1-$2, frozen_balance=frozen_balance-$1, updated_at=NOW()
		WHERE id=$3 AND frozen_balance >= $1 AND (balance >= $2-$1 OR $2 <= $1) RETURNING balance`, held, cost, userID).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrInsufficientBalance
	}
	if err != nil {
		return nil, err
	}
	return &balance, nil
}
