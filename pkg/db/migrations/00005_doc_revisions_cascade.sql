-- +goose Up
ALTER TABLE core.doc_revisions DROP CONSTRAINT IF EXISTS doc_revisions_path_fkey;
ALTER TABLE core.doc_revisions
  ADD CONSTRAINT doc_revisions_path_fkey
  FOREIGN KEY (path) REFERENCES core.docs(path) ON UPDATE CASCADE ON DELETE CASCADE;

-- +goose Down
ALTER TABLE core.doc_revisions DROP CONSTRAINT IF EXISTS doc_revisions_path_fkey;
ALTER TABLE core.doc_revisions
  ADD CONSTRAINT doc_revisions_path_fkey
  FOREIGN KEY (path) REFERENCES core.docs(path) ON DELETE CASCADE;
