// Schema for the "logincode" repository domain, described directly in
// Atlas HCL (the source of truth for `atlas migrate diff`), rather than
// generated from the Go/GORM structs. Keep this in sync with them by hand
// when they change. See docs/MIGRATIONS.md.

schema "public" {}

table "auth_login_code" {
  schema = schema.public

  column "id" {
    null = false
    type = uuid
  }
  column "email" {
    null = false
    type = character_varying(254)
  }
  column "code_hash" {
    null = false
    type = bytea
  }
  column "attempts" {
    null = false
    type = bigint
    default = 0
  }
  column "created_at" {
    null = false
    type = timestamptz
  }
  column "expires_at" {
    null = false
    type = timestamptz
  }
  column "consumed_at" {
    null = true
    type = timestamptz
  }
  primary_key {
    columns = [column.id]
  }
  index "idx_auth_login_code_created_at" {
    columns = [column.created_at]
  }
  index "idx_auth_login_code_email" {
    columns = [column.email]
  }
}
