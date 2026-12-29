CREATE TABLE IF NOT EXISTS video_task_balance_holds (
    id TEXT PRIMARY KEY,
    user_id BIGINT NOT NULL,
    api_key_id BIGINT NOT NULL,
    amount NUMERIC(20,8) NOT NULL CHECK (amount > 0),
    task_key TEXT UNIQUE REFERENCES bailian_video_tasks(task_key),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_video_task_balance_holds_unbound
    ON video_task_balance_holds (created_at) WHERE task_key IS NULL;
