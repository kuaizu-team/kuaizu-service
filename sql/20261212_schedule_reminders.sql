-- MySQL 8+. Run before deploying the server. No historical authorizations are inferred.
SET NAMES utf8mb4;
CREATE TABLE IF NOT EXISTS schedule_reminder_quota (
  user_id INT NOT NULL,
  biz_key VARCHAR(50) NOT NULL,
  remaining BIGINT UNSIGNED NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id,biz_key),
  KEY idx_reminder_available (biz_key,remaining,user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS schedule_reminder_event (
  schedule_id BIGINT NOT NULL,
  biz_key VARCHAR(50) NOT NULL,
  slot VARCHAR(20) NOT NULL,
  delivery_id BIGINT NOT NULL,
  refunded TINYINT NOT NULL DEFAULT 0,
  PRIMARY KEY (schedule_id,biz_key,slot),
  UNIQUE KEY uk_reminder_delivery (delivery_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Match on business key. A conflicting template owned by another key must fail visibly.
START TRANSACTION;
INSERT INTO msg_template_config (biz_key,template_id,template_title,content_json,page_path,enabled)
SELECT 'MSG_SCHEDULE_BOOKING','-c-HHjShrSq6qHYxJ0lTTRZ0dO5BACx_cbtglVIpHlQ','预约提醒',
 JSON_OBJECT('title','thing3','person','thing9','start','time42','end','time43','remark','thing7'),'pages/schedule/schedule',1
WHERE NOT EXISTS (SELECT 1 FROM msg_template_config WHERE biz_key='MSG_SCHEDULE_BOOKING');
INSERT INTO msg_template_config (biz_key,template_id,template_title,content_json,page_path,enabled)
SELECT 'MSG_SCHEDULE_REMINDER','jMSc04KEjbwPCkD1-jf9em9gv5WznYyivrWxSVVYc58','日程提醒',
 JSON_OBJECT('title','thing6','start','time1','end','time2','remark','thing4'),'pages/schedule/schedule',1
WHERE NOT EXISTS (SELECT 1 FROM msg_template_config WHERE biz_key='MSG_SCHEDULE_REMINDER');
COMMIT;
SELECT biz_key,template_id,enabled,content_json FROM msg_template_config
WHERE biz_key IN ('MSG_SCHEDULE_BOOKING','MSG_SCHEDULE_REMINDER');
