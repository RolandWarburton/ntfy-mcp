# ntfy-mcp

An MCP server that lets Claude send push notifications through a self-hosted [ntfy](https://ntfy.sh) server.

## Requirements

- ntfy 2.16 or later. To schedule messages more than 3 days ahead, set its `message-delay-limit` to `8784h`.
- [Dex](https://dexidp.io), for sign-in
- Traefik, on a Docker network called `services`

## Create the ntfy user

```sh
docker exec -it ntfy ntfy user add claude-mcp
docker exec -it ntfy ntfy access claude-mcp claude rw # repeat for each topic
docker exec -it ntfy ntfy token add --label=ntfy-mcp claude-mcp
```

## Configure

In `~/services/ntfy-mcp` on the server, create:

- `.env` from [.env.sample](.env.sample), with the token from above and the server's hostname
- `config.toml` from [config.example.toml](config.example.toml), with your URLs, email and topics

Add a client to Dex's config and restart it:

```yaml
staticClients:
  - id: ntfy-mcp
    name: ntfy-mcp
    public: true
    redirectURIs:
      - https://claude.ai/api/mcp/auth_callback
```

## Deploy

From your machine:

```sh
make deploy DEPLOY_HOST=user@host
```

This tests, builds and starts the new version. It never changes `config.toml` or `.env`. After editing either, run `docker compose up -d --force-recreate` on the server.

To roll back, on the server:

```sh
docker image ls ntfy-mcp
docker tag ntfy-mcp:<version> ntfy-mcp:latest
docker compose up -d
```

## Add it to Claude

In claude.ai, add a custom connector with the URL `https://<MCP_HOST>/mcp`. Under advanced settings, set the client ID to `ntfy-mcp` and leave the secret blank.

## Log

Sends and cancels are logged to the `data` volume, without the title, message or link, and kept for 30 days (`retention_days`).

## Licence

[GPL-3.0](LICENSE)
