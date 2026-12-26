-- Passkeys (WebAuthn credentials) of users.
CREATE TABLE IF NOT EXISTS auth_passkey (
  id              BIGSERIAL       PRIMARY KEY
, user_id         BIGINT          NOT NULL
, name            VARCHAR(255)    NOT NULL
, user_handle     BYTEA           NOT NULL
, credential_id   BYTEA           NOT NULL
, credential      JSONB           NOT NULL

, created_at      TIMESTAMPTZ     NOT NULL
, last_used_at    TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_auth_passkey_user_id ON auth_passkey(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_auth_passkey_credential_id ON auth_passkey(credential_id);

-- Started registrations and logins, single use, live for 5 minutes.
CREATE TABLE IF NOT EXISTS auth_passkey_challenge (
  id            UUID            PRIMARY KEY
, kind          VARCHAR(32)     NOT NULL
, user_id       BIGINT          NOT NULL
, data          JSONB           NOT NULL

, created_at    TIMESTAMPTZ     NOT NULL
, expires_at    TIMESTAMPTZ     NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_auth_passkey_challenge_expires_at ON auth_passkey_challenge(expires_at);
