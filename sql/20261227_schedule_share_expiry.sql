-- NULL denotes a revocable calendar link with no expiration.
ALTER TABLE schedule_share MODIFY expires_at DATETIME NULL;
ALTER TABLE schedule_privacy ALTER COLUMN team_details SET DEFAULT 1, ALTER COLUMN member_contacts SET DEFAULT 1;
