# Sync Drive

Self-hosted folder synchronization written in Go. A small central HTTP server holds
the authoritative copy of your files, and a background daemon on each computer keeps
one or more local folders mirrored with it — files **and** directories, including
empty ones.

Think of it as a minimal, self-hosted Dropbox for Linux: one server, many machines,
no third party.

## Highlights

- **Two-way sync** between every machine and the server, plus **push-only** and
  **pull-only** modes per folder.
- **Full directory mirroring.** Empty folders are propagated, and deleting a folder
  on one machine removes it (and its contents) on every other machine — not just the
  files inside it.
- **Three-way merge.** Each sync compares the local disk, the remote manifest, and
  the last-synced state, so it can tell a genuine deletion from a file that simply
  never arrived.
- **Integrity by SHA-256.** Hashes drive change detection and verify every transfer;
  the upload hash is computed while streaming, so large files are read only once.
- **Streaming transfers.** Uploads and downloads never load a whole file into memory.
- **Parallel per-file workers.** Small changes sync immediately even while a large
  upload is in flight.
- **Near-instant local changes.** A filesystem watcher triggers sync on change; a
  polling interval is the fallback for changes made on other machines.
- **Safe writes.** Atomic file and manifest writes, path-traversal protection
  (`..`, absolute paths, backslashes), and a visible `<filename>.downloading`
  placeholder that is cleaned up on completion, failure, or restart.
- **Bandwidth-friendly polling.** The manifest is fetched conditionally with an
  `ETag`; an unchanged server answers `304 Not Modified`.

> Not yet implemented: resumable chunked transfers (large files restart from the
> beginning if interrupted).

## Components

| Binary               | Role                                                                 |
| -------------------- | ------------------------------------------------------------------- |
| `syncdrive-server`   | Central store: holds files and the manifest, exposes the HTTP API.  |
| `syncdrive-daemon`   | Per-machine background service; watches folders and serves a local web dashboard. |

The daemon is the client. There is no separate command-line client binary — everything
is configured through the dashboard or its config file.

## How It Works

```
        ┌──────────────────────────────────────────────┐
        │              syncdrive-server                │
        │   files/  +  manifest.json  (files & dirs)   │
        └───────────────▲────────────────▲─────────────┘
                        │  HTTP + Bearer │
            ┌───────────┘                └─────────────┐
   ┌────────┴──────────┐                     ┌─────────┴────────┐
   │  syncdrive-daemon │                     │ syncdrive-daemon │
   │  watcher + workers│                     │ watcher + workers│
   │  ~/.local state   │                     │  ~/.local state  │
   └───────────────────┘                     └──────────────────┘
        machine A                                  machine B
```

On every sync the daemon builds a **plan** from three views of the tree — the local
disk, the server manifest, and `.syncdrive/state.json` (what was true at the last
sync) — and applies it: upload new/changed files, download remote changes, delete
what was removed, and create or remove directories so both sides converge. Empty
directories are tracked explicitly, which is what makes folder creation and folder
deletion mirror correctly.

## Quick Start (local dev)

A `Makefile` spins up a server and a daemon with two folders sharing one remote path,
so you can watch sync happen on a single machine:

```bash
make dev        # build + start server and daemon, print URLs
make dev-logs   # tail both logs
make dev-stop   # stop both
make dev-clean  # stop and remove all dev data/binaries
```

Defaults (override via `.env`, see `.env.example`):

- server → `http://localhost:3000` (token `dev-token`)
- dashboard → `http://127.0.0.1:3001`
- folders → `/tmp/syncdrive-folder-a` and `/tmp/syncdrive-folder-b`

Drop a file in folder A and it appears in folder B.

## Build

```bash
make build
# or directly:
go build ./cmd/syncdrive-server
go build ./cmd/syncdrive-daemon
```

## Run The Server

```bash
SYNC_DRIVE_TOKEN="change-this-token" \
  go run ./cmd/syncdrive-server -addr :8080 -data ./syncdrive-data
```

| Flag    | Default            | Meaning                                  |
| ------- | ------------------ | ---------------------------------------- |
| `-addr` | `:8080`            | listen address                           |
| `-data` | `./syncdrive-data` | where files and the manifest are stored  |
| `-token`| `$SYNC_DRIVE_TOKEN`| bearer token required on every request   |

