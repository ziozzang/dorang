-- Failed upstream hops are counted separately from the delivered answer.
-- Zero in a historical row means no failed usage was recorded.
ALTER TABLE request_logs ADD COLUMN failed_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN failed_unmeasured INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN failed_unpriced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN failed_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE request_logs ADD COLUMN failed_cost_nano INTEGER NOT NULL DEFAULT 0;

ALTER TABLE usage_by_key_hour ADD COLUMN failed_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_key_hour ADD COLUMN failed_unmeasured INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_key_hour ADD COLUMN failed_unpriced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_key_hour ADD COLUMN failed_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_key_hour ADD COLUMN failed_cost_nano INTEGER NOT NULL DEFAULT 0;

ALTER TABLE usage_by_model_hour ADD COLUMN failed_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_model_hour ADD COLUMN failed_unmeasured INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_model_hour ADD COLUMN failed_unpriced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_model_hour ADD COLUMN failed_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_model_hour ADD COLUMN failed_cost_nano INTEGER NOT NULL DEFAULT 0;

ALTER TABLE usage_by_team_day ADD COLUMN failed_attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_team_day ADD COLUMN failed_unmeasured INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_team_day ADD COLUMN failed_unpriced INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_team_day ADD COLUMN failed_tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE usage_by_team_day ADD COLUMN failed_cost_nano INTEGER NOT NULL DEFAULT 0;
