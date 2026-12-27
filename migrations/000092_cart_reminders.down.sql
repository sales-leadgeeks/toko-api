SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS marketing_messages;
ALTER TABLE carts DROP COLUMN IF EXISTS reminded_at;
ALTER TABLE user_privacy_preferences DROP COLUMN IF EXISTS cart_reminders;
