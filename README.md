# invidious-libretube-sync

Use your [Invidious](https://github.com/iv-org/invidious) account in [LibreTube](https://github.com/libre-tube/LibreTube).

This is a small Go service that speaks the account APIs LibreTube supports, the LibreTube sync server API and the Piped account API. It backs both with your Invidious account.

Log in with your Invidious username and password. No second account, no copied subscriptions and no playlist mirror to keep in sync.

## What maps where

| Invidious account data | LibreTube |
| --- | --- |
| Subscriptions | Subscriptions, with subscribe and unsubscribe written back |
| Your playlists | Playlists, including create, rename, describe, delete, add and remove |
| Subscribed public playlists | Playlist bookmarks |
| Watch history | Watch history, including watched, unwatched and clear |
| Subscription feed | Feed in Piped mode. In sync-server mode LibreTube builds the feed from your subscriptions |

Some things have no Invidious equivalent, so this service stores them in its own small data file, keyed to your account:

- Subscription groups
- Watch positions and watched state: watching, completed, planned, dropped
- Playlist thumbnail overrides
- Cached channel and video metadata like avatars, verified badges, titles and upload dates

Preferences, muted channels and hidden videos are not synced because LibreTube has no equivalent. Deleting the account or changing the password from LibreTube is refused on purpose. That is your real Invidious account, so manage it in Invidious.

## Run

With Docker:

```sh
# edit INVIDIOUS_URL in docker-compose.yml first
docker compose up -d --build
```

Or directly:

```sh
INVIDIOUS_URL=https://invidious.example.com go run ./src
# or: go build -o invidious-libretube-sync ./src && INVIDIOUS_URL=... ./invidious-libretube-sync
```

Put it behind HTTPS. Your existing reverse proxy is fine.

`INVIDIOUS_URL` can be an internal, LAN or container address. It only needs to be reachable from this service. An internal address also avoids going through any public gateway in front of Invidious.

## LibreTube setup

Recommended, sync-server mode. This syncs groups, bookmarks and watch positions.

1. Open Settings, then Account, then Sync server type, then choose **LibreTube sync server**.
2. Set Sync server URL to wherever you run this service, for example `https://sync.example.com/`.
3. Log in with your Invidious username and password.

Piped mode also works. Set the sync type to **Piped** and the auth instance to the same URL, then log in the same way. In Piped mode, subscriptions, playlists and the server-side feed sync, but groups, bookmarks and watch history stay local to the phone.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `INVIDIOUS_URL` | required | Base URL of your Invidious instance |
| `LISTEN_ADDR` / `PORT` | `:8080` | Listen address or port |
| `SECRET_KEY` | generated | Signs tokens and encrypts the Invidious session inside them. If unset, one is generated and stored next to the data file |
| `DATA_FILE` | `data/data.json` | Stores groups, watch positions and the metadata cache |
| `ALLOW_REGISTRATION` | `true` | Lets LibreTube's register button create an Invidious account. Set `false` if everyone already has an account |
| `TOKEN_TTL_DAYS` | `365` | How long a LibreTube login token stays valid |
| `FETCH_CHANNEL_METADATA` | `true` | Fetch channel avatars and verified badges from Invidious, cached for 30 days |
| `FETCH_VIDEO_METADATA` | `true` | Fetch video titles and dates for watch history, cached for 90 days |
| `METADATA_WORKERS` | `8` | Parallel metadata fetches |
| `BASE_PATH` | empty | Serve under a sub-path like `/sync`. The proxy must pass the prefix through |

## Notes

- LibreTube sends your Invidious password to this service at login. The token it stores afterwards grants full access to your Invidious session. Treat this service like part of your Invidious instance: use HTTPS only, and do not expose it to people you would not give an Invidious login to. If a token ever leaks, revoke that session in Invidious under `/token_manager`.
- Invidious can create an account on first login if registration is enabled there. A mistyped username at login can create an empty account. Disable registration on your Invidious instance and set `ALLOW_REGISTRATION=false` if you want login to use only existing accounts. Captcha-protected registration cannot be completed through LibreTube; register in Invidious first.
- The first subscriptions or history load can take a while. Avatars and video metadata are fetched from your Invidious instance once, then cached in the data file.
- Watch history entries that only exist in Invidious get state `completed` and a first-seen date, because Invidious stores neither positions nor dates. Entries deleted in Invidious disappear here too.
- Back up the data file and the `secret.key` next to it if you did not set `SECRET_KEY`. Everything else lives in Invidious.

## Development

```sh
go test ./...
go vet ./...
```

The tests run against a fake Invidious that implements the authenticated API surface this service uses.
