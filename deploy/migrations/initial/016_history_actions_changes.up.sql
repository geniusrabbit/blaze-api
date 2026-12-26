-- Old and new values of the columns modified by an update. NULL for creates,
-- deletes and the rows written before this migration.
ALTER TABLE history_actions
  ADD COLUMN IF NOT EXISTS changes JSONB;
