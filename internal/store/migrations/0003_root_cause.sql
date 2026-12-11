-- The root_cause addendum kind and papercut_search.current_root_cause
-- (docs/design/mvp.md § 4.2, § 4.6, § 5). Every existing row gets a NULL
-- current_root_cause, which leaves its search_tsv and embedded text as they
-- were, so nothing is marked stale. After a down and a second up, the
-- root_cause addendums the down kept are not read back into
-- current_root_cause: run papercuts-mcp reindex to restore it.
-- Frozen once merged: schema changes are new migrations.

-- +goose Up
-- ADD VALUE may run in a transaction (Postgres 12 and later) as long as the
-- new value is not used in it, and this migration does not use it.
ALTER TYPE addendum_kind ADD VALUE IF NOT EXISTS 'root_cause';
ALTER TABLE papercut_search ADD COLUMN current_root_cause TEXT;

-- +goose Down
-- The enum value and every root_cause addendum stay: the record is
-- insert-only, and Postgres cannot drop an enum value without rebuilding the
-- type. A binary without this migration ignores those addendums.
ALTER TABLE papercut_search DROP COLUMN current_root_cause;
