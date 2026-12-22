# FTP Search Engine — Operations Guide

Complete guide to running, operating and extending the FTP search engine.
For a quick start see the [README](../README.md); for the state of the code see
the [audit report](../REPORT.md).

---

## 1. What it does

The engine turns a block of IP addresses into a searchable index of file
metadata:

```
discover <CIDR>            crawl                       serve
      │                      │                           │
      ▼                      ▼                           ▼
  servers table ──► FTP walk ──► files table ──► GET /search
                    (BFS)         (tsvector + trigram)
```

* **Discovery** finds hosts on TCP/21 that accept an anonymous login.
* **Crawler** walks each server's directory tree and records file metadata.
* **Indexer** answers text/substring queries straight out of PostgreSQL.
* **Scheduler** re-crawls servers on a timer so the index stays fresh.

There is no Elasticsearch, no Redis and no message queue: PostgreSQL is the
registry, the queue and the index.

---

## 2. Requirements

| Component | Version | Notes |
|---|---|---|
| Go | 1.25+ (module targets 1.25) | Only needed to build from source |
| PostgreSQL | 14+ | `pg_trgm` extension required (created automatically by the app if the DB user may create extensions) |
| Docker | optional | `docker compose up --build` is the fastest path |
| Network | outbound TCP/21 | Only for `discover` and crawling |

Disk: expect roughly 200–400 bytes per indexed file plus PostgreSQL index
overhead. One million files is roughly 1 GB of `files` plus GIN indexes.

---

## 3. Installation

### 3.1 Docker Compose (recommended)

```bash
cp .env.example .env
docker compose up --build -d
docker compose logs -f app
```

`docker-compose.yml` starts `postgres:16-alpine` with a health check and the
app image, which waits for the database before starting. The app image is a
two-stage build (`golang:1.22-alpine` → `alpine:3.20`, non-root user, static
binary).

### 3.2 Local build

```bash
cp .env.example .env      # then fix DB_DSN
make build                # -> bin/ftp-search
./bin/ftp-search serve
```

### 3.3 Database

The schema is embedded in the binary (`internal/db/schema.sql`) and applied
idempotently at every start, so there is no separate migration step. It
creates:

* `servers` — one row per known host: `host`, `port`, `status`, `file_count`,
  `last_seen_at`, `last_crawled_at`, `error`. Unique on `(host, port)`.
* `files` — one row per file/directory: `filename`, `full_path`, `size`,
  `modified_at`, `is_dir`, `extension`, and a generated `search_vector`.
  Unique on `(server_id, full_path)`, cascade delete with the server.

Indexes: GIN on `search_vector`, GIN trigram on `filename` and `full_path`,
btree on `server_id` and `modified_at`.

---

## 4. Configuration

Everything is read from the environment at start-up. Invalid values (a
non-numeric `CRAWLER_WORKERS`, an unparsable duration) fall back to the
default instead of crashing the process.

### 4.1 Core

| Variable | Default | Notes |
|---|---|---|
| `DB_DSN` | `postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable` | Required in practice; must point at a database with `pg_trgm` |
| `HTTP_ADDR` | `:8080` | API bind address |

### 4.2 Discovery

| Variable | Default | Notes |
|---|---|---|
| `DISCOVERY_WORKERS` | `50` | Parallel probes. Lower it on a metered link. |
| `DISCOVERY_TIMEOUT` | `5s` | TCP dial timeout per host |
| `FTP_USER` | `anonymous` | Login used by discovery and crawling |
| `FTP_PASSWORD` | `anonymous@` | |

### 4.3 Crawler politeness

