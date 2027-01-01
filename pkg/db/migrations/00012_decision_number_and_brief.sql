-- +goose Up
CREATE SEQUENCE IF NOT EXISTS work.decisions_number_seq AS INTEGER;

ALTER TABLE work.decisions
  ADD COLUMN IF NOT EXISTS number INTEGER,
  ADD COLUMN IF NOT EXISTS brief JSONB;

WITH ranked AS (
  SELECT id, ROW_NUMBER() OVER (ORDER BY created_at ASC, id ASC) AS seq
  FROM work.decisions
  WHERE number IS NULL
)
UPDATE work.decisions d
SET number = ranked.seq
FROM ranked
WHERE d.id = ranked.id;

SELECT setval(
  'work.decisions_number_seq',
  COALESCE((SELECT MAX(number) FROM work.decisions), 0) + 1,
  false
);

ALTER TABLE work.decisions
  ALTER COLUMN number SET DEFAULT nextval('work.decisions_number_seq'),
  ALTER COLUMN number SET NOT NULL;

ALTER SEQUENCE work.decisions_number_seq OWNED BY work.decisions.number;

CREATE UNIQUE INDEX IF NOT EXISTS decisions_number_idx ON work.decisions (number);

-- +goose Down
DROP INDEX IF EXISTS work.decisions_number_idx;
ALTER TABLE work.decisions
  DROP COLUMN IF EXISTS brief,
  DROP COLUMN IF EXISTS number;
DROP SEQUENCE IF EXISTS work.decisions_number_seq;
