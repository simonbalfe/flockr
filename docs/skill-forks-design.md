# Immutable skills: the real version (design only)

## Flow

Fork, edit in the project, `flockr skills push <name>`, Simon approves, next version.

| Piece | Design |
|---|---|
| Agent login | Each agent gets its own bearer token: read docs, create proposals. Never approve. No token means read only |
| Proposal | Push stores files, base version and author. It changes no skill |
| Screen | Skills gets a Proposals list: diff against the current version, Approve, Reject |
| Approve | Refused if the base is stale. Writes side files, then `SKILL.md`, in one transaction |
| New skill | Same flow with base version 0 and a category |

## Storage (one migration, not written)

- `core.skill_proposals`: id, name, category, base_version, files jsonb, message, author, status, decided_at.
- `core.approval_keys`: passkey id and public key.
- `doc_revisions` foreign key: `ON DELETE CASCADE` becomes `ON DELETE RESTRICT`. Removing a side file also needs a `deleted` flag on `core.docs`.

## Only Simon approves, although agents share his login

A cookie, token or password on this Mac can be read or driven by an agent. Approval therefore needs a passkey with Touch ID required: the server sends a challenge bound to a hash of the proposal and verifies the signature against the enrolled key. Enrol once, and only from the server host; a second enrolment needs an existing key. The prototype's `FLOCKR_PUBLISH_TOKEN` is then removed.

Still open: anyone with SSH to the server or the database password can write directly. That needs an SSH key that asks for a touch, and no database password on the Mac.

## What new-skill approval breaks

Agents can no longer create a skill and use it at once. Skill vendoring, the workspace's "change both copies" step and Flockr agents that save what they learned all stop at a proposal.

## Writes to skills/* that stop once the lock is on

| Writer | Now |
|---|---|
| Web: Files save, New file under `skills/`, History restore | 403, shown only as "Save failed" |
| Web: changing a skill's group by saving the doc | 403 |
| `POST /api/v1/docs`, `/revert`, `flockr api POST` | 403 |
| `clankr --import-docs` (default prefix `skills`; used to load `~/workspace/.rulesync/skills`) | Fails on the first file |
| Flockr agents: `docs_write`, `codemode_exec`, the built-in `flockr` connector, MCP `execute`/`call` | Refused |
| `~/workspace/README.md`: "change both" the global and Flockr copies | The Flockr half is refused |
| Flockr doc `memory/agent-harness-layers.md` placing rule for new skills | Refused |

No script in `scripts/` or `~/workspace/tools` writes skills. Skill group create and project binding still work.
