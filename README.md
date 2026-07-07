# simcap-telemetry

Companion system for a GSPro golf simulator: capture every shot
automatically, analyze it on a home server, and build confirmed rounds
ready to feed into [simhandicap-v2](../simhandicap-v2/).

Two Go binaries, one repo:

| Binary | Runs on | Job |
|---|---|---|
| `simcap-relay` | the Windows sim PC | transparent TCP proxy between the launch-monitor connector and GSPro Connect; captures shot telemetry and ships it over the LAN |
| `simcap-server` | the macOS box | receives telemetry over HTTP, persists to SQLite, serves the dashboard + round builder |

Plus `simcap-replay`, a dev harness that fakes any piece of the pipeline so
everything can be developed and tested without the simulator.

```
[LM connector] --TCP--> [simcap-relay :9210] --TCP--> [GSPro Connect 127.0.0.1:921]
                              |  transparent byte pump; parsing is out-of-band
                              v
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

## Build

```sh
make build     # all three binaries for this machine -> bin/
make release   # simcap-relay.exe (windows/amd64) + simcap-server (darwin/arm64)
make test
```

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
```

Then point the launch-monitor software (Uneekor connector) at
`127.0.0.1:9210` instead of GSPro. If the connector can't change ports, run
the relay on 921 and move GSPro's API port in GSPro's settings instead.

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
```

`-as-relay -file <spool-segment.jsonl>` replays a real captured session;
`-as-lm -file <capture>` replays raw wire JSON through the relay.

## Sim-day smoke checklist

1. Baseline: LM → GSPro direct, hit 3 shots (confirm normal before inserting us).
2. Repoint the connector at the relay; status page shows LM + GSPro green.
3. Hit 5 shots: they appear in GSPro normally **and** in the dashboard within ~2s; numbers match GSPro's display.
4. Change club in GSPro → status page shows the club; note whether hole changes emit 201s.
5. Kill the server mid-session → keep hitting → spool depth rises → restart server → drains, no gaps or dupes.
6. Restart GSPro mid-session → connector reconnects through the relay untouched.
7. Copy the session's spool `segment-*.jsonl` into `testdata/captures/` before leaving.
8. Play a few real holes; run the round builder the next day and note heuristic accuracy.

## Repo layout

```
cmd/{relay,server,replay}/     thin mains
internal/gspro/                Open Connect v1 types + resyncing stream decoder (+ test fakes)
internal/event/                versioned envelope shipped relay -> server
internal/relay/                proxy, tap, spool, shipper, status page
internal/server/               HTTP ingest, store (SQLite + migrations), dashboard, round builder
internal/replaytool/           the simcap-replay harness + synthetic data
testdata/captures/             real captured sessions (added after sim day)
```

Dependencies: `modernc.org/sqlite` (pure Go, no CGO), `oklog/ulid`,
`BurntSushi/toml`; vendored `htmx` + `uPlot`. Everything else is stdlib.

## Known limitations (v1)

- Dashboard and curation endpoints are unauthenticated — LAN-only by
  assumption; don't port-forward the server.
- No log rotation on the relay's optional log file.
- Round export to simhandicap-v2 is designed for but not yet built
  (needs the differential math from `src/lib/handicap.ts` and a Supabase
  insert path).
