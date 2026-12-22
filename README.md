# FTP Search Engine

A production-grade FTP discovery and indexing system that finds publicly accessible FTP servers, crawls their directory trees politely, indexes file metadata in PostgreSQL with full-text search, and serves queries via a REST API.

## Overview

The FTP Search Engine is designed for authorized asset discovery and inventory. It discovers FTP servers via anonymous login probes, crawls their file trees with configurable politeness limits, stores file metadata in PostgreSQL using `tsvector` + GIN indexes for fast full-text search, and exposes a `/search` endpoint for querying the index.

**Key capabilities:**

- **Discovery** — Parallel TCP probes for anonymous FTP across CIDR ranges (max /16)
- **Crawling** — BFS directory traversal with rate limiting, depth/file caps, and exponential backoff retries
- **Indexing** — PostgreSQL `tsvector` generated column + GIN index, `pg_trgm` for substring fallback
- **API** — RESTful `/search` with pagination, plus `/health` and `/stats` endpoints
- **Scheduling** — Built-in periodic re-crawl scheduler; `crawl-once` mode for cron
- **Safety** — Scope limits, exclude lists, blocklisting, robots-style opt-out support

---

## Architecture

```
ftp-search-engine/
├── cmd/ftp-search          # CLI entry point (serve | discover | crawl-once)
├── internal/
│   ├── api                 # HTTP handlers: /search, /health, /stats
│   ├── config              # Environment-based configuration (with defaults)
│   ├── crawler             # BFS crawler, MLSD/LIST/NLST, rate limiter
│   ├── db                  # pgxpool, migrations, schema
│   ├── discovery           # CIDR expansion, parallel FTP probes
│   ├── indexer             # Upsert files, tsvector, freshness deletion
│   ├── models              # SQL schemas, DTOs
│   ├── scheduler           # Ticker-based re-crawl coordinator
│   └── testutil            # Fake FTP server for integration tests
├── docker-compose.yml      # App + PostgreSQL
├── Dockerfile              # Multi-stage static binary
└── Makefile                # build, test, lint, cross-compile
```

### Data Flow

1. **Discover** → `discover <CIDR>` expands range, probes port 21, tests anonymous login, stores `servers` rows
2. **Crawl** → `crawl-once` or scheduler picks due servers, BFS lists directories, emits file metadata
3. **Index** → Upserts into `files` table; `tsvector` generated column auto-updates; GIN index enables FTS
4. **Search** → `GET /search?q=term` combines `@@ plainto_tsquery` with `ILIKE` fallback, ranked by `ts_rank`
5. **Freshness** → Successful crawl deletes index rows for files no longer present on server

---

## Quick Start (Docker)

```bash
# Clone and configure
git clone https://github.com/tuhin-kanti-ghosh/ftp-search-engine.git
cd ftp-search-engine
cp .env.example .env
# Edit .env if needed (DB_DSN, rate limits, etc.)

# Start stack
docker compose up --build

# API available at http://localhost:8080
curl 'http://localhost:8080/health'
# {"status":"ok"}

# Discover a range you own/are authorized to scan
docker compose exec app ftp-search discover 203.0.113.0/24

# Crawl all known servers once
docker compose exec app ftp-search crawl-once

# Search
curl 'http://localhost:8080/search?q=ubuntu&page=1&size=20'
```

---

## Local Development

Requires Go 1.22+ and PostgreSQL 14+ with `pg_trgm` extension.

```bash
# Database
createdb ftpsearch
psql -d ftpsearch -c "CREATE EXTENSION pg_trgm;"

# Configure
export DB_DSN="postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable"

# Run commands
go run ./cmd/ftp-search discover 192.0.2.0/24   # discovery scan
go run ./cmd/ftp-search crawl-once               # one-shot crawl
go run ./cmd/ftp-search serve                    # API + scheduler
```

---

## Commands

| Command | Description |
|---------|-------------|
| `ftp-search serve` | HTTP API + periodic re-crawl scheduler (default) |
| `ftp-search discover <CIDR>` | One-shot discovery scan of a CIDR range, then exit. Refuses prefixes larger than /16. |
| `ftp-search crawl-once` | Crawl all non-blocked known servers once, then exit. Suitable for cron. |

---

## API Reference

### `GET /search`

Search indexed files by filename/path.

**Query Parameters:**

| Parameter | Type | Required | Default | Constraints |
|-----------|------|----------|---------|-------------|
| `q` | string | Yes | — | Non-empty; empty returns `400` |
| `page` | integer | No | `1` | ≥ 1, capped at 1000 |
| `size` | integer | No | `20` | 1..100; invalid falls back to 20 |
| `dirs` | boolean | No | `false` | `true`/`1` includes directory entries |

**Response:**

