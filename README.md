# simcap-telemetry

Companion system for a GSPro golf simulator: capture every shot
automatically, analyze it on a home server, and build confirmed rounds
ready to feed into [simhandicap-v2](../simhandicap-v2/).

Two Go binaries, one repo:

| Binary | Runs on | Job |
|---|---|---|
| `simcap-relay` | the Windows sim PC | captures shot telemetry via two sources — a transparent TCP proxy on the GSPro Open Connect port (Uneekor) and a GSPro-log tail (Bushnell Launch Pro) — and ships it over the LAN |
| `simcap-server` | the macOS box | receives telemetry over HTTP, persists to SQLite, serves the dashboard + round builder |

Plus `simcap-replay`, a dev harness that fakes any piece of the pipeline so
everything can be developed and tested without the simulator.

```
source 1 — Open Connect proxy (Uneekor):
  [LM connector] --TCP--> [simcap-relay :9210] --TCP--> [GSPro Connect 127.0.0.1:921]
                                |  transparent byte pump; parsing is out-of-band
source 2 — log tail (Bushnell Launch Pro / native connections):
  [GSPro Connect log file] --tail--> [simcap-relay]
                                |
                                v  cross-source dedupe
                       [disk spool (JSONL)]
                                |  HTTP batches, Bearer key, at-least-once
                                v
                    [simcap-server :8710] -> SQLite -> dashboard
```

## Design principles

- **The relay never breaks gameplay.** The proxy path is a plain byte pump;
  parsing, spooling, and shipping happen out of band and their failures are
  logged, never fatal. Malformed JSON passes through untouched.
- **The server never loses a shot.** Every event is stored verbatim in an
  immutable `events` table (raw wire JSON included); typed tables are
  projections that could be rebuilt. Client-side ULIDs + `INSERT OR IGNORE`
  make delivery idempotent, so the relay retries freely.
- **Rounds are assisted, not automatic.** GSPro Open Connect v1 carries no
  hole/score/course data, and putts never reach the launch monitor. So the
  round builder pre-splits a session into holes from heuristics (putter 201
  events, club patterns, time gaps) and you confirm boundaries + scores.
- **simhandicap-v2 export is designed in.** The `rounds` table is a field-
  for-field superset of simhandicap-v2's `rounds` row (course slug, tee,
  rating/slope, putting/pin/wind/mulligan enums), so the future exporter is
  a serializer, not a migration.

## Launch monitors

The two LMs in play reach GSPro in fundamentally different ways, so the
relay captures them differently. Every captured event records which source
saw it (`source: proxy | gspro_log` on the envelope and in the DB).

### Uneekor QED / Eye XO — Open Connect proxy

The Uneekor connector is a separate app that dials GSPro's Open Connect
API (TCP 921). Point it at the relay instead (`127.0.0.1:9210`) and the
relay forwards every byte untouched while capturing shots out-of-band.
This is the richest path: full ball + club data, heartbeats, and Code-201
player context, all verbatim off the wire.

### Bushnell Launch Pro — GSPro log tail

The Launch Pro (a rebadged Foresight GC3) has **no repointable connector**:
GSPro's own *GSPro Connect* app auto-discovers the device over USB/WiFi and
talks Foresight's proprietary protocol directly. Nothing ever crosses the
Open Connect port, so the proxy can't see these shots. (Community Open
Connect bridges for the BLP, e.g. Game Changer, were shut off in Oct 2023;
the native path is the only supported one.)

Instead, the relay **tails the GSPro Connect log file**, which records shot
data for every connected LM. Set `gspro_log` in the relay config (or
`-gspro-log`, or `SIMCAP_GSPRO_LOG`) to the log path. This is purely
passive — reading a log file cannot affect gameplay by construction.

What to know about this path:

