-- +goose Up
ALTER TABLE core.integrations DROP CONSTRAINT IF EXISTS integrations_kind_check;
ALTER TABLE core.integrations ADD CONSTRAINT integrations_kind_check CHECK (kind IN ('openapi', 'graphql', 'mcp'));

ALTER TABLE core.integrations
  ADD COLUMN IF NOT EXISTS base_url TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS spec_url TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS spec_format TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS auth_json JSONB NOT NULL DEFAULT '{}'::jsonb,
  ADD COLUMN IF NOT EXISTS origins JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS builtin BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE core.integrations
  DROP COLUMN IF EXISTS builtin,
  DROP COLUMN IF EXISTS description,
  DROP COLUMN IF EXISTS origins,
  DROP COLUMN IF EXISTS auth_json,
  DROP COLUMN IF EXISTS spec_format,
  DROP COLUMN IF EXISTS spec_url,
  DROP COLUMN IF EXISTS base_url;

ALTER TABLE core.integrations DROP CONSTRAINT IF EXISTS integrations_kind_check;
ALTER TABLE core.integrations ADD CONSTRAINT integrations_kind_check CHECK (kind IN ('openapi', 'mcp'));
