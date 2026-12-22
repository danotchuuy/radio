-- +goose Up

-- Standard identifiers, the groundwork for DDEX reporting and delivery:
-- ISRC per recording (12 characters, stored without dashes) and UPC/EAN per
-- release (12 or 13 digits). An ISRC names one recording, so no two tracks
-- still on the site share one.
ALTER TABLE tracks ADD COLUMN isrc text CHECK (isrc ~ '^[A-Z]{2}[A-Z0-9]{3}[0-9]{7}$');
ALTER TABLE releases ADD COLUMN upc text CHECK (upc ~ '^[0-9]{12,13}$');
CREATE UNIQUE INDEX tracks_isrc ON tracks (isrc) WHERE isrc IS NOT NULL AND deleted_at IS NULL;

-- +goose Down
DROP INDEX tracks_isrc;
ALTER TABLE releases DROP COLUMN upc;
ALTER TABLE tracks DROP COLUMN isrc;
