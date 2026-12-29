-- +goose Up
ALTER TABLE git.orgs DROP CONSTRAINT IF EXISTS orgs_provider_check;
ALTER TABLE git.orgs ADD CONSTRAINT orgs_provider_check CHECK (provider IN ('github', 'artifacts', 'git'));
ALTER TABLE git.orgs ADD COLUMN IF NOT EXISTS base_url TEXT NOT NULL DEFAULT '';

ALTER TABLE git.repositories DROP CONSTRAINT IF EXISTS repositories_provider_check;
ALTER TABLE git.repositories ADD CONSTRAINT repositories_provider_check CHECK (provider IN ('github', 'artifacts', 'git'));
ALTER TABLE git.repositories ADD COLUMN IF NOT EXISTS secret_name TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE git.repositories DROP COLUMN IF EXISTS secret_name;
ALTER TABLE git.repositories DROP CONSTRAINT IF EXISTS repositories_provider_check;
ALTER TABLE git.repositories ADD CONSTRAINT repositories_provider_check CHECK (provider IN ('github', 'artifacts'));

ALTER TABLE git.orgs DROP COLUMN IF EXISTS base_url;
ALTER TABLE git.orgs DROP CONSTRAINT IF EXISTS orgs_provider_check;
ALTER TABLE git.orgs ADD CONSTRAINT orgs_provider_check CHECK (provider IN ('github', 'artifacts'));
