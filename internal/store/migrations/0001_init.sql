-- The v1 schema (docs/design/mvp.md § 5), except the embedding column and its
-- HNSW index, which migration 0002 adds with the configured dimension.
-- Frozen once merged: schema changes are new migrations.

-- +goose Up
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TYPE severity       AS ENUM ('low', 'medium', 'high');
CREATE TYPE resolution     AS ENUM ('fixed', 'obsolete', 'duplicate', 'wont_fix', 'invalid');
CREATE TYPE addendum_kind  AS ENUM ('note', 'workaround', 'occurrence', 'state_change');

-- Insert-only: the original report
CREATE TABLE papercuts (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  title        TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
  description  TEXT NOT NULL CHECK (char_length(description) BETWEEN 1 AND 8000),
  workaround   TEXT CHECK (workaround IS NULL OR char_length(workaround) <= 8000),
  context      JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Insert-only: later information
CREATE TABLE addendums (
  id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  papercut_id  BIGINT NOT NULL REFERENCES papercuts(id) ON DELETE CASCADE,
  kind         addendum_kind NOT NULL,
  body         TEXT CHECK (body IS NULL OR char_length(body) <= 8000),
  context      JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (kind IN ('occurrence', 'state_change') OR body IS NOT NULL)
);

-- Editable: status, severity, links
CREATE TABLE papercut_metadata (
  papercut_id     BIGINT PRIMARY KEY REFERENCES papercuts(id) ON DELETE CASCADE,
  severity        severity NOT NULL DEFAULT 'medium',
  active          BOOLEAN NOT NULL DEFAULT true,
  resolution      resolution,
  resolution_note TEXT CHECK (resolution_note IS NULL OR char_length(resolution_note) <= 8000),
  duplicate_of    BIGINT REFERENCES papercuts(id),
  resolved_at     TIMESTAMPTZ,
  context         JSONB NOT NULL DEFAULT '{}'::jsonb,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (active = (resolution IS NULL)),
  CHECK (active = (resolved_at IS NULL)),
  CHECK (active OR resolution_note IS NOT NULL),
  CHECK ((duplicate_of IS NOT NULL) = (resolution IS NOT DISTINCT FROM 'duplicate')),
  CHECK (duplicate_of <> papercut_id)
);

-- Derived: rebuildable search projection
CREATE TABLE papercut_search (
  papercut_id        BIGINT PRIMARY KEY REFERENCES papercuts(id) ON DELETE CASCADE,
  current_workaround TEXT,
  occurrence_count   INTEGER NOT NULL DEFAULT 1 CHECK (occurrence_count >= 1),
  last_seen_at       TIMESTAMPTZ NOT NULL,
  search_tsv         TSVECTOR NOT NULL,
  embedding_model    TEXT,
  embedding_version  INTEGER NOT NULL DEFAULT 1,  -- bumped whenever the embedded text changes
  embedded_version   INTEGER                      -- embedding_version the stored vector came from
);

-- Immutability guards: reject any UPDATE on papercuts and addendums.
-- +goose StatementBegin
CREATE FUNCTION reject_record_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION '% is insert-only: UPDATE is not allowed', TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END
$$;
-- +goose StatementEnd
CREATE TRIGGER papercuts_insert_only BEFORE UPDATE ON papercuts
  FOR EACH ROW EXECUTE FUNCTION reject_record_update();
CREATE TRIGGER addendums_insert_only BEFORE UPDATE ON addendums
  FOR EACH ROW EXECUTE FUNCTION reject_record_update();

-- The record: "all papercuts for a repo", context filters, fuzzy titles, timelines
CREATE INDEX papercuts_context_idx     ON papercuts USING gin (context jsonb_path_ops);
CREATE INDEX papercuts_repo_idx        ON papercuts ((context->>'repo_name'), created_at DESC);
CREATE INDEX papercuts_title_trgm_idx  ON papercuts USING gin (title gin_trgm_ops);
CREATE INDEX addendums_papercut_idx    ON addendums (papercut_id, id);
CREATE INDEX addendums_context_idx     ON addendums USING gin (context jsonb_path_ops);
CREATE INDEX addendums_repo_idx        ON addendums ((context->>'repo_name'), papercut_id);
-- Metadata: state filters and fix-planning views
CREATE INDEX metadata_state_idx        ON papercut_metadata (active, severity);
CREATE INDEX metadata_resolved_idx     ON papercut_metadata (resolution, resolved_at DESC) WHERE NOT active;
CREATE INDEX metadata_context_idx      ON papercut_metadata USING gin (context jsonb_path_ops);
-- Projection: ranking and sorting
CREATE INDEX search_tsv_idx            ON papercut_search USING gin (search_tsv);
CREATE INDEX search_seen_idx           ON papercut_search (last_seen_at DESC);
CREATE INDEX search_occurrences_idx    ON papercut_search (occurrence_count DESC);
CREATE INDEX search_stale_idx          ON papercut_search (papercut_id)
  WHERE embedded_version IS DISTINCT FROM embedding_version;

-- +goose Down
-- The extensions stay: they may have been created by an administrator, and
-- CREATE EXTENSION IF NOT EXISTS makes the next up a no-op for them.
DROP TABLE papercut_search;
DROP TABLE papercut_metadata;
DROP TABLE addendums;
DROP TABLE papercuts;
DROP FUNCTION reject_record_update();
DROP TYPE addendum_kind;
DROP TYPE resolution;
DROP TYPE severity;