- **Requirements on the Bushnell side:** GSPro connectivity needs a paid
  Gold subscription on the device (trials don't count) plus the GSPro
  license. Connect via USB for reliability, or same-WiFi-network.
- **Data differences:** the BLP always sends ball data; club data (path,
  face) requires club markers + the club-data unlock. Columns are nullable,
  the dashboard degrades gracefully.
- **Safe to leave on year-round:** when both sources are configured, the
  relay fingerprints each shot's ball data and drops the second sighting
  (an Open Connect shot also appears in the GSPro Connect log). The status
  page counts `dupes dropped` so you can see it working.
- **Which file to tail:** GSPro Connect's live debug log is
  **`ConnectDebug.txt`** — point `gspro_log` at that. The dated siblings
  (`ConnectDebug.txt.<date>`) next to it are rotated archives; don't point
  at those. Rotation just truncates/replaces the live file, which the
  tailer follows automatically. If `ConnectDebug.txt` turns out not to
  carry per-shot ball data, the fallback candidate is GSPro's main log,
  `%USERPROFILE%\AppData\LocalLow\GSPro\GSPro\output_log.txt` (wiped every
  restart — also handled).
- **Format (verified against a real BLP log, 2026-07-09):** GSPro
  Connect's `ForesightForm` logs each shot as a bracketed float array —
  `[BallSpeed, VLA, HLA, SideSpin, TotalSpin, BackSpin, SpinAxis, Carry]`
  — which the extractor parses directly (the spin triple self-validates:
  `Total² = Back² + Side²`, `SpinAxis = atan2(Side, Back)`). Embedded
  Open Connect JSON is also recognized, so logs from proxy-connected LMs
  capture too. Carry has been 0.0 in every sample, and no club data or
  201-style player info appears in the log — round-builder putter hints
  don't exist on Bushnell sessions, so expect to adjust hole boundaries
  by time gaps alone.

## Build

```sh
make build     # all three binaries for this machine -> bin/
make release   # simcap-relay.exe (windows/amd64) + simcap-server (darwin/arm64)
make snapshot  # goreleaser dry run: every platform into dist/, nothing published
make test
```

## Releases

Pushing a `v*` tag publishes a GitHub Release with archives for every
platform (goreleaser via GitHub Actions; tests gate the build):

```sh
git tag v0.1.0
git push origin v0.1.0
```

Each release carries one archive per OS/arch containing all three
binaries — grab the `windows_amd64` zip on the sim PC (run
`simcap-relay.exe`) and the `darwin_arm64` tarball on the Mac (run
`simcap-server`), plus a checksums file.

## Deploy

**Server (macOS):**

```sh
./simcap-server                # data in ~/Library/Application Support/simcap-telemetry
```

On first run it generates an API key, stores it in the data dir, and prints
it. Dashboard: `http://<mac-ip>:8710`.

**Relay (Windows sim PC):** put `simcap-relay.exe` in a folder with a
`config.toml` next to it:

```toml
listen_addr = ":9210"            # point the LM connector here
gspro_addr  = "127.0.0.1:921"    # real GSPro Connect
server_url  = "http://<mac-ip>:8710"
api_key     = "<key printed by the server>"
# Bushnell Launch Pro / native connections (see "Launch monitors"):
# the LIVE GSPro Connect log — not the dated ConnectDebug.txt.<date> archives
gspro_log   = 'C:\<GSPro Connect folder>\ConnectDebug.txt'
```

Then point the launch-monitor software (Uneekor connector) at
`127.0.0.1:9210` instead of GSPro. If the connector can't change ports, run
the relay on 921 and move GSPro's API port in GSPro's settings instead.
For the Bushnell there's nothing to repoint — connect it in GSPro as usual
and the `gspro_log` tail does the capturing.

Relay status page (glanceable from the bay): `http://127.0.0.1:9211`.
If the server is down, shots spool to disk and drain automatically when it
comes back — the status page shows the backlog.

## Develop without a simulator

### Docker Compose (one command)

```sh
docker compose up --build       # full pipeline: lm -> relay -> fake gspro, relay -> server
```

- Dashboard: <http://localhost:8710> · relay status page: <http://localhost:9211>
- The `lm` service hits a burst of synthetic shots every ~30s forever; tune
  with `LM_SHOTS`, `LM_INTERVAL`, `LM_PAUSE` (env or `.env`).
- Seed 6 historical rounds for the sessions/clubs/trends pages:
  `docker compose run --rm seed`
- Exercise the Bushnell/log-tail path (a generator plays GSPro appending
  shot lines to the log the relay tails):
  `docker compose --profile bushnell up bushnell`
- Simulate a server outage: `docker compose stop server` → watch the spool
  grow on the status page → `docker compose start server` → it drains.
- All services share one image (see `Dockerfile`); the dev API key defaults
  to `local-dev-key` (`SIMCAP_API_KEY` overrides). `docker compose down -v`
  wipes the data volumes for a fresh start.

### Bare binaries

```sh
# full local pipeline
./bin/simcap-server -listen 127.0.0.1:8710 -data-dir ./tmp-data &   # prints API key
./bin/simcap-replay -as-gspro -listen 127.0.0.1:9921 &
./bin/simcap-relay -listen :9210 -gspro 127.0.0.1:9921 \
    -server http://127.0.0.1:8710 -api-key $KEY -spool ./tmp-spool &
./bin/simcap-replay -as-lm -to 127.0.0.1:9210 -shots 10

# or skip the relay and seed the dashboard directly
./bin/simcap-replay -as-relay -to http://127.0.0.1:8710 -api-key $KEY -rounds 6

# Bushnell/log-tail path: start the relay with -gspro-log ./tmp-gspro.log,
# then play GSPro writing shot lines into it
./bin/simcap-replay -as-gclog -file ./tmp-gspro.log -shots 5
```

`-as-relay -file <spool-segment.jsonl>` replays a real captured session;
`-as-lm -file <capture>` replays raw wire JSON through the relay.

## Sim-day smoke checklist

**Uneekor (proxy path):**

1. Baseline: LM → GSPro direct, hit 3 shots (confirm normal before inserting us).
2. Repoint the connector at the relay; status page shows LM + GSPro green.
3. Hit 5 shots: they appear in GSPro normally **and** in the dashboard within ~2s; numbers match GSPro's display.
4. Change club in GSPro → status page shows the club; note whether hole changes emit 201s.
5. Kill the server mid-session → keep hitting → spool depth rises → restart server → drains, no gaps or dupes.
6. Restart GSPro mid-session → connector reconnects through the relay untouched.
7. Copy the session's spool `segment-*.jsonl` into `testdata/captures/` before leaving.
8. Play a few real holes; run the round builder the next day and note heuristic accuracy.

**Bushnell Launch Pro (log-tail path):**

1. Connect the BLP in GSPro Connect as usual (USB preferred) and hit 3 shots — confirm gameplay first, the relay isn't in this path at all.
2. Set `gspro_log` to the live `ConnectDebug.txt` (not a dated archive), restart the relay; status page shows "GSPro log tail: tailing".
3. Hit 5 shots → they appear in the dashboard; numbers match GSPro's display. If nothing captures, the log format needs adapting: copy `ConnectDebug.txt` into `testdata/captures/` (this is the expected first-day outcome to plan for).
4. Note what the log records for club changes (does the BLP produce 201-style player info?) — round-builder heuristics depend on it.
5. Restart GSPro mid-session → the tailer notices the truncated/replaced log and keeps capturing.
6. If the Uneekor also gets used that day: hit shots on it while `gspro_log` is on and confirm the status page's `dupes dropped` climbs instead of the dashboard double-counting.

## Repo layout

```
cmd/{relay,server,replay}/     thin mains
internal/gspro/                Open Connect v1 types + resyncing stream decoder (+ test fakes)
internal/event/                versioned envelope shipped relay -> server
internal/relay/                proxy, tap, gclog (GSPro log tail), dedupe, spool, shipper, status page
internal/server/               HTTP ingest, store (SQLite + migrations), dashboard, round builder
internal/replaytool/           the simcap-replay harness + synthetic data
testdata/captures/             real captured sessions (added after sim day)
```

Dependencies: `modernc.org/sqlite` (pure Go, no CGO), `oklog/ulid`,
`BurntSushi/toml`; vendored `htmx` + `uPlot`. Everything else is stdlib.

## Known limitations (v1)

- Dashboard and curation endpoints are unauthenticated — LAN-only by
  assumption; don't port-forward the server.
- Log-tail (Bushnell) shots carry ball data only: the ConnectDebug.txt
  format has no club data, no carry distance, and no 201-style player
  info, so club assignment is manual curation and round-builder hole
  splits rely on time gaps alone for those sessions.
- No log rotation on the relay's optional log file.
- Round export to simhandicap-v2 is designed for but not yet built
  (needs the differential math from `src/lib/handicap.ts` and a Supabase
  insert path).
