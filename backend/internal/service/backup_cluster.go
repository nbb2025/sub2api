package service

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/robfig/cron/v3"
)

func (s *BackupService) claimScheduledMinute(ctx context.Context, cfg *BackupScheduleConfig, tick time.Time) (bool, error) {
	if cfg == nil || !cfg.Enabled {
		return false, nil
	}
	schedule, err := cron.ParseStandard(cfg.CronExpr)
	if err != nil || !schedule.Next(tick.Add(-time.Minute)).Equal(tick) {
		return false, err
	}
	if s.db == nil {
		return false, errors.New("shared backup requires a database connection")
	}
	// Keep a durable watermark. Even a fast backup that finishes before the
	// second node's cron tick must not run twice for the same minute.
	result, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value,updated_at)
		VALUES('backup_last_scheduled_minute',$1,now()) ON CONFLICT(key)
		DO UPDATE SET value=EXCLUDED.value,updated_at=now() WHERE settings.value < EXCLUDED.value`, tick.UTC().Format(time.RFC3339))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

// Manual jobs and scheduled jobs share one lock with restores. Use a separate
// PostgreSQL session so long-running jobs never monopolize the request pool.
func (s *BackupService) acquireBackupOperation(ctx context.Context, restore bool) (func(), error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.backingUp {
		return nil, ErrBackupInProgress
	}
	if s.restoring {
		return nil, ErrRestoreInProgress
	}
	var unlock func()
	if s.shared {
		guard, err := sql.Open("postgres", s.dbCfg.DSN())
		if err != nil {
			return nil, err
		}
		release, ok, err := tryAcquireDBAdvisoryLockWithError(ctx, guard, hashAdvisoryLockID("backup:operation"))
		if err != nil || !ok {
			_ = guard.Close()
			if err != nil {
				return nil, err
			}
			// The peer may be doing either operation.
			return nil, ErrBackupOperationInProgress
		}
		unlock = func() {
			release()
			_ = guard.Close()
		}
	}
	s.restoring, s.backingUp = restore, !restore
	return func() {
		s.opMu.Lock()
		defer s.opMu.Unlock()
		if unlock != nil {
			unlock()
		}
		s.restoring, s.backingUp = false, false
	}, nil
}
