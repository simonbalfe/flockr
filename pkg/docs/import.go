package docs

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

func ImportDir(ctx context.Context, q *sqlcgen.Queries, rootDir, prefix, groupID, author string) (int, error) {
	if strings.TrimSpace(groupID) == "" {
		groupID = "global"
	}
	if strings.TrimSpace(author) == "" {
		author = "imported"
	}
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	count := 0
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".md") {
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		docPath := rel
		if prefix != "" {
			docPath = prefix + "/" + rel
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		doc, err := q.UpsertDoc(ctx, sqlcgen.UpsertDocParams{
			Path:      docPath,
			GroupID:   groupID,
			Storage:   "postgres",
			MimeType:  "text/markdown",
			SizeBytes: int64(len(raw)),
			R2Key:     "",
			Body:      string(raw),
			UpdatedBy: author,
		})
		if err != nil {
			return err
		}
		_, err = q.AppendDocRevision(ctx, sqlcgen.AppendDocRevisionParams{
			Path:    doc.Path,
			Version: doc.Version,
			Body:    doc.Body,
			Author:  author,
			Message: "Imported from " + rootDir,
		})
		if err != nil {
			return err
		}
		count++
		return nil
	})
	return count, err
}
