ALTER TABLE auth_session
  DROP COLUMN IF EXISTS account_id,
  DROP COLUMN IF EXISTS user_id;
