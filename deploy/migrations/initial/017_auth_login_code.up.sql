-- One-time login codes sent by email. Rows are removed a day after creation.
CREATE TABLE IF NOT EXISTS auth_login_code (
  id            UUID            PRIMARY KEY
, email         VARCHAR(254)    NOT NULL
, code_hash     BYTEA           NOT NULL
, attempts      BIGINT          NOT NULL DEFAULT 0

, created_at    TIMESTAMPTZ     NOT NULL
, expires_at    TIMESTAMPTZ     NOT NULL
, consumed_at   TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_auth_login_code_email ON auth_login_code(email);
CREATE INDEX IF NOT EXISTS idx_auth_login_code_created_at ON auth_login_code(created_at);
