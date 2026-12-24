-- The papercut type and papercut_metadata.type (docs/design/mvp.md § 4.5,
-- § 5). Every existing row gets friction. The type is not part of the search
-- projection or the embedded text, so papercut_search is untouched and
-- nothing is marked stale.
-- Frozen once merged: schema changes are new migrations.

-- +goose Up
CREATE TYPE papercut_type AS ENUM ('friction', 'bug');
ALTER TABLE papercut_metadata ADD COLUMN type papercut_type NOT NULL DEFAULT 'friction';

-- +goose Down
-- Lossy: the types set since the up step are lost, and a second up gives
-- every row friction again.
ALTER TABLE papercut_metadata DROP COLUMN type;
DROP TYPE papercut_type;
