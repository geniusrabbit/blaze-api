-- The user and account an OAuth grant belongs to. Third-party clients (MCP
-- connectors such as Claude or ChatGPT) are shared by many users, so the
-- owner of the client no longer identifies the user of the token. NULL keeps
-- the old meaning: the client's owner.
ALTER TABLE auth_session
  ADD COLUMN IF NOT EXISTS user_id    BIGINT,
  ADD COLUMN IF NOT EXISTS account_id BIGINT;
