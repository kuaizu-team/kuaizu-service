-- Apply after the schedule migrations, before deploying the API.
-- No user content or share tokens are kept in this table.
CREATE TABLE IF NOT EXISTS schedule_write_request (
  user_id INT NOT NULL,
  operation VARCHAR(50) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  request_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  payload_hash BINARY(32) NOT NULL,
  result_id BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id, operation, request_key)
) ENGINE=InnoDB;
