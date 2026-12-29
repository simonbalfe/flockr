package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

var (
	ErrSkillLocked = errors.New("skills in Flockr are immutable")
	ErrStaleBase   = errors.New("the skill has a newer version")
	ErrBadPublish  = errors.New("cannot publish this skill")
)

type lockedError struct{ name string }

func (e lockedError) Error() string {
	return fmt.Sprintf("skills in Flockr are immutable: nothing was written. To change skill %q, run `flockr skills fork %s` in your project and edit the copy there; `flockr skills push %s` proposes it back. A new skill is written in your project and proposed with `flockr skills push <name> --category <category>`.", e.name, e.name, e.name)
}

func (e lockedError) Unwrap() error { return ErrSkillLocked }

func NormalizePath(p string) string {
	return strings.TrimLeft(strings.TrimSpace(p), "/")
}

func IsSkillPath(p string) bool {
	return strings.HasPrefix(strings.ToLower(NormalizePath(p)), "skills/")
}

func skillName(p string) string {
	parts := strings.Split(NormalizePath(p), "/")
	if len(parts) >= 4 {
		return parts[2]
	}
	if len(parts) >= 2 {
		return strings.TrimSuffix(parts[1], ".md")
	}
	return "<name>"
}

func Write(ctx context.Context, pool *pgxpool.Pool, in sqlcgen.UpsertDocParams, message string) (sqlcgen.CoreDoc, error) {
	in.Path = NormalizePath(in.Path)
	if IsSkillPath(in.Path) {
		return sqlcgen.CoreDoc{}, lockedError{skillName(in.Path)}
	}
	if pool == nil {
		return sqlcgen.CoreDoc{}, errors.New("database pool is not configured")
	}
	var doc sqlcgen.CoreDoc
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		doc, err = save(ctx, sqlcgen.New(tx), in, message)
		return err
	})
	return doc, err
}

func save(ctx context.Context, q *sqlcgen.Queries, in sqlcgen.UpsertDocParams, message string) (sqlcgen.CoreDoc, error) {
	doc, err := q.UpsertDoc(ctx, in)
	if err != nil {
		return doc, err
	}
	_, err = q.AppendDocRevision(ctx, sqlcgen.AppendDocRevisionParams{
		Path:    doc.Path,
		Version: doc.Version,
		Body:    doc.Body,
		Author:  in.UpdatedBy,
		Message: message,
	})
	return doc, err
}

type PublishInput struct {
	Name        string
	Category    string
	BaseVersion int32
	Files       map[string]string
	Author      string
	Message     string
}

func Publish(ctx context.Context, pool *pgxpool.Pool, in PublishInput) (sqlcgen.CoreDoc, error) {
	var head sqlcgen.CoreDoc
	if pool == nil {
		return head, errors.New("database pool is not configured")
	}
	if !validSegment(in.Name) {
		return head, fmt.Errorf("%w: bad name %q", ErrBadPublish, in.Name)
	}
	if _, ok := in.Files["SKILL.md"]; !ok {
		return head, fmt.Errorf("%w: SKILL.md is missing", ErrBadPublish)
	}
	for rel := range in.Files {
		if rel != path.Clean(rel) || path.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return head, fmt.Errorf("%w: bad file name %q", ErrBadPublish, rel)
		}
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('flockr.skills'))"); err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		all, err := q.ListSkillDocs(ctx)
		if err != nil {
			return err
		}
		dir := ""
		for _, d := range all {
			if parts := strings.Split(d.Path, "/"); len(parts) == 4 && parts[2] == in.Name && parts[3] == "SKILL.md" {
				if dir != "" {
					return fmt.Errorf("%w: two skills are named %q", ErrBadPublish, in.Name)
				}
				dir = path.Dir(d.Path)
				head = d
			}
		}
		if dir == "" {
			if in.BaseVersion != 0 {
				return fmt.Errorf("%w: no skill is named %q", ErrBadPublish, in.Name)
			}
			if !validSegment(in.Category) {
				return fmt.Errorf("%w: a new skill needs a category", ErrBadPublish)
			}
			dir = "skills/" + in.Category + "/" + in.Name
		} else if head.Version != in.BaseVersion {
			return fmt.Errorf("%w: %s is at v%d and you started from v%d", ErrStaleBase, in.Name, head.Version, in.BaseVersion)
		}
		current := map[string]sqlcgen.CoreDoc{}
		for _, d := range all {
			if rel, ok := strings.CutPrefix(d.Path, dir+"/"); ok {
				if _, kept := in.Files[rel]; !kept {
					return fmt.Errorf("%w: removing %s is not supported, because deleting a doc also deletes its history", ErrBadPublish, rel)
				}
				current[rel] = d
			}
		}
		group := head.GroupID
		if group == "" {
			group = "global"
		}
		write := func(rel string) (sqlcgen.CoreDoc, error) {
			body := in.Files[rel]
			mimeType := "text/markdown"
			if old, ok := current[rel]; ok {
				mimeType = old.MimeType
			} else if !strings.HasSuffix(rel, ".md") {
				mimeType = "text/plain"
			}
			return save(ctx, q, sqlcgen.UpsertDocParams{
				Path:      dir + "/" + rel,
				GroupID:   group,
				Storage:   "postgres",
				MimeType:  mimeType,
				SizeBytes: int64(len(body)),
				Body:      body,
				UpdatedBy: in.Author,
			}, in.Message)
		}
		changed := false
		for _, rel := range slices.Sorted(maps.Keys(in.Files)) {
			old, exists := current[rel]
			if exists && old.Body == in.Files[rel] {
				continue
			}
			changed = true
			if rel == "SKILL.md" {
				continue
			}
			if _, err := write(rel); err != nil {
				return err
			}
		}
		if !changed {
			return fmt.Errorf("%w: nothing changed", ErrBadPublish)
		}
		head, err = write("SKILL.md")
		return err
	})
	return head, err
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

func SettleSkillVersions(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	count := 0
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('flockr.skills'))"); err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		all, err := q.ListSkillDocs(ctx)
		if err != nil {
			return err
		}
		for _, d := range all {
			if _, err := tx.Exec(ctx, `INSERT INTO core.doc_revisions (path, version, body, author, message, created_at)
SELECT path, version, body, updated_by, 'Recorded current version', updated_at FROM core.docs d
WHERE d.path = $1 AND NOT EXISTS (SELECT 1 FROM core.doc_revisions r WHERE r.path = d.path AND r.version = d.version)`, d.Path); err != nil {
				return err
			}
		}
		for _, d := range all {
			dir, isSkill := strings.CutSuffix(d.Path, "/SKILL.md")
			if !isSkill {
				continue
			}
			var stale bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (
SELECT 1 FROM core.doc_revisions side
WHERE starts_with(side.path, $1) AND side.path <> $2
AND side.created_at > (SELECT MAX(created_at) FROM core.doc_revisions WHERE path = $2))`, dir+"/", d.Path).Scan(&stale); err != nil {
				return err
			}
			if !stale {
				continue
			}
			if _, err := save(ctx, q, sqlcgen.UpsertDocParams{
				Path:      d.Path,
				GroupID:   d.GroupID,
				Storage:   d.Storage,
				MimeType:  d.MimeType,
				SizeBytes: d.SizeBytes,
				R2Key:     d.R2Key,
				Body:      d.Body,
				UpdatedBy: "flockr",
			}, "Version now covers side files"); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	return count, err
}
