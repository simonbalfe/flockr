-- +goose Up
ALTER TABLE work.issues ADD COLUMN estimate_minutes INTEGER;
ALTER TABLE work.issues ADD COLUMN parent_id UUID;

UPDATE work.issues SET
  priority = CASE WHEN priority IN ('critical', 'high', 'medium', 'low') THEN priority WHEN priority = 'future' THEN 'low' ELSE 'medium' END,
  kind = CASE WHEN kind IN ('bug', 'feature', 'tech_debt', 'performance', 'security') THEN kind ELSE 'tech_debt' END;

ALTER TABLE work.issues ALTER COLUMN kind SET DEFAULT 'feature';
ALTER TABLE work.issues ADD CONSTRAINT issues_priority_check CHECK (priority IN ('critical', 'high', 'medium', 'low'));
ALTER TABLE work.issues ADD CONSTRAINT issues_kind_check CHECK (kind IN ('bug', 'feature', 'tech_debt', 'performance', 'security'));
ALTER TABLE work.issues ADD CONSTRAINT issues_estimate_minutes_check CHECK (estimate_minutes > 0);
ALTER TABLE work.issues ADD CONSTRAINT issues_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES work.issues(id) ON DELETE SET NULL;
CREATE INDEX idx_work_issues_parent ON work.issues (parent_id);

-- +goose StatementBegin
CREATE FUNCTION work.check_issue_parent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('work.issues.parent_id'));
  IF NEW.parent_id = NEW.id THEN
    RAISE EXCEPTION 'an issue cannot be its own parent' USING ERRCODE = 'check_violation';
  END IF;
  IF EXISTS (SELECT 1 FROM work.issues WHERE id = NEW.parent_id AND project_id <> NEW.project_id)
    OR EXISTS (SELECT 1 FROM work.issues WHERE parent_id = NEW.id AND project_id <> NEW.project_id) THEN
    RAISE EXCEPTION 'parent and sub-issues must be in the same project' USING ERRCODE = 'check_violation';
  END IF;
  IF EXISTS (
    WITH RECURSIVE ancestors AS (
      SELECT id, parent_id FROM work.issues WHERE id = NEW.parent_id
      UNION
      SELECT i.id, i.parent_id FROM work.issues i JOIN ancestors a ON i.id = a.parent_id
    )
    SELECT 1 FROM ancestors WHERE id = NEW.id
  ) THEN
    RAISE EXCEPTION 'parent would create a loop' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER issues_parent_check
  BEFORE INSERT OR UPDATE OF parent_id, project_id ON work.issues
  FOR EACH ROW EXECUTE FUNCTION work.check_issue_parent();

-- +goose Down
DROP TRIGGER IF EXISTS issues_parent_check ON work.issues;
DROP FUNCTION IF EXISTS work.check_issue_parent();
DROP INDEX IF EXISTS work.idx_work_issues_parent;
ALTER TABLE work.issues DROP CONSTRAINT IF EXISTS issues_priority_check;
ALTER TABLE work.issues DROP CONSTRAINT IF EXISTS issues_kind_check;
ALTER TABLE work.issues ALTER COLUMN kind SET DEFAULT 'task';
ALTER TABLE work.issues DROP COLUMN IF EXISTS parent_id;
ALTER TABLE work.issues DROP COLUMN IF EXISTS estimate_minutes;
