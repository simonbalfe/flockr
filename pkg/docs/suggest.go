package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/simonbalfe/flockr/pkg/db/sqlcgen"
)

const (
	SuggestionPrefix = "suggestions/"

	SuggestionWaiting  = "waiting"
	SuggestionApproved = "approved"
	SuggestionDeclined = "declined"
)

type Suggestion struct {
	Name        string            `json:"name"`
	Category    string            `json:"category"`
	BaseVersion int32             `json:"base_version"`
	Files       map[string]string `json:"files"`
	Message     string            `json:"message"`
	Status      string            `json:"status"`
	Version     int32             `json:"version,omitempty"`
}

var errDryRun = errors.New("dry run")

func IsSuggestionPath(p string) bool {
	return strings.HasPrefix(strings.ToLower(NormalizePath(p)), SuggestionPrefix)
}

func Suggest(ctx context.Context, pool *pgxpool.Pool, in Suggestion) (string, error) {
	if pool == nil {
		return "", errors.New("database pool is not configured")
	}
	in.Status, in.Version = SuggestionWaiting, 0
	path := ""
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockSkills(ctx, tx); err != nil {
			return err
		}
		if err := pgx.BeginFunc(ctx, tx, func(dry pgx.Tx) error {
			if _, err := publish(ctx, dry, in); err != nil {
				return err
			}
			return errDryRun
		}); !errors.Is(err, errDryRun) {
			return err
		}
		path = SuggestionPrefix + in.Name + "/" + time.Now().UTC().Format("20060102T150405.000000000") + ".json"
		return saveSuggestion(ctx, sqlcgen.New(tx), path, in, "push", "Suggested")
	})
	return path, err
}

func Decide(ctx context.Context, pool *pgxpool.Pool, path string, approve bool) (Suggestion, error) {
	var s Suggestion
	if pool == nil {
		return s, errors.New("database pool is not configured")
	}
	if !IsSuggestionPath(path) {
		return s, fmt.Errorf("%w: %q is not a suggestion", ErrBadPublish, path)
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := lockSkills(ctx, tx); err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		doc, err := q.GetDoc(ctx, path)
		if err != nil {
			return fmt.Errorf("%w: no suggestion at %s", ErrBadPublish, path)
		}
		if err := json.Unmarshal([]byte(doc.Body), &s); err != nil {
			return err
		}
		if s.Status != SuggestionWaiting {
			return fmt.Errorf("%w: this suggestion is already %s", ErrBadPublish, s.Status)
		}
		s.Status = SuggestionDeclined
		if approve {
			head, err := publish(ctx, tx, s)
			if err != nil {
				return err
			}
			s.Status, s.Version = SuggestionApproved, head.Version
		}
		return saveSuggestion(ctx, q, path, s, "simon", s.Status)
	})
	return s, err
}

func saveSuggestion(ctx context.Context, q *sqlcgen.Queries, path string, s Suggestion, author, message string) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = save(ctx, q, sqlcgen.UpsertDocParams{
		Path:      path,
		GroupID:   "global",
		Storage:   "postgres",
		MimeType:  "application/json",
		SizeBytes: int64(len(raw)),
		Body:      string(raw),
		UpdatedBy: author,
	}, message)
	return err
}

func lockSkills(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('flockr.skills'))")
	return err
}
