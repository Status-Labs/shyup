# Shyup — Plan

A task manager for a company where AI agents do much of the work. Simpler than Jira: projects, tasks, comments, history. Agents and humans use the same API.

## Principles

- One Go program and one Postgres database, with as few dependencies as we can. Easy to read, easy to host, easy to back up.
- Open source and self-hostable first. A hosted version is the same code, run by us.
- Every action is attributed to a named token, and every change is in the history.
- Agents are first-class: MCP and CLI are as complete as the web board.
- Grow only when using it shows a real need.

## Phase 1 — First version

1. [x] SQLite schema with migrations: projects, tasks, comments, events, tokens.
2. [x] Tasks: create, list (filter by project, status, assignee, text), get, update, comment, close. Refs like `WEM-12`.
3. [x] Named tokens, hashed at rest; create, list and revoke from the CLI.
4. [x] REST API under `/api`.
5. [x] MCP server at `/mcp` (Streamable HTTP, JSON responses).
6. [x] CLI for admins (local DB) and clients (HTTP).
7. [x] Web board: sign in with a token, board per project, task page with update and comment forms, new-task form.
8. [x] Integration tests over the real CLI and server.
9. [x] Deploy guide: systemd + Caddy, and Docker.

## Phase 2 — Use it for real

1. [x] Humans sign in to the board with an emailed link (sent through WeMail, or printed to the log). Agents keep tokens.
2. [x] Rewrite in Go on Postgres, so it ships as one binary or image, and a hosted version can grow on the same database. `pgx` is the one dependency: Go's standard library has no Postgres driver. SMTP for sign-in email, so self-hosters don't need WeMail.
3. [ ] Deploy our instance at `shyup.dev`, then move Status Labs work into it (projects from Weeoh's `software/manifest.yaml`).
4. [ ] Connect our agents over MCP. They run on Convoy VMs, which get Shyup's URL, token and MCP setup (Convoy PLAN, Stage 1b).
5. [ ] Check our Postgres backups with a test restore.
6. [ ] Write down what hurts after two weeks of use; that list drives Phase 3.

## Phase 3 — Likely next (only if Phase 2 shows the need)

- Labels.
- Parent tasks / checklists for splitting work.
- Webhooks on task changes, so agents can react instead of polling.
- "Claim" that sets `doing` and assignee atomically, so two agents never take the same task.
- Search and filters on the web board.
- Token scopes (read-only, per project).
- Open mode: a public, read-only board for open source projects, no sign-in needed to view.
- Sync with GitHub Issues for public repos.

## Phase 4 — Hosted version

What it needs, roughly in order:

- [x] Workspaces: each has its own projects, tasks, tokens and people. One email can be in several. A self-hosted server has one, called `default`, unless an admin makes more.
- [ ] Sign up without an admin, invite teammates, and manage tokens in the web board.
- [ ] Roles, at least admin and member.
- [ ] Rate limits and per-workspace limits.
- [ ] Billing.
- [ ] Export, so people can leave for a self-hosted server (and the other way round).
