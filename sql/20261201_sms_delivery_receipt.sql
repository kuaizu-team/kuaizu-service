CREATE TABLE IF NOT EXISTS sms_delivery_receipt (
  email_task_id BIGINT NOT NULL,
  provider_biz_id VARBINARY(255) NOT NULL,
  status ENUM('pending', 'delivered', 'failed') DEFAULT NULL,
  error_code VARCHAR(64) DEFAULT NULL,
  next_check_at DATETIME NOT NULL,
  PRIMARY KEY (email_task_id, provider_biz_id),
  CONSTRAINT fk_sms_delivery_receipt_task
    FOREIGN KEY (email_task_id) REFERENCES email_task(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