For a production install on an Ubuntu VPS/EC2 (systemd, firewall, HTTPS via reverse
proxy), see **[README-SERVER.md](README-SERVER.md)**.

## Run The Client (daemon)

Install as a `systemd --user` service with a local dashboard:

```bash
chmod +x scripts/install-linux.sh scripts/uninstall-linux.sh
./scripts/install-linux.sh
```

Then open the dashboard and configure the server, token, and folders:

```text
http://127.0.0.1:57420
```

Use a custom dashboard port with `SYNCDRIVE_PORT=8888 ./scripts/install-linux.sh`.
The full client guide (configuration, testing, updating, uninstalling) is in
**[README-CLIENT.md](README-CLIENT.md)**.

Run it without installing a service:

```bash
go run ./cmd/syncdrive-daemon -config /tmp/syncdrive-config.json
```

| Flag      | Default                        | Meaning                                |
| --------- | ------------------------------ | -------------------------------------- |
| `-config` | `~/.config/syncdrive/config.json` | config file path                    |
| `-addr`   | `$SYNCDRIVE_ADMIN_ADDR` or `127.0.0.1:57420` | dashboard listen address |

### Config file

`~/.config/syncdrive/config.json`:

```json
{
  "server_url": "http://SERVER_IP:8080",
  "token": "your-token",
  "interval": "30s",
  "debounce": "800ms",
  "folders": [
    {
      "name": "My Files",
      "local_path": "/home/luiz/SyncDrive",
      "remote_path": "my-files",
      "mode": "two_way",
      "enabled": true
    }
  ]
}
```

- `interval` — how often to poll the server for changes made on other machines.
  Changing it in the dashboard takes effect immediately, no restart needed.
- `debounce` — how long to wait after a local change before syncing, to batch bursts.
- `remote_path` — the namespace on the server. Two machines using the same
  `remote_path` share the same files (stored under `syncdrive-data/files/<remote_path>`).

## Sync Modes

| Mode (`json`) | Behavior                                                      |
| ------------- | ------------------------------------------------------------- |
| `two_way`     | Upload local changes and download remote changes.             |
| `push`        | Upload local changes to the server; never overwrite local.    |
| `pull`        | Download server changes; never upload or delete local files.  |

## Conflict Policy

If the same file changed locally **and** remotely since the last sync, the newer
`ModTime` wins:

- local is newer → upload to the server;
- server is newer → download and overwrite locally;
- equal timestamps, different hashes → the server version wins so all machines converge.

For directories there is no content to conflict over: a folder removed on one side is
removed on the other, **unless** a peer added a new file inside it meanwhile — that
file wins and the folder is kept.

## HTTP API

All `/v1/*` endpoints require `Authorization: Bearer <token>`.

| Method & Path               | Purpose                                             |
| --------------------------- | --------------------------------------------------- |
| `GET /healthz`              | Liveness check (`ok`).                              |
| `GET /v1/manifest`          | Files + directories; honors `If-None-Match` (ETag). |
| `POST /v1/manifest/init`    | Create an empty manifest on a fresh server.         |
| `POST /v1/manifest/clear`   | Reset the manifest.                                 |
| `GET /v1/files/{path}`      | Download a file.                                    |
| `PUT /v1/files/{path}?mtime=…` | Upload a file (streamed, hashed).                |
| `DELETE /v1/files/{path}`   | Delete a file.                                      |
| `PUT /v1/dirs/{path}?mtime=…` | Create a directory (mirrors empty folders).       |
| `DELETE /v1/dirs/{path}`    | Delete a directory subtree.                         |

The daemon also exposes a local admin API behind the dashboard: `GET /api/config`,
`POST /api/config`, `POST /api/sync`, `GET /api/status`, `POST /api/push-all`.

## Project Layout

```
cmd/
  syncdrive-server/    server entrypoint
  syncdrive-daemon/    daemon + dashboard entrypoint
internal/
  server/              file store + HTTP handlers
  client/              sync engine: planner, one-shot Syncer, continuous FolderSyncer, watcher
  daemon/              manager, config, admin UI
  syncmodel/           shared manifest/metadata types
  syncpath/            path cleaning and traversal protection
  atomicfile/          atomic writes
scripts/               install/uninstall for client and server
```

## Testing

```bash
make test
# or, with the race detector:
go test -race ./...
```

## License

See the repository for license details.
