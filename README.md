# Rectifierr

Rectifierr keeps a Sonarr/Radarr library tidy by fixing two common issues automatically:

- **Series type sync (Sonarr):** toggles a series between `anime` and `standard` based on its airing dates.
- **Audio track defaults (Sonarr + Radarr):** scans MKV files and marks the preferred-language audio track (Japanese by default) as the default track, editing only the container header with `mkvtoolnix` — no remuxing.

It runs as a long-lived background service with a small embedded web UI for logs and settings, and accepts Sonarr/Radarr webhooks so new imports are handled as they arrive.

## Features

- **Scheduled series-type scan** via cron (configurable, default daily at 06:00).
- **Webhook listener** for Sonarr and Radarr `SeriesAdd`, `MovieAdded`, `Download`, `Rename`, and `Test` events.
- **Full and quick MKV audio scans**, with optional one-click scans from the UI.
- **Persistent scan state** (bbolt) so unchanged files are skipped; changed settings trigger a re-check.
- **Path mapping** between Sonarr/Radarr and local storage, plus a direct-path mode for single-machine setups.
- **Server-side log folding**, live log filtering, and on-disk log rotation.
- **Desktop mode:** opening the app starts its UI in a browser/app window and detects an already-running instance.
- **Version reporting:** the release version (currently `0.2.1`) appears in the UI header and startup log, and is overridable at build time.
- **Docker image** with `mkvtoolnix` included.

## Requirements

- Go 1.25+ to build from source.
- [MKVToolNix](https://mkvtoolnix.download/) (`mkvmerge` and `mkvpropedit`) for audio scans.
- A running Sonarr instance; Radarr is optional.
- Access to the media files on the machine running Rectifierr (directly or via mounted volumes).

## Quick start

Build and run locally:

```sh
make build        # builds ./rectifierr
./rectifierr
```

Or build both release binaries (Linux and Windows):

```sh
make all          # writes to builds/
```

Open the UI at <http://localhost:8080> (unless you changed `port` or set `PORT`).

On first start, a default `rectifierr.conf` is created, then you can enter your Sonarr/Radarr URLs, API keys, path mappings, and preferences in **Settings**. The UI opens automatically for desktop runs; set `DESKTOP_OPEN=0` for headless operation.

### Docker

```sh
docker build -t rectifierr .
docker run -d \
  --name rectifierr \
  -p 8080:8080 \
  -v rectifierr-data:/data \
  -v /path/to/media:/media \
  -e DESKTOP_OPEN=false \
  -e ALLOW_SHUTDOWN=false \
  rectifierr
```

The image keeps configuration, scan state, and logs in `/data`. Mount your media read-write because `mkvpropedit` edits files in place.

Use `PORT` to override the persisted web port for a container. The `ALLOW_SHUTDOWN` environment variable only seeds the initial config; the Docker image defaults it to `false` so containers don't expose a shutdown button.

## Configuration

Most settings live in `rectifierr.conf` (JSON) under the user config directory and can be edited in the web UI. `CONFIG_PATH` overrides that directory, and `LOG_FILE` overrides the log file path.

| Environment variable | Purpose | Default |
| --- | --- | --- |
| `PORT` | Override the web server port (takes effect at startup; overrides the saved `port` setting) | saved `port` or `8080` |
| `CONFIG_PATH` | Directory for `rectifierr.conf` and `scanstate.db` | OS config dir + `rectifierr` |
| `LOG_FILE` | Path to the log file | per-OS state/log directory |
| `DESKTOP_OPEN` | Open the web UI in a browser on startup (`0`/`false` disables) | enabled |
| `ALLOW_SHUTDOWN` | Seed default for the UI shutdown button | `true` |

Key settings in the UI include:

- Sonarr and optional Radarr URL/API key.
- Sonarr target quality profile and cron schedule.
- `nextAiringDays` / `lastAiredDays` thresholds for series-type transitions.
- Preferred audio languages (comma-separated tags, defaulting to Japanese).
- Sonarr/Radarr path mappings or direct-path mode when the app sees the same filesystem as those services.
- MKVToolNix folder (portable installs) and log size cap.

### How path resolution works

Sonarr and Radarr report paths from their own filesystems. Configure per-service mappings such as `/tv` → `/media/tv`, or enable **same-machine/direct paths** to use the reported paths verbatim. Unmapped paths pass through unchanged. Comparison ignores slash style, and the longest matching prefix wins.

### How audio-track selection works

For an MKV with multiple audio tracks, Rectifierr finds the first track matching any configured preferred language. If it is not already the only default track, it calls `mkvpropedit` once to set `flag-default=1` on that track and clear it from the others. Files are only modified when needed.

## HTTP API

The web UI talks to these local endpoints:

- `GET /` — web UI
- `POST /webhook` — Sonarr/Radarr webhook receiver
- `GET /api/logs?after=<seq>&category=&tag=`
- `GET /api/scan-errors`
- `POST /api/job` — run the series-type scan
- `POST /api/scan-files` — full MKV audio scan
- `POST /api/scan-changed` — quick scan of changed files
- `GET|POST /api/settings`, `POST /api/settings/apply`
- `GET /api/sonarr-roots`, `GET /api/radarr-roots`
- `GET /api/sonarr-webhooks`, `GET /api/radarr-webhooks`
- `GET /api/local-dirs?path=`
- `GET /api/mkv-tools?dir=`
- `POST /api/shutdown`

## Development

```sh
make check        # go vet + go test
make test
make vet
make build
make linux
make windows
make windows-console
make clean
```

Override the embedded version for release builds with `make VERSION=0.2.1` (or `docker build --build-arg VERSION=0.2.1 .`).

Repository layout:

```text
cmd/rectifierr/      slim binary entry point
internal/app/        application implementation and embedded web UI
packaging/           desktop launcher and systemd user unit
.github/workflows/   CI (vet, tests, cross-builds)
Dockerfile           container build
Makefile             local build and check targets
```

No external database server is required: scan state is stored in an embedded bbolt database next to the config file.

## Packaging

- `packaging/rectifierr.desktop` — desktop launcher for `/usr/local/bin/rectifierr`.
- `packaging/rectifierr.service` — headless systemd user service; install to `~/.config/systemd/user/`.

## License

MIT — see [LICENSE](LICENSE).
