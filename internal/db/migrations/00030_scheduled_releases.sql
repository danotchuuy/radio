-- +goose Up

-- A release can go public at a set time (publish_at, UTC). Until then the
-- public cannot see or play it or its tracks; its artist can. NULL means as
-- soon as it has a live track, as before.
ALTER TABLE releases ADD COLUMN publish_at timestamptz;

-- radio_release_out says whether a track's release (NULL: no release) is
-- public yet. Every "can the public see this track" check uses it.
-- +goose StatementBegin
CREATE FUNCTION radio_release_out(release uuid) RETURNS boolean
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    SELECT release IS NULL
        OR NOT EXISTS (SELECT 1 FROM public.releases r WHERE r.id = release AND r.publish_at > now())
$$;
-- +goose StatementEnd

-- Recent releases are listed by when they came out.
CREATE INDEX releases_out_at ON releases ((COALESCE(publish_at, created_at)) DESC, id DESC) WHERE deleted_at IS NULL;

-- +goose Down
DROP INDEX releases_out_at;
DROP FUNCTION radio_release_out(uuid);
ALTER TABLE releases DROP COLUMN publish_at;
