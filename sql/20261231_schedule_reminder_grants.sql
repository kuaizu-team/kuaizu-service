-- Run once after 20261212_schedule_reminders.sql, before starting either Go service.
-- Existing reservations have no recorded grant. Do not infer new permissions.
ALTER TABLE schedule_reminder_quota
  ADD COLUMN rejected_through BIGINT NOT NULL DEFAULT 0 COMMENT 'Last grant invalidated by WeChat';
ALTER TABLE schedule_reminder_event
  ADD COLUMN grant_id BIGINT NOT NULL DEFAULT 0 COMMENT 'Reserved wx_subscribe_status_history id',
  ADD INDEX idx_reminder_grant (grant_id, refunded);
