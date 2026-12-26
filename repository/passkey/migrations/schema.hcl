// Schema for the "passkey" repository domain, described directly in
// Atlas HCL (the source of truth for `atlas migrate diff`), rather than
// generated from the Go/GORM structs. Keep this in sync with them by hand
// when they change. See docs/MIGRATIONS.md.

schema "public" {}

table "auth_passkey" {
  schema = schema.public

  column "id" {
    null = false
    type = bigserial
  }
  column "user_id" {
    null = false
    type = bigint
  }
  column "name" {
    null = false
    type = character_varying(255)
  }
  column "user_handle" {
    null = false
    type = bytea
  }
  column "credential_id" {
    null = false
    type = bytea
  }
  column "credential" {
    null = false
    type = jsonb
  }
  column "created_at" {
    null = false
    type = timestamptz
  }
  column "last_used_at" {
    null = true
    type = timestamptz
  }
  primary_key {
    columns = [column.id]
  }
  index "idx_auth_passkey_credential_id" {
    unique  = true
    columns = [column.credential_id]
  }
  index "idx_auth_passkey_user_id" {
    columns = [column.user_id]
  }
}

table "auth_passkey_challenge" {
  schema = schema.public

  column "id" {
    null = false
    type = uuid
  }
  column "kind" {
    null = false
    type = character_varying(32)
  }
  column "user_id" {
    null = false
    type = bigint
  }
  column "data" {
    null = false
    type = jsonb
  }
  column "created_at" {
    null = false
    type = timestamptz
  }
  column "expires_at" {
    null = false
    type = timestamptz
  }
  primary_key {
    columns = [column.id]
  }
  index "idx_auth_passkey_challenge_expires_at" {
    columns = [column.expires_at]
  }
}
