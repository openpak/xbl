# Xbox Network Server

OpenPak's Xbox Network Server.

| | |
| --- | --- |
| Network | Xbox Live: XAL and XSAPI titles on Nintendo Switch, PC and phones |
| Role | Modern Xbox Live services: MSA device-code sign-in, Xbox token chain, friends, presence, MPSD sessions and RTA |
| Depends on | [`account`](https://github.com/openpak/account) (account core, gRPC) |
| Used by | [`website`](https://github.com/openpak/website) (`/link` page approval) |
| Image | `localhost/openpak-xbl:local` (built from the Dockerfile) |
| Licence | AGPL-3.0-only |

## What it serves

| Endpoint | What |
| --- | --- |
| `login.live.com`, `device.auth`, `title.auth`, `user.auth`, `xsts.auth`, `sisu.xboxlive.com` | MSA device-code sign-in and the Xbox token chain |
| `social.xboxlive.com`, `peoplehub.xboxlive.com`, `userpresence.xboxlive.com` | friends (list, add/remove by gamertag or XUID, `/people/social`, `/people/friends`, `/people/batch`, `/people/search`), presence |
| `sessiondirectory.xboxlive.com`, `multiplayeractivity.xboxlive.com`, `rta.xboxlive.com` | MPSD sessions, Multiplayer Activity (`PUT`/`DELETE`/`POST` activities & invites), and the Real-Time Activity websocket |
| `title.mgt.xboxlive.com`, `profile.xboxlive.com`, `images-eds.xboxlive.com` | NSAL documents, profile settings, gamerpics |
| `notify.xboxlive.com` | notification endpoint registration |
| `achievements.xboxlive.com` | XSAPI v2 achievements reads and Title-Managed progress updates (backed by `achievements` core) |
| `privacy`, `userstats`, `client-strings` | permissive or empty answers |
| `vortex-events.xboxlive.com`, `*.data.microsoft.com`, `self.events.data.microsoft.com` | telemetry, accepted and dropped |

The full host table is in [protocol.md](docs/protocol.md).

## Run

xbl runs as a container. The shortest build command is:

```sh
podman build -t localhost/openpak-xbl:local .
```

Listeners, configuration and the example quadlet are in [deploy.md](docs/deploy.md).

## Docs

- [Protocol](docs/protocol.md)
- [Deploy](docs/deploy.md)

## Licence

AGPL-3.0-only. See [LICENSE](LICENSE).
