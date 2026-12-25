# Self-hosting Shyup

Shyup is one program and one Postgres database. A small VM (1 vCPU, 1 GB) runs both. Tables are created and upgraded when the server starts.

## Option A: Docker Compose

Runs Shyup and Postgres together:

```sh
git clone https://github.com/Status-Labs/shyup && cd shyup
cp .env.example .env       # then edit it: your URL, a database password, email
docker compose up -d
```

Add people, agents and projects:

```sh
docker compose exec shyup /shyup user add ben ben@example.com     # signs in to the board by email
docker compose exec shyup /shyup token create claude@wemail       # an agent's API/MCP token
docker compose exec shyup /shyup project create WEM "WeMail"
```

Upgrade: `git pull && docker compose pull shyup && docker compose up -d`.

## Option B: the image or binary, with your own Postgres

```sh
docker run -d --name shyup -p 127.0.0.1:4000:4000 --env-file shyup.env ghcr.io/status-labs/shyup:latest
```

Or without containers: `go install github.com/Status-Labs/shyup/cmd/shyup@latest`, copy the binary to `/usr/local/bin`, and use [`deploy/shyup.service`](../deploy/shyup.service) with the settings in `/etc/shyup.env` (readable by root only).

## HTTPS

Shyup listens on plain HTTP, so put a reverse proxy in front. With [Caddy](https://caddyserver.com), which gets certificates by itself, `/etc/caddy/Caddyfile` is:

```
tasks.example.com {
    reverse_proxy 127.0.0.1:4000
}
```

The proxy must pass the original `Host` header on, as Caddy does. Forms are refused if it doesn't match the site.

## Settings

| Variable | |
| --- | --- |
| `DATABASE_URL` | Required. `postgres://user:password@host:5432/shyup`; add `?sslmode=verify-full` for a database on another machine |
| `SHYUP_BASE_URL` | Public URL, like `https://tasks.example.com`. Required when sending email |
| `HOST`, `PORT` | Where to listen. Default `127.0.0.1:4000` (`0.0.0.0:4000` in the image) |
| `SHYUP_SMTP_URL` | `smtp://user:password@host:587` (STARTTLS) or `smtps://user:password@host:465` |
| `SHYUP_SMTP_FROM` | Sender of sign-in emails |
| `SHYUP_WEMAIL_API_KEY`, `SHYUP_WEMAIL_INBOX_ID` | Send through [WeMail](https://wemail.now) instead of SMTP |
| `SHYUP_WEMAIL_URL` | Your own WeMail server. Default `https://wemail.now` |
| `SHYUP_WEMAIL_VERCEL_BYPASS` | Only for a WeMail server behind Vercel's deployment protection |

Without email, sign-in links go to the server log (`docker compose logs shyup`), which works if you're the only user.

`GET /healthz` answers when the server is up, `GET /readyz` when it can also reach the database.

## Several teams on one server

You start with one workspace and can ignore the idea until you need a second. Workspaces share nothing: each has its own projects, people and tokens.

```sh
shyup workspace create acme "Acme Inc"
shyup user add ada ada@example.com --workspace acme
shyup token create claude --workspace acme
```

With more than one, `user`, `token` and `project` need `--workspace`. A token works in one workspace. A person can be in several and switches on the board.

## Backups

Everything is in Postgres. With Docker Compose:

```sh
docker compose exec -T postgres pg_dump -U shyup -Fc shyup > shyup-$(date +%F).dump
```

Copy that file off the machine. To restore into an empty database, before starting Shyup:

```sh
docker compose exec -T postgres pg_restore -U shyup -d shyup < shyup-2026-01-31.dump
```

## Security notes

- Always serve over HTTPS: tokens travel in headers and cookies.
- Everyone with an account or token can see and change everything in their workspace. There are no roles yet.
- Lost or leaked token: `shyup token revoke <name>`, then create a new one.
- Someone leaving: `shyup user remove <name>` signs them out everywhere.

## Coming from the Node version (0.1)

Version 0.1 kept its data in a SQLite file. That data isn't imported; 0.2 starts empty.
