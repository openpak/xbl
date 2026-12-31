# Deploy: xbl

## Listeners

| Port | Use |
| --- | --- |
| 23510 | plain HTTP, for a front that terminates TLS itself |
| 23511 | TLS (Traefik passes the names through). A ClientHello for a name listed in `XBL_LEGACY` that offers neither ECDHE nor TLS 1.3 (the Xbox 360's XAM) is spliced unchanged to that name's legacy backend |
| 23512 | `GET /health` |
| 23513 | private internal API (never routed publicly; `X-Internal-Key`): website `/link` approval (`GET /internal/v1/link/{user_code}`, `POST /internal/v1/link/approve {"user_code","account_id"}`; 404 carries `reason`: `unknown`, `expired`, or `used`) and XSTS token verification (`POST /internal/v1/xsts/verify {"xbox_token"}` for downstream services such as `openpak/playfab`) |

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `XBL_HTTP_ADDR` | `:23510` | plain HTTP listener (`off` disables) |
| `XBL_TLS_ADDR` | unset | TLS listener |
| `XBL_TLS_CERT`, `XBL_TLS_KEY` | `/app/tls/xbl.pem`, `/app/tls/xbl.key` | leaf (+CA) for the served names |
| `XBL_LEGACY` | unset | `sni=host:port,...` legacy backends for shared names |
| `XBL_HEALTH_ADDR` | `:23512` | health listener |
| `XBL_INTERNAL_ADDR` | `:23513` | private approval API (`off` disables) |
| `XBL_INTERNAL_KEY` | `WEBSITE_INTERNAL_KEY` | key the approval API requires |
| `XBL_STATE_DIR` | `/app/state` | token key (a file) |
| `XBL_DATABASE_URL` | required | Postgres DSN (schema `xbl` of the `xbox` database); holds the XUID map |
| `XBL_CORE_URL` | `http://openpak-account:20001` | account core gRPC |
| `XBL_CORE_KEY` | `CORE_INTERNAL_KEY` | account core internal key |
| `XBL_ACHIEVEMENTS_ADDR` | unset | optional achievements core gRPC address (`openpak-achievements:20221`) for `achievements.xboxlive.com` and profile Gamerscore |
| `XBL_ACHIEVEMENTS_KEY` | `ACHIEVEMENTS_INTERNAL_KEY` | achievements core internal key (`x-internal-key` metadata) |
| `XBL_LINK_URL` | `https://openpak.org/link` | shown to the console as the verification URI |
| `XBL_LINK_REDIRECT` | unset | set (e.g. `https://openpak.org/link`): the public `/link` form becomes a 302 to that page with `?code=`; the website signs the person in and approves through the private API |
| `XBL_TITLES` | `000000004426B87D=1739375565,00000000497C1B94=1805509784,000000004027A245=2105342780,00000000441CC96B=2047319603,00000000445D26CC=1639060910` | MSA client id to Xbox title id overlays merged onto the built-in mappings (Minecraft Dungeons, Minecraft Dungeons II, Grounded, Minecraft Bedrock, Minecraft Legends) |
| `XBL_OBSERVE_BODIES` | unset | `1` logs request/response bodies with credentials redacted (test accounts only) |

## Build and test

```sh
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
podman build -t localhost/openpak-xbl:local .
```

An example quadlet is in [deploy/openpak-xbl.container](../deploy/openpak-xbl.container).

## Account erasure

`DELETE /internal/accounts/{account_id}/data` with `Authorization: Bearer <ACCOUNT_ERASE_KEY>` on the internal listener
(`http://openpak-xbl:23513`, never published; not served when `ACCOUNT_ERASE_KEY` is unset or `XBL_INTERNAL_ADDR=off`).
Reply `{"service":"xbl","rows":N}`. Erased: the `xbl.xuid_map` row(s) of the account, the in-memory XUID map and identity
cache, presence, MPSD memberships and handles, MPA activities, pending device-code grants, open RTA sockets. Kept: nothing. Tokens are
stateless and signed; they stop working because the core refuses the account.
