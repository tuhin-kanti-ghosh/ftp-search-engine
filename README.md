# FTP Search Engine (Go)

Discover publicly accessible FTP servers, crawl their trees politely, index
file metadata in PostgreSQL FTS, and serve `GET /search`.

- **Full guide:** [docs/GUIDE.md](docs/GUIDE.md) — install, operations, tuning, troubleshooting
- **Audit & fix report:** [REPORT.md](REPORT.md) — findings, fixes, test evidence

## Quickstart

```bash
cp .env.example .env
docker compose up --build
# API: http://localhost:8080/search?q=ubuntu&page=1&size=20
# Health: http://localhost:8080/health  Stats: http://localhost:8080/stats
```

`serve` does **not** discover hosts. Feed it some first:

```bash
docker compose exec app ftp-search discover 203.0.113.0/24   # a range you own
curl 'localhost:8080/search?q=ubuntu'
```

Local dev (needs Postgres 14+ with `pg_trgm`):

```bash
export DB_DSN=postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable
go run ./cmd/ftp-search discover 192.0.2.0/24   # scan a range you own/have permission for
go run ./cmd/ftp-search crawl-once              # crawl all known servers once
go run ./cmd/ftp-search serve                   # API + periodic re-crawl
```

## Commands

| Command | Behaviour |
|---|---|
| `ftp-search serve` | HTTP API + scheduler. Default when no argument is given. |
| `ftp-search discover <CIDR>` | One-shot scan of a range for anonymous FTP, then exit. Refuses prefixes larger than /16. |
| `ftp-search crawl-once` | Crawls every non-blocked known server once, then exit. Good for cron. |

## API

`GET /search?q=<query>&page=1&size=20[&dirs=true]`

```json
{
  "query": "ubuntu",
  "page": 1, "size": 20, "total": 123,
  "results": [{
    "filename": "ubuntu-22.04.iso",
    "path": "/pub/ubuntu-22.04.iso",
    "server": "203.0.113.10",
    "size": 3650722201,
    "modified": "2023-01-02T10:30:45Z",
    "ftp_url": "ftp://203.0.113.10/pub/ubuntu-22.04.iso"
  }]
}
```

| Parameter | Rules |
|---|---|
| `q` | Required. Empty → `400`. |
| `page` | ≥ 1, capped at 1000 (values above are clamped; the response echoes the page used). |
| `size` | 1..100; anything else falls back to 20. |
| `dirs` | `true`/`1` includes directory entries in the results. |

Other endpoints: `GET /health`, `GET /stats` (`{"servers":N,"files":N}`).

## Design notes

- **Politeness:** 1 listing/sec/server default (`RATE_LIMIT_RPS`), sequential BFS per host, global cap `CRAWLER_WORKERS=5`, depth/file caps, `CRAWL_EXCLUDE_DIRS`, exponential-backoff retries with jitter.
- **Listings:** `List()` (MLSD when advertised, else LIST) → `NameList()` fallback. The FTP library silently drops listing lines it cannot parse, so an *empty* typed listing also triggers the NLST fallback instead of being recorded as an empty directory.
- **Index:** Postgres `tsvector GENERATED ALWAYS` + GIN, plus `pg_trgm` for substring queries. No Elasticsearch to operate. Queries combine `@@ plainto_tsquery` with `ILIKE` fallback, ranked by `ts_rank`.
- **Freshness:** a successful crawl deletes index rows for files that vanished from the server (skipped when a directory listing failed, to avoid dropping unseen subtrees).
- **Queue:** Postgres `last_crawled_at` polling — no Redis required. Add Redis/Bull-style queue only if you exceed ~10k servers.
- **Server status:** `pending` → `online` | `crawl_error`. Setting `status='offline'` blocklists a host: it is never crawled again and `crawl-once` skips it.
- **Legal:** only scan ranges you own or are authorized to test; respect `robots`-style opt-outs and abuse reports by blocklisting hosts with `UPDATE servers SET status='offline' WHERE host='...'`.

## Configuration

All configuration is environment variables (see `.env.example`).

| Variable | Default | Meaning |
|---|---|---|
| `DB_DSN` | `postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable` | Postgres DSN |
| `HTTP_ADDR` | `:8080` | API listen address |
| `DISCOVERY_WORKERS` | `50` | Parallel probes during `discover` |
| `DISCOVERY_TIMEOUT` | `5s` | TCP dial timeout while probing |
| `FTP_USER` / `FTP_PASSWORD` | `anonymous` / `anonymous@` | Login used by discovery and the crawler |
| `CRAWLER_WORKERS` | `5` | Servers crawled in parallel |
| `RATE_LIMIT_RPS` | `1` | Listings per second **per server** (keep ≤ 2) |
| `RATE_BURST` | `2` | Token bucket burst per server |
| `CRAWL_MAX_DEPTH` | `12` | Directory depth limit |
| `CRAWL_MAX_FILES` | `200000` | File limit per server per crawl |
| `FTP_TIMEOUT` | `15s` | FTP dial/IO timeout |
| `CRAWL_RETRY_MAX` | `3` | Retries per failed operation |
| `CRAWL_RETRY_BACKOFF` | `2s` | Base backoff (exponential + ±25% jitter) |
| `CRAWL_EXCLUDE_DIRS` | `.snapshot,.zfs` | Directory names never descended into |
| `CRAWL_INTERVAL` | `24h` | How often a server is re-crawled |

Invalid values fall back to the defaults instead of failing to boot.

## Tests

```bash
make test              # unit + integration tests (integration ones skip without a database)

# with a real PostgreSQL:
export TEST_DATABASE_URL='postgres://ftp:ftp@127.0.0.1:5432/ftpsearch?sslmode=disable'
make test-integration
```

Integration tests create a private schema per test process and drop it afterwards.
The crawler tests run against an in-process fake FTP server, so no network access
is needed.