| Variable | Default | Notes |
|---|---|---|
| `CRAWLER_WORKERS` | `5` | Servers crawled in parallel (global FTP sessions) |
| `RATE_LIMIT_RPS` | `1` | Listings per second per server. **Keep ≤ 2.** |
| `RATE_BURST` | `2` | Token bucket burst per server |
| `CRAWL_MAX_DEPTH` | `12` | Directory depth limit |
| `CRAWL_MAX_FILES` | `200000` | Files per server per crawl |
| `FTP_TIMEOUT` | `15s` | FTP dial and I/O timeout |
| `CRAWL_RETRY_MAX` | `3` | Retries per failed dial/list operation |
| `CRAWL_RETRY_BACKOFF` | `2s` | Base backoff, exponential with ±25% jitter |
| `CRAWL_EXCLUDE_DIRS` | `.snapshot,.zfs` | Comma-separated directory names that are never descended into (matched case-insensitively on the base name) |

### 4.4 Scheduler

| Variable | Default | Notes |
|---|---|---|
| `CRAWL_INTERVAL` | `24h` | A server is re-crawled when `last_crawled_at` is older than this |

### 4.5 Tuning recipes

* **Gentler**: `RATE_LIMIT_RPS=0.5 CRAWLER_WORKERS=2`.
* **Fresher index**: `CRAWL_INTERVAL=6h` (cost: more traffic to other people's servers).
* **Big servers**: raise `CRAWL_MAX_FILES` and `CRAWL_MAX_DEPTH` together; a
  200k-file crawl at 1 listing/sec takes hours.
* **Fast search**: keep `pg_trgm` indexes, do not drop them; the `ILIKE`
  fallback degrades to a sequential scan without them.

---

## 5. Running

### 5.1 Modes

```bash
ftp-search serve                     # API + scheduler (default)
ftp-search discover 203.0.113.0/24   # scan once, exit
ftp-search crawl-once                # crawl every due server once, exit
```

`serve` runs the scheduler in a goroutine and the HTTP server in the
foreground; `SIGINT`/`SIGTERM` triggers a graceful shutdown (10 s) and cancels
in-flight work.

### 5.2 Feeding the engine

`serve` never discovers hosts — the `servers` table starts empty. Either run
discovery manually:

```bash
docker compose exec app ftp-search discover 203.0.113.0/24
```

or drive it from cron:

```cron
0 3 * * * cd /opt/ftp-search && ./bin/ftp-search discover 203.0.113.0/24 >> /var/log/ftp-discover.log 2>&1
```

Prefixes larger than /16 are rejected on purpose: iterate /16s or /24s
instead.

### 5.3 Logs

Structured JSON on stdout (`log/slog`):

```json
{"time":"2024-05-01T10:00:00Z","level":"INFO","msg":"crawling server","server_id":42,"host":"203.0.113.10"}
{"time":"2024-05-01T10:00:12Z","level":"WARN","msg":"list failed, skipping dir","server":"203.0.113.10","path":"/pub"}
```

Useful messages: `crawling server`, `crawl done`, `pruned vanished files`,
`list failed, skipping dir`, `anonymous FTP found`, `scheduler pass starting`.

---

## 6. The pipeline in detail

### 6.1 Discovery (`internal/discovery`)

1. `ExpandCIDR` expands the range, refusing prefixes larger than /16 and
   skipping network/broadcast addresses for IPv4.
2. A bounded worker pool probes each host: TCP connect first (cheap), then
   FTP dial and anonymous login.
3. Successful hosts are upserted into `servers` (`status='online'`,
   `last_seen_at=now()`). Repeated scans update the same row.

### 6.2 Crawling (`internal/crawler`)

Per server: one FTP connection, one token-bucket limiter, and a **sequential**
BFS over directories. Concurrency happens across servers, never inside one
host.

Listing strategy per directory:

1. `List()` — issues `MLSD` when the server advertises it, otherwise `LIST`.
2. If the listing **failed or came back empty**, fall back to `NameList()`
   (NLST). The FTP library silently drops listing lines it cannot parse, so an
   empty typed listing may mean "format I do not understand" rather than
   "empty directory" — the fallback prevents losing whole subtrees.
3. NLST entries carry no size and no directory flag; they are indexed as
   files with size 0 and their subtrees are not descended into.

Guards: depth cap, file cap, excluded directory names, a visited-set against
loops, retries with exponential backoff and jitter. A failed directory is
logged and skipped — siblings keep crawling. Writes are batched (500 rows per
transaction, one pipelined round trip).

After a successful crawl, index rows for files that vanished from the server
are deleted. This is skipped when any directory listing failed, because an
unreadable subtree would otherwise look like "deleted".

### 6.3 Indexing and search (`internal/indexer`)

`search_vector` is a generated `tsvector` over `filename || full_path`
(English text search configuration) with a GIN index. Queries are:

```sql
WHERE (f.search_vector @@ plainto_tsquery('english', $1)
    OR f.filename  ILIKE '%' || $1 || '%'
    OR f.full_path ILIKE '%' || $1 || '%')
ORDER BY ts_rank(...) DESC, f.size DESC
```

The trigram indexes make the `ILIKE` branches cheap, which is what catches
partial names like `ubuntu-22` that stemming would drop.

### 6.4 Server status values

| Status | Meaning |
|---|---|
| `pending` | Known but never crawled |
| `online` | Last crawl succeeded |
| `crawl_error` | Last crawl failed (see the `error` column); retried after `CRAWL_INTERVAL` |
| `offline` | **Blocklisted.** Never crawled again, skipped by `crawl-once`. |

Blocklisting is a manual operation:

```sql
UPDATE servers SET status='offline' WHERE host='203.0.113.10';
```

---

## 7. API reference

### `GET /search`

| Parameter | Type | Default | Rules |
|---|---|---|---|
| `q` | string | — | Required. Missing → `400 {"error":"missing required query param 'q'"}` |
| `page` | int | `1` | `< 1` → 1, `> 1000` → 1000 (the response echoes the effective page) |
| `size` | int | `20` | Outside 1..100 → 20 |
| `dirs` | bool | `false` | `true` or `1` includes directories |

Response:

```json
{
  "query": "ubuntu",
  "page": 1, "size": 20, "total": 123,
  "results": [
    {
      "filename": "ubuntu-22.04.iso",
      "path": "/pub/ubuntu-22.04.iso",
      "server": "203.0.113.10",
      "size": 3650722201,
      "modified": "2023-01-02T10:30:45Z",
      "ftp_url": "ftp://203.0.113.10/pub/ubuntu-22.04.iso"
    }
  ]
}
```

### `GET /health`
`200 {"status":"ok"}`.

### `GET /stats`
`200 {"servers":123,"files":456789}` — servers known, non-directory files indexed.

---

## 8. Operations

### 8.1 Monitoring

| Signal | Where |
|---|---|
| Servers / files indexed | `GET /stats` |
| Crawl progress | log lines `crawling server` / `crawl done` |
| Failed servers | `SELECT host, error FROM servers WHERE status='crawl_error'` |
| Index freshness | `SELECT max(last_crawled_at) FROM servers WHERE status <> 'offline'` |
| Index size | `SELECT pg_size_pretty(pg_total_relation_size('files'))` |

### 8.2 Backups

```bash
pg_dump "$DB_DSN" -Fc -f ftpsearch.dump
pg_restore -d "$DB_DSN" ftpsearch.dump
```

The index can always be rebuilt from the FTP servers themselves; the database
is a cache of remote state, not a source of truth.

### 8.3 Scaling

* One `serve` replica is enough: the scheduler's work is claimed from
  `last_crawled_at`, so several replicas would crawl the same servers.
  To run more than one replica, give each a different `CRAWL_INTERVAL` and
  accept the overlap, or shard by hand.
* The API is stateless — scale it horizontally behind a load balancer.
* Above ~10k servers or ~50M files, replace the PostgreSQL read path with
  Elasticsearch behind the `indexer.Search` interface; nothing else has to
  change.

### 8.4 Safety rails

* `RATE_LIMIT_RPS ≤ 2` per server, `CRAWLER_WORKERS ≤ 5`.
* `CRAWL_MAX_DEPTH` / `CRAWL_MAX_FILES` bound the work per server.
* `CRAWL_EXCLUDE_DIRS` skips known-problematic trees (snapshots, ZFS
  snapshots, recursive mounts).
* Blocklist offenders with `UPDATE servers SET status='offline'`.

---

## 9. Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| `db connect: ...` at start-up | Wrong `DB_DSN`, database down | Check the DSN and `docker compose ps db` |
| `migrate: ... pg_trgm` | The database user may not create extensions | `CREATE EXTENSION pg_trgm;` as a superuser, or grant the right |
| `/search` always returns `total: 0` | Nothing crawled yet | Run `discover`, then `crawl-once`; check `GET /stats` |
| A directory subtree is missing from results | The server's listing format is unusual; the crawler fell back to NLST (names only, no recursion) | The file names are indexed with size 0; check the server manually |
| Servers are `crawl_error` | Dial/login failed, or the host is gone | Inspect `servers.error`; blocklist with `status='offline'` |
| Crawl is very slow | Rate limiting plus deep trees | Lower `CRAWL_MAX_DEPTH`, raise `CRAWL_MAX_FILES` only if needed |
| `conn busy` from the database | Two crawlers writing the same server concurrently | Do not run `crawl-once` and `serve` at the same time |
| Index contains files that no longer exist | Crawls that fail to list a directory keep the old rows | The next fully successful crawl prunes them |

---

## 10. Testing

```bash
make test                       # everything; DB-backed tests skip without a database
make test-integration           # forces TEST_DATABASE_URL to be set
```

The suite has two halves:

* **Unit tests** — pure functions (CIDR expansion, listing fallbacks, backoff
  jitter, configuration defaults, pagination clamping).
* **Integration tests** — real PostgreSQL. They create a private schema per
  test process (`search_path`), apply the real schema and drop it afterwards,
  so packages can run in parallel without interfering.

```bash
# a throwaway database for the tests
docker run -d --name ftpsearch-test -e POSTGRES_PASSWORD=ftp \
  -e POSTGRES_USER=ftp -e POSTGRES_DB=ftpsearch -p 5432:5432 postgres:16-alpine
export TEST_DATABASE_URL='postgres://ftp:ftp@127.0.0.1:5432/ftpsearch?sslmode=disable'
make test
```

The crawler tests talk to an **in-process fake FTP server**
(`internal/crawler/fakeserver_test.go`) that speaks enough of the protocol to
drive the real FTP client, so no outbound traffic is required.

---

## 11. Extending

* **Other ports** — `discovery` hardcodes TCP/21. Add a port column and a
  `--port` flag; the crawler already takes `host, port`.
* **Authenticated servers** — `FTP_USER`/`FTP_PASSWORD` are global today;
  per-server credentials need a `servers.username`/`servers.password`
  column (store them encrypted).
* **Elasticsearch** — implement `Search`/`Stats` against ES and swap the
  `indexer.Indexer` in `cmd/ftp-search/main.go`; the API layer stays.
* **Web UI** — the search API returns everything a browser needs;
  `GET /stats` is enough for a dashboard.
* **Metrics** — the JSON logs are structured; pipe them into Prometheus or
  your log pipeline.

---

## 12. Legal and ethical use

This tool scans and indexes other people's servers. Before running it:

* Only scan ranges you own or have explicit permission to test.
* Honour opt-outs: if a server asks you to stop, blocklist it
  (`status='offline'`) and delete its rows.
* Keep `RATE_LIMIT_RPS ≤ 2`; a crawler that looks like a DoS gets the whole
  address range blocked.
* FTP is an unencrypted protocol: credentials travel in clear text. Do not
  point the crawler at servers that need real credentials over the open
  internet.
* Published search results expose file names and paths from third-party
  servers. Check the legal situation in your jurisdiction before exposing
  the API publicly.
