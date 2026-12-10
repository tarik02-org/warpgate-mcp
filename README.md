# warpgate-mcp

Stateless MCP server that lets agents list Warpgate SSH targets and request
tickets for them. The ticket login never reaches the agent in plaintext: it is
encrypted to a post-quantum age recipient the agent generates for each request,
and only the agent's local key can decrypt it.

The server holds no credentials. Every request must carry a Warpgate admin API
token in `X-Warpgate-Token`; an MCP gateway in front of the server injects it
and handles approval.

## Tools

- `list_targets` lists SSH targets by name and description.
- `request_ticket` takes `target`, `description`, `recipient` (`age1pq1...`),
  and optionally `uses` (unlimited when omitted) and `ttl_seconds`. It returns
  the ticket ID, expiry, remaining uses and the armored age ciphertext of
  `ticket-<secret>@<ssh host>`.

Agent side (age 1.3 or newer):

```sh
d=$(mktemp -d)
age-keygen -pq -o "$d/key"
age-keygen -y "$d/key"   # pass as recipient
age -d -i "$d/key" -o "$d/login" <<<"$ciphertext"
ssh "$(cat "$d/login")"
```

## Configuration

| Flag                   | Env                  | Default        |
| ---------------------- | -------------------- | -------------- |
| `--listen`             | `LISTEN`             | `:8080`        |
| `--warpgate-url`       | `WARPGATE_URL`       | required       |
| `--warpgate-username`  | `WARPGATE_USERNAME`  | required       |
| `--warpgate-ssh-host`  | `WARPGATE_SSH_HOST`  | Warpgate host  |
| `--ticket-default-ttl` | `TICKET_DEFAULT_TTL` | `1h`           |
| `--ticket-max-ttl`     | `TICKET_MAX_TTL`     | `24h`          |

MCP is served at `POST /mcp`, health at `GET /healthz`.

## Warpgate setup

Tickets are issued for `WARPGATE_USERNAME`, so that user needs a role on every
target agents may reach. The API token should belong to a user whose admin role
grants only `tickets_create`.

## Build

```sh
go build .
goreleaser release --snapshot --clean   # release archives and images
```

## Releases

Images are published to `ghcr.io/tarik02-org/warpgate-mcp`, binaries to GitHub
releases.

- Merging the release-please pull request publishes `vX.Y.Z` (image tags
  `X.Y.Z` and `latest`).
- Every other push to `master` publishes a nightly prerelease
  `vX.Y.Z-nightly.<UTC time>` (image tags of the same version and `nightly`).
  The 15 newest are kept.
- A pull request labelled `build-artifacts` publishes `vX.Y.Z-pr.<number>`,
  replaced on each push and deleted when the pull request closes.
