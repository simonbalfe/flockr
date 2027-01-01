-- +goose Up
ALTER TABLE work.decisions ADD COLUMN diagram TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE work.decisions DROP COLUMN IF EXISTS diagram;