```json
{
  "query": "ubuntu",
  "page": 1,
  "size": 20,
  "total": 123,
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

Liveness probe.

```json
{ "status": "ok" }
```

### `GET /stats`

Index statistics.

```json
{ "servers": 42, "files": 12847 }
```

---

## Configuration

All configuration via environment variables (see `.env.example`).

| Variable | Default | Description |
|----------|---------|-------------|
| `DB_DSN` | `postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable` | PostgreSQL DSN |
| `HTTP_ADDR` | `:8080` | API listen address |
| `DISCOVERY_WORKERS` | `50` | Parallel probes during discovery |
| `DISCOVERY_TIMEOUT` | `5s` | TCP dial timeout for discovery |
| `FTP_USER` | `anonymous` | FTP login username |
| `FTP_PASSWORD` | `anonymous@` | FTP login password |
| `CRAWLER_WORKERS` | `5` | Servers crawled in parallel |
| `RATE_LIMIT_RPS` | `1` | Listings per second **per server** (keep ≤ 2) |
| `RATE_BURST` | `2` | Token bucket burst per server |
| `CRAWL_MAX_DEPTH` | `12` | Directory depth limit |
| `CRAWL_MAX_FILES` | `200000` | File limit per server per crawl |
| `FTP_TIMEOUT` | `15s` | FTP dial/IO timeout |
| `CRAWL_RETRY_MAX` | `3` | Retries per failed operation |
| `CRAWL_RETRY_BACKOFF` | `2s` | Base backoff (exponential + ±25% jitter) |
| `CRAWL_EXCLUDE_DIRS` | `.snapshot,.zfs` | Directory names never descended into |
| `CRAWL_INTERVAL` | `24h` | Re-crawl interval for scheduler |

Invalid values fall back to defaults instead of failing to boot.

---

## Politeness & Safety

- **Rate limiting** — Token bucket per server (default 1 RPS, burst 2)
- **Sequential BFS** — One listing at a time per host
- **Global cap** — `CRAWLER_WORKERS` limits concurrent servers (default 5)
- **Depth/file limits** — `CRAWL_MAX_DEPTH`, `CRAWL_MAX_FILES` prevent runaway crawls
- **Exclude dirs** — `CRAWL_EXCLUDE_DIRS` skips snapshot/ZFS internal directories
- **Retry with jitter** — Exponential backoff ±25% prevents thundering herd
- **Scope guard** — Discovery refuses CIDR prefixes larger than /16
- **Blocklisting** — `UPDATE servers SET status='offline' WHERE host='...'` permanently skips a host
- **Robots-style opt-out** — Respect abuse reports by blocklisting

---

## Database Schema

```sql
-- Servers discovered via anonymous FTP
CREATE TABLE servers (
    id          BIGSERIAL PRIMARY KEY,
    host        INET NOT NULL,
    port        INT  NOT NULL DEFAULT 21,
    status      TEXT NOT NULL DEFAULT 'pending',  -- pending | online | crawl_error | offline
    last_crawled_at TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (host, port)
);

-- File metadata with full-text search
CREATE TABLE files (
    id              BIGSERIAL PRIMARY KEY,
    server_id       BIGINT NOT NULL REFERENCES servers(id) ON DELETE CASCADE,
    path            TEXT NOT NULL,
    filename        TEXT NOT NULL,
    size            BIGINT,
    modified_at     TIMESTAMPTZ,
    is_dir          BOOLEAN NOT NULL DEFAULT false,
    content_tsv     TSVECTOR GENERATED ALWAYS AS (
        to_tsvector('english', filename || ' ' || path)
    ) STORED,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (server_id, path)
);

CREATE INDEX idx_files_content_tsv ON files USING GIN (content_tsv);
CREATE INDEX idx_files_trgm ON files USING GIN (filename gin_trgm_ops, path gin_trgm_ops);
```

---

## Testing

```bash
# Unit tests (no database required)
make test

# Integration tests (requires PostgreSQL)
export TEST_DATABASE_URL='postgres://ftp:ftp@127.0.0.1:5432/ftpsearch?sslmode=disable'
make test-integration
```

Integration tests create a private schema per test process and drop it afterwards. Crawler tests run against an in-process fake FTP server (no network access needed).

---

## Deployment Notes

- **Single static binary** — `CGO_ENABLED=0`, no runtime dependencies
- **Multi-stage Dockerfile** — Builds in `golang:1.22-alpine`, runs in `scratch`/`distroless`
- **No Redis required** — Scheduler uses PostgreSQL `last_crawled_at` polling
- **Scale guidance** — Current design handles ~10k servers; add Redis-backed queue if exceeding

---

## Legal & Ethics

**Only scan ranges you own or are explicitly authorized to test.** Unauthorized scanning may violate laws and terms of service.

- Respect `robots`-style opt-outs and abuse reports
- Blocklist hosts with `UPDATE servers SET status='offline' WHERE host='...'`
- Configure conservative rate limits (`RATE_LIMIT_RPS ≤ 2`)
- Log and monitor all discovery/crawl activity

---

## License

**MIT License** — see [LICENSE](LICENSE) for details.

Copyright (c) 2026 Tuhin Kanti Ghosh

---

## Related Documentation

- [Full Operations Guide](docs/GUIDE.md) — Installation, operations, tuning, troubleshooting
- [Audit & Fix Report](REPORT.md) — Findings, fixes, test evidence