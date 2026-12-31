# Versioned skills, project forks and suggestions

## Direct versioned writes

Every write to `skills/<category>/<name>/<file>` creates a new version (`v1`, `v2`, `v3`, ...) and appends a row to `core.doc_revisions` while keeping all earlier versions intact.

- Web UI: create a skill from **Skills -> New skill**, edit any skill file from **Skills -> Edit** (opens Files in edit mode), and restore any prior version from **Skills -> History** (non-destructive: saves the chosen version's text as `v(N+1)`).
- API: `POST /api/v1/docs` creates or bumps a skill version, and `POST /api/v1/docs/revert` saves an older revision as `v(N+1)`. Paths under `skills/` must have at least 4 clean segments (`skills/<category>/<name>/<file>`) with lowercase `skills`; invalid paths return `400`.
- In-app agents: `docs_write` writes directly to `skills/<category>/<name>/...` and emits a `docs` SSE update so the Web UI refreshes live.
- Atomic side-file bump: inside one transaction protected by `pg_advisory_xact_lock(hashtext('flockr.skills'))`, writing a side file under `skills/<category>/<name>/...` also appends a new revision of `SKILL.md` (preserving its existing body and metadata) so the skill's version advances whenever any file in the skill changes.
- Deleting skill docs via HTTP remains disallowed so revision history is preserved.

## Project forks and optional suggestions

`flockr skills fork <name>`, edit in the project, `flockr skills push <name>`, approve on the Skills screen, `flockr skills mark <name>`.

| Command | Does |
|---|---|
| `fork <name>` | Copies the skill into the project, labels it `forked_from: <path>@v<N>` and hides the parent in `.mcp.json` and `.rulesync/mcp.json` |
| `status` | How far each fork is from its parent, whether a merge is clean, and where its suggestion stands |
| `check` | Fails on an unlabelled or renamed copy, a label naming a path or version Flockr lacks, or a parent still shown |
| `push <name>` | Sends the whole skill folder as a suggestion with the version it started from. A new skill needs `--category` |
| `mark <name>` | After approval, labels the local skill as based on the published version |

In a project that uses rulesync, `status` and `check` read only `.rulesync/skills`, because rulesync 26.0.0 drops `forked_from` from the copies it generates. A skill written by hand straight into a generated folder is not checked. Run `rulesync generate` after `fork`, `mark` or any edit.

## Suggestions

Direct writes to `suggestions/` are still refused (`403`): suggestions are internal JSON records written only by `flockr skills push` and decided on Flockr's Skills screen.

- A suggestion is a JSON doc at `suggestions/<name>/<time>.json`. No schema change.
- `POST /api/v1/skills/suggestions/approve` publishes all files as one new version of `SKILL.md`. A suggestion whose parent has moved is refused and writes nothing.
- Flockr has no sign-in. Anything on its private network can call every endpoint, including approve. Approval is a separate, explicit step, not an identity check.
- Approve and decline refuse browser requests from other sites, and refuse Flockr's own connectors.

The Decision Inbox is not used: agents resolve decisions as part of ordinary work, so resolving one must not publish.

## Limits

| Limit | Effect |
|---|---|
| A global skill in `~/.claude/skills` | Claude Code uses it instead of a project fork of the same name. `fork` and `check` warn |
| Antigravity with a global `flockr` server | The global entry wins over the project's, so a fork's parent stays visible |
| Pi | Reads `.pi/mcp.json`, not `.mcp.json`. `fork` does not edit it |
| Claude Code menu | A skill shows as `/flockr:<name>`; the command it completes to is `/mcp__flockr__<name>` |
| No `flockr skills pull` | To pick up a newer parent: move the fork aside, fork again, redo the change |

## What each writer does

| Writer | Behavior |
|---|---|
| Web: Skills New skill, Files save, New file under `skills/`, History restore | Writes `v1`, `v2`, ... directly with full history |
| `POST /api/v1/docs`, `/revert`, `flockr api POST` | Writes `v1`, `v2`, ... directly; `400` on invalid `skills/` path |
| Flockr agents: `docs_write` | Writes `v1`, `v2`, ... directly and emits live `docs` update |
| `clankr --import-docs` with the `skills` prefix | Imports versioned docs into `skills/...` |
| Direct write to `suggestions/...` | `403` (managed only by `flockr skills push` and approve/decline) |
| `POST /api/v1/skills/suggestions/approve` or `decline` | Refuses cross-origin browser requests and `X-Flockr-Via: connector` (`403`) |

## Keeping history (proposal, not applied)

No code path deletes a doc, and a suggestion that removes a skill file is refused. A direct SQL delete would still erase a doc's history, and with it a fork's base. Proposed migration, not added:

```sql
-- +goose Up
ALTER TABLE core.doc_revisions DROP CONSTRAINT doc_revisions_path_fkey;
ALTER TABLE core.doc_revisions ADD CONSTRAINT doc_revisions_path_fkey
  FOREIGN KEY (path) REFERENCES core.docs(path) ON UPDATE CASCADE ON DELETE RESTRICT;
-- +goose Down
ALTER TABLE core.doc_revisions DROP CONSTRAINT doc_revisions_path_fkey;
ALTER TABLE core.doc_revisions ADD CONSTRAINT doc_revisions_path_fkey
  FOREIGN KEY (path) REFERENCES core.docs(path) ON UPDATE CASCADE ON DELETE CASCADE;
```

Check the constraint's name on the live database first. Removing a skill file would then also need a `deleted` flag on `core.docs`.

## Release

In order, from the main Flockr checkout. No database migration.

1. Back up: `ssh $FLOCKR_DEPLOY_HOST 'docker exec flockr-pg pg_dump -U flockr -Fc flockr' | rclone rcat r2:dev-backups/flockr-pre-skills.dump`, then check the remote size with `rclone ls`.
2. `git switch main && git merge --ff-only skills-release && flockr-dev check && git push`. The push is public at once.
3. In the private compose override, add `FLOCKR_CONFIG_REPOS` under the `flockr` service's `environment`, listing the three config repos, workspace first. `flockr-dev save "config repos"`.
4. Wait for no active runs, then `./scripts/deploy.sh image`. Any deploy cancels active runs. `image` is needed because the environment changed.
5. Check `/healthz`. On first start, 12 skills whose side files are newer than their `SKILL.md` go up one version.
6. Install the CLI: `go build -o ~/.local/bin/flockr-skills ./cmd/flockr`, and add it to the workspace tool list. `flockr skills fork` reaches it through the existing `flockr` command.
7. In the first project: add `"mcp"` to the rulesync features, add `.rulesync/mcp.json` with a `flockr` server at `<flockr address>/mcp?groups=engineering`, run `rulesync generate`, commit.
8. Remove the 14 hand-copied test skills from that project's `.claude/skills` (every folder there with no source in `.rulesync/skills`). `check` does not see them.
9. Live test: list, search and open a skill; `fork` one and see the parent disappear; `flockr api POST /api/v1/docs` on a skill returns 403; `push` a change, decline it; push a second, approve it, see the new version on next use, `mark`; `check` passes.

## Rollback

1. `./scripts/deploy.sh rollback` returns to the image before step 4.
2. `git revert` the merge on `main` and push, so the next deploy does not bring it back.
3. Remove `~/.local/bin/flockr-skills` and revert the project's commit from step 7.
4. Version bumps, published suggestions and `suggestions/` docs stay and are harmless to the old server. Restore the dump from step 1 only if data is damaged.
