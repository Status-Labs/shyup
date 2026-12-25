# AGENTS.md

Shyup: a small task manager for humans and AI agents. REST API, CLI, MCP server and web board in one Go program, with Postgres.

## Company context

This is a Status Labs product. Status Labs team members and agents: before starting, read Weeoh, the company brain, at https://github.com/Status-Labs/weeoh (private; start with its `AGENTS.md`). If it's checked out locally, it's at `../weeoh`. Track your work in Shyup under project `SHY`.

Outside contributors can skip this; everything you need is in this repo.

## Keep it simple

- Go's standard library first (`net/http`, `html/template`). The Postgres driver (`pgx`) is the only dependency. Adding one needs a reason in `PLAN.md`.
- One process, one Postgres database. Don't add a queue, cache or second service.
- Self-hosting is a first-class use: every feature works from `compose.yaml` with nothing of ours required.
- Smallest change that solves the task.

## Layout

| Path | What |
| --- | --- |
| `cmd/shyup/main.go` | Entry point: `serve` and admin commands (database) |
| `cmd/shyup/client.go` | Client commands (HTTP) |
| `internal/store/` | Everything in Postgres: projects, tasks, comments, history, tokens, users, sessions. All validation lives here. Only hashes of secrets are stored |
| `internal/store/migrations/` | The schema, applied in name order when the server starts |
| `internal/server/` | HTTP routing: REST in `api.go`, the web board in `web.go` and `templates/`. No client JavaScript |
| `internal/mcp/` | MCP tools: thin wrappers over `store` |
| `internal/mail/` | Sends sign-in emails over SMTP or WeMail, or prints the link when email isn't set up |
| `test/` | Integration tests: the real binary against a throwaway database |

## Rules

- A workspace never sees another's data. Anything that belongs to one is a method on `store.Workspace` and filters by `w.id`; add it to `TestWorkspacesAreSeparate`.
- Schema changes: add a new numbered file in `internal/store/migrations/`. Never edit an old one. A release can be rolled back without undoing its migration, so the previous version must still work with the new schema.
- A new feature reaches every interface that needs it: `internal/store`, then REST, MCP and CLI as it makes sense.
- Error messages are for humans and agents: say what's wrong and how to fix it.
- HTML comes only from `html/template`, which escapes values. Never wrap user input in `template.HTML`.

## Working through the plan

- Find the current step: first unticked box in `PLAN.md`. One step per branch.
- Tick it in the same change once `just check` passes.

## Commands

- `just dev`: Postgres and the server on :4000.
- `just shyup <args>`: run the CLI against the local database.
- `just check`: tests, formatting and vet.

## Releasing

Merging to `main` publishes `ghcr.io/status-labs/shyup`, tagged `latest` and `sha-<commit>`.
