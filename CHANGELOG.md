# Changelog

## Unreleased

- Return populated `users` entries (echoing `requestedusers`, defaulting to the caller's XUID, and each `requestedscids` entry with an empty `stats` array) on `userstats.xboxlive.com` (`POST /batch?operation=read` and `GET /users/.../scids/{scid}/stats/...`), fixing a Switch Minecraft Bedrock v1.26.71 post-sign-in crash caused by Bedrock dereferencing `results[0]` when `users` was empty (`openpak/prds#894`).
- Preserve MSA `client_id` in issued MSA access/refresh tokens and resolve the caller's Xbox `TitleId` across `POST title.auth.xboxlive.com/title/authenticate` (via `Properties.TitleId` or `RpsTicket`), `POST user.auth.xboxlive.com/user/authenticate`, `POST sisu.xboxlive.com/authorize`, and `POST xsts.auth.xboxlive.com/xsts/authorize` instead of falling back to `DefaultTitle` (`1739375565`); merge `XBL_TITLES` onto built-in title defaults so stale env files cannot drop Minecraft Bedrock (`00000000441CC96B=2047319603`), and serve `accountstroubleshooter.xboxlive.com/Users/current/profile` (`openpak/prds#832`).
- Fix typed-nil `achClient` panic in `cmd/xbld/main.go` (and guard nil receivers in `internal/ach`) when `XBL_ACHIEVEMENTS_ADDR` is unset, which crashed `profile.xboxlive.com` (`Gamerscore`), `peoplehub.xboxlive.com` (for any user with friends/pending requests), and `achievements.xboxlive.com`.
- Restore Minecraft Dungeons Switch Xbox Title ID to `1739375565` (`0x67ACC3CD`, reverting the bogus `1739551181` = `0x67AF71CD` decimal conversion that caused XAL to reject SISU sign-in on Switch) and remember valid numeric `TitleId` values from `POST sisu.xboxlive.com/authenticate` per `X-SessionId` for `POST sisu.xboxlive.com/authorize` (`openpak/prds#788`).
- Implement `PUT`/`DELETE` `social.xboxlive.com/users/{who}/people/gt(<gamertag>)` and `/people/xuid(<xuid>)` backed by account core (`ResolveHandle`, `ListAccounts`, `RequestFriend`, `AcceptFriend`, `RemoveFriend`, `GetRelationship`, `ListOutgoingRequests`) with RTA `http://social.xboxlive.com/users/xuid(...)/friends` change notifications so players can add and remove friends by nickname in-game.
- Support PeopleHub `/people/friends` (Minecraft Dungeons II / XSAPI v4+), `/people/xuids(...)`, `/people/search?q=`, `/people/recommendations`, `isFriend` field, and RTA title presence fallback.
- Implement `multiplayeractivity.xboxlive.com` (`PUT`/`DELETE /titles/{titleId}/users/{xuid}/activities`, `POST /titles/{titleId}/activities/query`, `POST /titles/{titleId}/invites` over RTA `notificationData`, `/recentplayers`, disconnect & erasure cleanup) for Minecraft Dungeons II and XSAPI MPA titles.
- Add Minecraft Legends Switch (`00000000445D26CC=1639060910`, SCID `00000000-0000-0000-0000-000061b215ae`) to default `XBL_TITLES`, People title names (`"1639060910": "Minecraft Legends"`), and per-title MPSD `TitleMaxMembers` (`8` for 4v4 PvP / 4-player co-op).
- Add Minecraft Dungeons II Switch (`00000000497C1B94=1805509784`, SCID `00000000-0000-0000-0000-00006b9de498`) to default `XBL_TITLES`, People title names (`"1805509784": "Minecraft Dungeons II"`), and NSAL entries for `vex.minecraftservices.com` and `vex-staging.minecraftservices.com` (HTTPS/WSS).
- Add Minecraft Bedrock Switch (`00000000441CC96B=2047319603`) to default `XBL_TITLES`, People title names (`"2047319603": "Minecraft"`), and per-title MPSD `TitleMaxMembers` (`40`).
- Add NSAL endpoints for `*.minecraft-services.net` (HTTPS/WSS), `*.realms.minecraft-services.net`, `*.realms.minecraft.net`, `*.minecraft.net`, and `b980a380.minecraft.playfabapi.com` / `*.minecraft.playfabapi.com`.
- Route Xbox club, media, screenshot, comment, post, reputation, avatar, and `mobile.events.data.microsoft.com` hosts cleanly.
- Support MPSD `type: "search"` handles (`POST /handles`, `GET`/`DELETE /handles/{id}`, and `POST /handles/query` with OData tag/string/number filtering) used by Grounded Crossplay matchmaking.
- Add Grounded Shared Worlds (`as-maine-sharedsave-prod.azurewebsites.net`) and Community Playgrounds (`as-maine-playground-prod.azurewebsites.net`) endpoints to NSAL, and accept telemetry on `self.events.data.microsoft.com`.
- Add Grounded (`000000004027A245=2105342780`) to default `XBL_TITLES` and People title names (`"2105342780": "Grounded"`).
- Add `POST /internal/v1/xsts/verify` on the private internal listener (`XBL_INTERNAL_ADDR`, `X-Internal-Key`) so downstream services (such as `openpak/playfab` for `LinkXboxAccount` / `LoginWithXbox`) can verify `XBL3.0` tokens and resolve the caller's OpenPak account ID, XUID, and Gamertag without sharing `xbl`'s signing key.
- Echo the client's requested SISU `Sandbox` (defaulting to `"RETAIL"`) and answer `SpeechAccessibility` on `/users/me/profile/settings`.
- Implement interactive SISU web sign-in (`POST sisu.xboxlive.com/authenticate` returning `MsaOauthRedirect` + `X-SessionId`, `GET`/`POST login.live.com/oauth20_authorize.srf`, and `grant_type=authorization_code` with PKCE S256 on `/oauth20_token.srf`) for XAL titles like Grounded.

## v0.2.0 - 2026-11-04

- Account erasure (card #120): `DELETE /internal/accounts/{account_id}/data` with `Authorization: Bearer <ACCOUNT_ERASE_KEY>`, served on the
  existing internal listener (`XBL_INTERNAL_ADDR`, default `:23513`, container network only; 503 when the key is unset; other
  internal routes still use `X-Internal-Key`). Removes the account's `xuid_map` rows (Postgres and memory), its cached identity, presence,
  MPSD session memberships (a session left empty ends) and handles, pending device-code grants, and closes its RTA sockets. One
  `account erased` log line; idempotent. Nothing authored by the account is kept; xbl stores no content.

## v0.1.1 - 2026-11-03

- The XUID reverse map moved from `xuids.json` to Postgres (schema `xbl` of the shared `xbox` database). `XBL_DATABASE_URL` is required. New XUIDs are written at once, not only on the periodic flush. `token.key` stays a file under `XBL_STATE_DIR`.
- Tests run against Postgres (`XBL_TEST_DATABASE_URL`) and cover a restart on the same database.
