//go:build unit

package service

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestSharedBackupMinuteAndOperationAcrossInstances(t *testing.T) {
	raw := os.Getenv("SUB2API_TEST_BACKUP_DATABASE_URL")
	if raw == "" {
		t.Skip("set SUB2API_TEST_BACKUP_DATABASE_URL to an isolated PostgreSQL database")
	}
	u, err := url.Parse(raw)
	require.NoError(t, err)
	db, err := sql.Open("postgres", raw)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("CREATE TEMPORARY TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at TIMESTAMPTZ)")
	require.NoError(t, err)
	port, err := strconv.Atoi(u.Query().Get("port"))
	if err != nil {
		port, _ = strconv.Atoi(u.Port())
	}
	if port == 0 {
		port = 5432
	}
	host := u.Hostname()
	if host == "" {
		host = u.Query().Get("host")
	}
	password, _ := u.User.Password()
	dbCfg := &config.DatabaseConfig{Host: host, Port: port, User: u.User.Username(), Password: password, DBName: u.Path[1:], SSLMode: u.Query().Get("sslmode")}
	a, b := &BackupService{shared: true, db: db, dbCfg: dbCfg}, &BackupService{shared: true, db: db, dbCfg: dbCfg}
	ctx := context.Background()
	sched := &BackupScheduleConfig{Enabled: true, CronExpr: "CRON_TZ=UTC 0 2 * * *"}
	at := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	won, err := a.claimScheduledMinute(ctx, sched, at)
	require.NoError(t, err)
	require.True(t, won)
	won, err = b.claimScheduledMinute(ctx, sched, at)
	require.NoError(t, err)
	require.False(t, won)
	won, err = b.claimScheduledMinute(ctx, sched, at.Add(time.Minute))
	require.NoError(t, err)
	require.False(t, won)
	sched.Enabled = false
	won, err = b.claimScheduledMinute(ctx, sched, at.Add(24*time.Hour))
	require.NoError(t, err)
	require.False(t, won)
	release, err := a.acquireBackupOperation(ctx, false)
	require.NoError(t, err)
	_, err = b.acquireBackupOperation(ctx, true)
	release()
	require.ErrorIs(t, err, ErrBackupOperationInProgress)
	release, err = b.acquireBackupOperation(ctx, true)
	require.NoError(t, err)
	defer release()
	_, err = a.acquireBackupOperation(ctx, false)
	require.ErrorIs(t, err, ErrBackupOperationInProgress)
}

func TestPeerChangeToBackupBucketRefreshesClient(t *testing.T) {
	count := 0
	s := &BackupService{storeFactory: func(_ context.Context, _ *BackupS3Config) (BackupObjectStore, error) {
		count++
		return newMockObjectStore(), nil
	}}
	cfg := BackupS3Config{Bucket: "one"}
	first, err := s.getOrCreateStore(t.Context(), &cfg)
	require.NoError(t, err)
	same, err := s.getOrCreateStore(t.Context(), &cfg)
	require.NoError(t, err)
	require.Same(t, first, same)
	cfg.Bucket = "two"
	second, err := s.getOrCreateStore(t.Context(), &cfg)
	require.NoError(t, err)
	require.NotSame(t, first, second)
	require.Equal(t, 2, count)
}
