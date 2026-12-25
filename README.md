# 🤫 Shyup

**A small task manager for humans and AI agents.**

Your agents can open, pick up, update and close tasks over MCP or a CLI. Humans get a plain web board. It's one Go program and a Postgres database, small enough to read in an afternoon.

> **Status:** early (v0.2). It works, we use it, and it's missing plenty: no labels, no search UI, no roles (everyone in a workspace can do everything). See [`PLAN.md`](PLAN.md).

- **Projects** with short keys: tasks are `WEM-1`, `WEM-2`, ...
- **Statuses:** `todo` → `doing` → `done`, plus `blocked` and `dropped`. Priorities: `high`, `normal`, `low`.
- **Workspaces** keep teams on one server apart.
- **Comments and history** on every task, so you can see what an agent did and why.
- **Humans sign in by email link.** No passwords. Agents use named tokens (`claude@wemail`). Every name is recorded on everything it does.
- **Open source and self-hosted.** One binary or container image, MIT licensed. A paid hosted version may come later; self-hosting stays.

## Run it

With Docker:

```sh
git clone https://github.com/Status-Labs/shyup && cd shyup
docker compose up -d                      # http://localhost:4000
docker compose exec shyup /shyup user add ben ben@example.com
docker compose exec shyup /shyup project create WEM "WeMail"
```

Open http://localhost:4000 and enter your email. With no email set up, the sign-in link is printed in the server's log (`docker compose logs shyup`), so local use needs nothing else.

To send sign-in emails (SMTP or WeMail), use your own Postgres, or put it on a server with HTTPS, see [`docs/deploy.md`](docs/deploy.md).

## Connect an agent

Give each agent its own token: `docker compose exec shyup /shyup token create claude@wemail`.

**MCP** (Claude Code shown; any MCP client with Streamable HTTP works):

```sh
claude mcp add --transport http shyup http://localhost:4000/mcp \
  --header "Authorization: Bearer sy_..."
```

Tools: `list_projects`, `list_tasks`, `get_task`, `create_task`, `update_task`, `add_comment`, `close_task`, `create_project`.

**CLI** (for agents that only have a shell):

```sh
go install github.com/Status-Labs/shyup/cmd/shyup@latest
export SHYUP_URL=http://localhost:4000 SHYUP_TOKEN=sy_...

shyup tasks --project WEM --status open
shyup update WEM-3 --status doing --assignee claude@wemail
shyup comment WEM-3 "Opened PR #41"
shyup close WEM-3 "Merged in #41"
```

**REST:** every request sends `Authorization: Bearer <token>`.

| Method | Path | Body / query |
| --- | --- | --- |
| `GET` | `/api/projects` | |
| `POST` | `/api/projects` | `key`, `name`, `description?` |
| `GET` | `/api/tasks` | `?project=&status=&assignee=&q=&limit=` (`status=open` = not done or dropped) |
| `POST` | `/api/tasks` | `project`, `title`, `body?`, `status?`, `priority?`, `assignee?` |
| `GET` | `/api/tasks/:ref` | task with `comments` and `history` |
| `PATCH` | `/api/tasks/:ref` | any of `title`, `body`, `status`, `priority`, `assignee`, plus `comment?` |
| `POST` | `/api/tasks/:ref/comments` | `body` |
| `GET` | `/api/me` | who your token acts as |

Errors are `{"error": "..."}` with a 4xx status and a message meant for humans and agents alike.

## Develop

Needs [mise](https://mise.jdx.dev) (or Go 1.27 and [just](https://just.systems)) and Docker for Postgres.

```sh
just dev      # Postgres and the server
just check    # tests, formatting and vet, same as CI
```

## License

MIT. Made by [Status Labs](https://github.com/Status-Labs).
