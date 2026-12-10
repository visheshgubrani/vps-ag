-- The upstream port of each route's service, copied from the release config
-- when routes switch, so Caddy can be reloaded from state without parsing
-- release configs. Nullable, so the migration is additive.
ALTER TABLE routes ADD COLUMN port INTEGER;
