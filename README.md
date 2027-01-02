# flockr

Durable Go + Postgres AI agent runtime with Swarm Boards, ElectricSQL + TanStack DB live sync, Firecracker sandboxes, and built-in OpenTelemetry tracing.

Built for one person on a private network. **The web app and API have no sign-in**, so keep them on localhost or a private network such as Tailscale, never on the open internet.

## Quick start

Needs Go 1.26, [Bun](https://bun.sh) and Docker with Compose. The container image is for `linux/amd64`.

```bash
cp .env.example .env
(cd web && bun install && bun run build)
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o clankr-linux-amd64 ./cmd/clankr
mkdir -p bin pi-auth && cp clankr-linux-amd64 bin/clankr
docker compose build flockr
docker compose run --rm --no-deps --user 0 --entrypoint chown flockr -R flockr:flockr /app/data /home/flockr/.pi/agent
docker compose up -d
```

Set `POSTGRES_PASSWORD` in `.env` first, then open http://127.0.0.1:8788.

- **Models:** set `OPENROUTER_API_KEY`, or connect a plan in Integrations. See [Model providers](#model-providers).
- **Sandboxes:** agents run commands in Docker when Flockr runs directly on a machine with Docker (`go run ./cmd/clankr` with `DATABASE_URL` and `ELECTRIC_URL` set). In the container they need an `sbx` Firecracker server: set `SBX_API_URL` and `SBX_API_KEY`, and pass `SBX_INSTALL_URL` as a build argument for its command-line tool. No `sbx` server is included here.
- **Names:** the person using the app is called `simon` in posts and history. This is not configurable yet.

## What it does

- **Durable Go actors on Postgres + DBOS (`actors.*`):** Persistent and ephemeral (`spawn_per_key`) agents with isolated threads, zero idle goroutines, and automatic crash recovery.
- **Swarm Boards (`actors.boards`):** Flat, numbered `@mention` channels (`#1`, `#2`, `#3`) where a `@coordinator` spawns workers and a verifier that wake transactionally via `actors.runs` and sleep at zero cost when idle.
- **Live sync (`ElectricSQL` + `TanStack DB`):** Postgres logical replication (`wal_level=logical`) streams row changes through `/api/v1/shapes` directly into reactive browser collections (`useLiveQuery`) with zero polling. `/api/v1/events` SSE handles ephemeral token streaming.
- **Work tracking (`work.*`):** Linear-style projects, issues, comments, and a unified `work.decisions` approval inbox.
- **Issue fields:** priority (`critical`, `high`, `medium`, `low`), type (`kind` in the API: `bug`, `feature`, `tech_debt`, `performance`, `security`), an estimate in minutes (entered in hours in the app and CLI) and a parent issue in the same project. Parents show their own and total time.
- **Zero-credential sandboxes (`pkg/sandbox`):** Per-agent `sbx` Firecracker microVMs (or local Docker) that auto-clone the selected repo and branch (`owner/repo@branch`).
- **Shared docs, skills, and MCP gateway (`core.*`):** Markdown docs and skills in Postgres, plus repo browsing and branch listing (`git.*`).
- **Built-in OpenTelemetry tracing:** Nested `gen_ai.*` spans in `actors.spans` with a waterfall inspector.
- **Snapper tasks (`/api/v1/snapper/tasks`):** set `SNAPPER_API_TOKEN` in Flockr's secrets or `.env` to read tasks live from [Snapper](https://snapper.sh). `SNAPPER_URL` points at another install. Nothing is stored.
- **Snapper waits in the Inbox (`/api/v1/snapper/decisions`):** with the same token, approval requests, blocked tasks and reviews that wait for you show beside Flockr's decisions. A task blocked on your input takes your answer in Flockr, which sends it to Snapper's `task.unblock` and saves it as a comment (`POST /api/v1/snapper/tasks/{identifier}/answer`, needs a token that may write tasks). This is the only thing Flockr writes to Snapper. Requests, approvals and reviews link to Snapper, which lets only a person decide them.

## Skills over MCP

One connection to `/mcp` serves the connectors and every Flockr skill, read live from Postgres. It follows the official MCP [Skills extension](https://modelcontextprotocol.io/extensions/skills/overview) (`internal/api/mcp_skills.go`) on MCP `2026-07-28`, and still answers older clients.

| Client | What it gets |
|---|---|
| Supports the extension | Each skill as its own native skill, plus `all-skills`, an index by group |
| Reads resources | `skill://all-skills/SKILL.md`, then any `skill://` address in it |
| Tools only | The `docs` tool, which also opens `skill://` addresses |
| Shows prompts as commands | Each skill as a prompt taking free text, without those marked `user-invocable: false` |

- **Groups** come from each skill's `group_id`. A group bound to a project is hidden unless the address names that project.
- **Address options:** `?project=SHOP` adds that project's groups, `?groups=general,acme` lists only those groups, `?exclude=spec,review` leaves out skills the client already has locally. Skills left out of the list can still be opened by address.
- **Server instructions** always fit 4,096 characters, what Claude Code keeps. With `?groups=` they name those skills with a short description. They give one line for every other group, from its row in `core.skill_groups`, and tell the model to search for anything not listed. Descriptions are shortened first.
- **Search:** the `docs` tool takes `query` in plain words and returns the best 5 skills as name, description and address, ranked by Postgres full-text search on name, description and group. Skills marked `disable-model-invocation` are left out. `name` reads a skill by its bare name.
- **Limit:** clients take 100 skills per server. Past that, skills marked `disable-model-invocation` leave the list first and stay in `all-skills`.
- **Changes** reach connected clients within about 5 seconds.
- **Locked:** skills cannot be written. A project forks one with `flockr skills fork`, and a change or a new skill is sent with `flockr skills push` and published only when approved on the Skills screen. See [docs/skill-forks-design.md](docs/skill-forks-design.md). The command needs `go build -o ~/.local/bin/flockr-skills ./cmd/flockr`.
- **Sign-in:** a bearer token when `FLOCKR_MCP_TOKEN` is set.

## Questions over MCP

Any agent connected to `/mcp`, such as Claude Code in a terminal, can ask you a question in the Decision Inbox and get your choice back by itself.

| Tool | Does |
|---|---|
| `decision_ask` | Files a question with the structured brief fields (`title`, `summary`, `external_write`, `options` with `label`, `does`, `follows`, `recommended`, `destructive`, `risks`, `undo`, optional `context`, and optional static HTML `diagram`) and returns its `D-<number>` key and UUID. When giving a brief, `external_write` is required: name the exact system or customer pages changed, or `"none"`. A brief is refused over these lengths in characters: title 80, summary 140, option label 40, option does 90, external_write 60, risks 200, undo 200. The Inbox shows one question in full (title, summary, buttons, and what changes outside) with the rest under Details, and the others as titles that wrap on narrow screens. Legacy callers sending `title`, `context`, and string `options` continue to work |
| `decision_answer` | Takes the `D-<number>` key or UUID and stays open until you choose. Returns `resolved` with the option and time, or `open` at the time limit, to call again. `wait_seconds: 0` only looks |

- **Keys:** every decision gets a permanent `D-<number>` key alongside its UUID, accepted by `GET /api/v1/decisions/{id}`, `POST /api/v1/decisions/{id}/resolve`, `decision_answer`, and `flockr decisions show|resolve <id>`.
- **Time limit:** 24 hours for a client that sends a [progress token](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/progress), kept alive by a progress update every 30 seconds. 50 seconds for any other client.
- **Claude Code** moves the call to the background after two minutes and starts working again when it ends. It drops a call after five minutes without progress. See [its time limits](https://code.claude.com/docs/en/mcp).
- **Restarts and dropped connections** end the call, not the question. The agent is told to wait a minute and call again with the same id.
- **The inbox does not record who chose**, so agents are told to confirm a delete, a payment or a message to people with you directly.
- `GET /api/v1/decisions/{id}` and `flockr decisions show <D-number|uuid>` read one decision, open or resolved.

## Model providers

| Agent provider | How inference runs | Sign-in |
|---|---|---|
| `openai-codex` | OpenAI Responses API on your ChatGPT plan | Integrations, Continue with ChatGPT |
| `anthropic` | Pi with [pi-claude-bridge](https://github.com/elidickinson/pi-claude-bridge) on the official Claude Agent SDK and its bundled Claude Code | The `claude` login on the machine running Flockr |
| `openrouter`, `gemini` | Their APIs | API key |
| Others | Pi | `pi auth` |

- Claude runs no tools of its own. Flockr executes every tool call.
- The bridge and Claude Code versions are pinned in `internal/llm/claudebridge` and installed with `bun` on first use.
- The Claude process gets a short list of environment variables, so `ANTHROPIC_API_KEY` cannot move billing to the API.
- Claude does not run when Flockr runs as root, as Claude Code refuses it. The container runs as the `flockr` user (uid 10001).
- Credentials are mode 600 files in `FLOCKR_STATE_DIR` (`/home/flockr/.pi/agent` in the container), or `~/.config/flockr` when it is not set. Override the ChatGPT file with `FLOCKR_CHATGPT_AUTH_PATH`. Claude Code keeps its own login.
- **Your own accounts, on your own copy.** The Claude and ChatGPT plans are for the person who runs this copy of Flockr. Each person signs in through the provider's own flow and pays for their own use.
- **Do not offer Flockr to others on your plan, or collect their Claude logins.** Anthropic does not let an app offer Claude sign-in, collect or store Claude credentials, or run requests on its users' plans. For a shared service, use API keys. See [Anthropic's terms](https://code.claude.com/docs/en/legal-and-compliance) and OpenAI's [sign-in guide](https://developers.openai.com/siwc/token-sharing-open-source/sign-in).
- Flockr is not made or endorsed by Anthropic or OpenAI.

## Skills screen

Skills lists every `skills/<folder>/<name>/SKILL.md` with its side files, version, last change and groups. It is a view over `core.docs`, not a second store.

- Groups are rows in `core.skill_groups`, set by each skill's `group_id`. Text before `: ` in a group's name is its heading, so `Domain: Acme` shows as Acme under Domain.
- Binding a group to a project (`POST /api/v1/projects/{id}/skill-groups`) marks its skills "Only for" that project.
- Versions compares any two versions.
- Waiting suggestions are listed first, each with its changes, Approve and Decline. There is no sign-in, so anyone on the private network can approve.
- Files & Memory leaves skills out until you search.

## Agent config and repository history

Set `FLOCKR_CONFIG_REPOS` to the registered repositories that hold your agent setup, main one first, such as `me/dotfiles,me/servers`. It can live in `.env` or Flockr's secrets.

- **Agent config** links to their rules, subagents, hooks, scripts, settings, Herdr and server files, found by folder and file names (`internal/api/agent_config.go`), and to Skills.
- They are marked and listed first under Repositories, read straight from the remote rather than an agent sandbox, and keep their full history. Other repositories keep the last 1000 commits.
- Every repository has History: recent commits, each commit's diff, and one file's history.
- There is no sign-in, so these pages rely on the private network like the rest of Flockr. Everything under `/api/v1/` and the `/git/` proxy also refuses browser requests from other sites. Callers that send no `Origin`, such as the CLI and agents, are not affected.

## Repositories agents cannot write to

`readOnlyRepos` in `internal/api/readonly_repos.go` names GitHub repositories agents may read but never change. Every outgoing request passes one check, which refuses pushes, new branches, pull requests, forks and API writes to them, whichever tool sent it. `sandbox_push` saves the branch in the private review repository named beside it instead. Nothing is listed by default.

The check covers requests Flockr sends. A credential that can write to the repository still works elsewhere, so give Flockr a token without that access where you can.

## Traces from other agents

Any agent on any machine can send standard OpenTelemetry traces to `POST /v1/traces` (OTLP over HTTP, protobuf or JSON, gzip optional). They land in `actors.spans` beside Flockr's own steps and show in Traces, filterable by agent and machine.

- Requests need `Authorization: Bearer <FLOCKR_TRACES_TOKEN>`. With no token set in secrets or the environment, the endpoint refuses everything.
- `X-Flockr-Machine` names the machine. Without it, `host.name` is used. `FLOCKR_MACHINE` names this server.
- `internal/traces/normalise.go` fills agent, model, tokens, tool, session and status from the official GenAI names or the agent's own names. Every original attribute is kept, and an agent it has never seen is stored under its `service.name`.
- A span sent twice is stored once.
- Codex sends over a thousand internal steps per turn. They are marked `internal`, hidden from the list, kept out of the R2 archive and deleted after a day. `flockr spans --trace <id>` shows them.
- `TRACES_PORT` opens a second listener that serves only this endpoint, for a Cloudflare Tunnel.

## Layout

| Path | Role |
|---|---|
| `cmd/clankr` | Server entrypoint |
| `internal/api` | Huma v1 HTTP API, durable agent loop, Swarm Boards, Electric shape proxy, SSE |
| `internal/traces` | OTLP intake, field naming and trace queries |
| `pkg/db` | Goose Postgres migrations (`migrations/`) and sqlc queries (`queries/`, `sqlcgen/`) |
| `pkg/sandbox` | `sbx` Firecracker microVM and Docker sandbox providers |
| `web` | React + Vite + TanStack DB + Tailwind v4 UI (`FlockrApp.tsx`, `boards-view.tsx`) |
| `scripts/deploy.sh` | Deploy to the SSH host in `FLOCKR_DEPLOY_HOST` (`all`, `web`, `go`, `image`, `rollback`) |

## Deploy

```bash
export FLOCKR_DEPLOY_HOST=my-server
./scripts/deploy.sh web
./scripts/deploy.sh go
./scripts/deploy.sh
./scripts/deploy.sh image
./scripts/deploy.sh rollback
```

- `web`, `go` and `all` swap files under the running container. Use `image` when `Dockerfile` or `compose.yaml` changed.
- `image` builds beside the running server, stops it, gives `flockr` its data and credential files, then starts the new container. `rollback` returns to the version before the last `image` deploy. Database migrations stay.
- After a `rollback` of the issue fields release, the old code creates issues with type `task`, which the database now refuses. Run this once in the deploy folder on the server to drop the type and priority checks:

  ```bash
  docker compose exec postgres sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "ALTER TABLE work.issues DROP CONSTRAINT IF EXISTS issues_kind_check, DROP CONSTRAINT IF EXISTS issues_priority_check;"'
  ```
- A deploy builds from the working folder, so commit or put aside unfinished work first.
- A run in progress is cancelled by any deploy and is not resumed. Send the message again.
- The files go to `/opt/flockr`, or `FLOCKR_DEPLOY_DIR`. Put `.env` there first.

## Tests

```bash
go test -race ./internal/api
cd web && bunx tsc --noEmit && bun run build
```
