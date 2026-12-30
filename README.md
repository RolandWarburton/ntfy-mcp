# ntfy-mcp

An MCP server that lets Claude send push notifications through a self-hosted [ntfy](https://ntfy.sh) server.

## Create the ntfy user

Run these on the ntfy server. They assume its container is called `ntfy`; without Docker, leave out `docker exec -it ntfy`.

```sh
# Asks you to choose a password
docker exec -it ntfy ntfy user add claude-mcp

# Repeat for each topic Claude may use
docker exec -it ntfy ntfy access claude-mcp claude rw

# Prints a token starting with tk_
docker exec -it ntfy ntfy token add --label=ntfy-mcp claude-mcp
```

## Fill in `.env`

```sh
cp .env.sample .env
chmod 600 .env
```

| Variable | Value |
| --- | --- |
| `NTFY_TOKEN` | The `tk_` token from the last command |
| `MCP_HOST` | Hostname the server is published on, such as `ntfy.example.com` |

Never commit `.env`: it holds a live token.

## Fill in `config.toml`

```sh
cp config.example.toml config.toml
```

Set the URLs, your email and the topics. The comments in the file explain each setting.

## Set up sign-in

Claude signs in through [Dex](https://dexidp.io). Add a public client to Dex's config and restart Dex:

```yaml
staticClients:
  - id: ntfy-mcp
    name: ntfy-mcp
    public: true # PKCE, so there's no secret
    redirectURIs:
      - https://claude.ai/api/mcp/auth_callback
```

## Deploy

This needs Docker on both machines, and Traefik on the server with a Docker network called `services`. ntfy must be version 2.16 or later. To schedule messages more than 3 days ahead, also set its `message-delay-limit` to `8784h`.

Put `config.toml` and `.env` in `~/services/ntfy-mcp` on the server, then run this from your machine:

```sh
make deploy DEPLOY_HOST=user@host
```

It tests, builds the image, copies it over SSH, starts it and waits until it's healthy. It never copies or changes `config.toml` or `.env`. After editing either of them, run `docker compose up -d --force-recreate` on the server.

To roll back, pick an earlier version on the server and make it `latest`:

```sh
docker image ls ntfy-mcp
docker tag ntfy-mcp:<version> ntfy-mcp:latest
docker compose up -d
```

## Add it to Claude

In claude.ai, add a custom connector with the URL `https://<MCP_HOST>/mcp`. Under advanced settings, enter `ntfy-mcp` as the client ID and leave the secret blank.

## Log

Sends and cancels are logged to one file a day in the `data` volume, without the title, message or link. Files are deleted after 30 days, or whatever `retention_days` says.

## Licence

[GPL-3.0](LICENSE)
