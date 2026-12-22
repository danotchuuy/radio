-- +goose Up

-- Search across artists, releases and tracks, ignoring case and accents and
-- forgiving small typos (trigram similarity). Both extensions are trusted, so
-- the database owner can create them.
CREATE EXTENSION IF NOT EXISTS pg_trgm;
CREATE EXTENSION IF NOT EXISTS unaccent WITH SCHEMA public;

-- radio_fold is what names are compared by: lower case, accents removed.
-- unaccent is only stable, so this wrapper names its dictionary to be
-- immutable and usable in indexes. Both are schema-qualified because index
-- builds run with a search path that holds only pg_catalog.
-- +goose StatementBegin
CREATE FUNCTION radio_fold(text) RETURNS text
LANGUAGE sql IMMUTABLE PARALLEL SAFE STRICT
AS $$ SELECT lower(public.unaccent('public.unaccent'::regdictionary, $1)) $$;
-- +goose StatementEnd

CREATE INDEX artists_name_search ON artists USING gin (radio_fold(name) gin_trgm_ops);
CREATE INDEX releases_title_search ON releases USING gin (radio_fold(title) gin_trgm_ops);
CREATE INDEX tracks_title_search ON tracks USING gin (radio_fold(title) gin_trgm_ops);

-- Up to three genres per release, from the fixed list in internal/catalog.
ALTER TABLE releases ADD COLUMN genres text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(genres) <= 3);
CREATE INDEX releases_genres ON releases USING gin (genres);

-- +goose Down
DROP INDEX releases_genres;
ALTER TABLE releases DROP COLUMN genres;
DROP INDEX tracks_title_search;
DROP INDEX releases_title_search;
DROP INDEX artists_name_search;
DROP FUNCTION radio_fold(text);
