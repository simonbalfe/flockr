# flockr Architecture

Modular Go monolith for one private server (private-network UI plus a separate webhook-only listener), structured around Postgres with one schema per module.

| Module | Postgres Schema | Responsibility |
|---|---|---|
| `kernel` | `kernel.*` | Shared credentials, skills, 1 MCP gateway (`tools_search` + `code_exec`) |
| `actors` | `actors.*` | Durable actor runtime for both persistent bots and ephemeral coding workers (`pi-acp` + OpenRouter) |
| `llm` | none | Model providers: ChatGPT plan (Responses API), Claude plan (Pi `claude-bridge` on the Claude Agent SDK), Pi, OpenRouter, Gemini. Tools always run in Flockr |
| `work` | `work.*` | Linear-style projects, issues, and decision inbox |
| `git` | `git.*` | Pluggable `RepoProvider` adapter (GitHub + optional self-hosted Forgejo) |
| `sandbox` | none | Pluggable hands (`sbx`, Docker, Firecracker) + `workerd` V8 isolates |
