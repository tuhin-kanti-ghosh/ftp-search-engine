# Audit, Fix & Verification Report — FTP Search Engine

**Date:** 2026-10-21
**Scope:** the 7 defects listed in the code review of this repository, plus the
defects discovered while fixing them.
**Result:** all 9 findings fixed, 22 tests added, full suite green under `-race`
against a real PostgreSQL 16.15.

---

## 1. How the work was done

Every behavioural change went through red → green:

1. a failing test that reproduces the defect,
2. the minimal implementation that makes it pass,
3. the whole suite re-run.

The database-backed tests run against a real PostgreSQL (no Docker daemon and
no root were available on this machine, so PostgreSQL 16.15 was unpacked from
the zonky embedded-binaries archive into `/tmp/opencode/pghome` and started on
`127.0.0.1:55432`). The crawler tests talk to an **in-process fake FTP
server**, so no outbound traffic and no root privileges are required.

Each test process gets a private PostgreSQL schema (`search_path`), which is
dropped afterwards — packages therefore run in parallel without colliding.

---

## 2. Findings and fixes

### F1 — Blocklist was ignored by the scheduler (High)

* **Evidence:** `internal/scheduler/scheduler.go` selected due servers with
  `WHERE last_crawled_at IS NULL OR last_crawled_at < …` and no status filter.
  The README tells operators to blocklist a host with
  `UPDATE servers SET status='offline'`, but `serve` would happily re-crawl
  that host forever. (`crawl-once` did filter on `status != 'offline'`.)
* **Fix:** the due-server query now excludes `status='offline'`.
* **Test:** `internal/scheduler/scheduler_test.go` —
  `TestFetchDueSkipsOfflineServers` (red before the fix: *"offline server was
  returned as due"*).

### F2 — Dead code and an overstated README (Medium)

* **Evidence:** `internal/parser` (260 lines + tests) was imported by nothing;
  the crawler uses `jlaffaye/ftp`'s own `List()`/`NameList()`. The README
  claimed the parser "handles MLSD / Unix / Windows / NLST" *in the crawl
  path*. The library already parses RFC 3659 (MLSD), `ls -l`, DOS/Windows and
  hosted-FTP listings, so the package duplicated functionality nobody called.
* **Fix:** deleted `internal/parser` (and its test). The README and the guide
  now describe the listing strategy that the code actually implements.
* **Test:** the behaviour the parser was supposed to provide is covered by the
  fake-server tests `TestCrawlServerIndexesParsedListing` and
  `TestCrawlServerFallsBackToNameList`.

### F3 — Silent data loss on unparsable listings (High, found while fixing F2)

* **Evidence:** `jlaffaye/ftp`'s `List()` *drops* listing lines it cannot
  parse and returns **zero entries and no error**. `listDirWithRetry` treated
  that as "the directory is empty" and never tried the NLST fallback, so an
  exotic listing format meant the whole subtree was missing from the index —
  silently, with the server recorded as successfully crawled.
* **Fix:** the fallback now triggers when the typed listing is empty *or*
  failed, not only when it errored. NLST names are indexed (size 0, no
  directory flag), so the files are at least searchable.
* **Test:** `TestCrawlServerFallsBackToNameList` — the fake server answers
  MLSD with lines no FTP library can parse; before the fix the crawl stored
  0 files, after the fix it stores `photo.jpg` and `total`.

### F4 — "Batch" upsert was one round trip per row (Medium)

* **Evidence:** `internal/crawler/crawler.go` opened a transaction and issued
  one `Exec` per row (up to 500 per flush) while the comment claimed "a
  single multi-row upsert". A `pgxBatch` placeholder type documented an
  intent that was never implemented.
* **Fix:** the rows are queued into a `pgx.Batch` and sent as one pipelined
  round trip; the placeholder type was deleted. (First attempt failed with
  `conn busy` — the batch results must be closed before the transaction is
  committed; that ordering is now explicit in the code.)
* **Test:** `TestUpsertBatchStoresAndUpdates` covers insert and update-on-
  conflict semantics.

### F5 — Files that vanished from a server stayed in the index forever (Medium)

* **Evidence:** the crawler only ever upserted. A file deleted on the FTP
  server stayed searchable forever, and the stale index kept inflating.
* **Fix:** a successful crawl deletes the rows of that server that were not
  written during the crawl. The crawl start timestamp is taken from the
  **database** clock (`SELECT now()`), so it is comparable with the
  `updated_at` values written by the upserts even if the app and database
  clocks disagree. Pruning is skipped when a directory listing failed —
  otherwise an unreadable subtree would look deleted.
* **Test:** `TestPruneStaleFilesRemovesRowsNotSeenSince` (unit) and
  `TestCrawlServerRemovesVanishedFiles` (end-to-end: crawl, remove the file
  from the server, crawl again, the row is gone).

### F6 — Duplicate schema definitions (Low)

* **Evidence:** `migrations/001_init.sql` was byte-identical to
  `internal/db/schema.sql` (verified with `diff`) and was never executed —
  the binary applies the embedded copy at start-up.
* **Fix:** deleted the duplicate. `internal/db/schema.sql` is the single
  source of truth and is applied idempotently on every start; the guide
  documents this instead of implying a migration tool.

### F7 — `rand.Int63n(0)` panic (Low, latent)

* **Evidence:** `backoffWithJitter` computed `rand.Int63n(int64(d)/2)`; with
  `CRAWL_RETRY_BACKOFF=0` (or 1 ns) `d/2` is 0 and `Int63n(0)` panics,
  killing the crawler goroutine.
* **Fix:** the delay is clamped to a positive value and the jitter is only
  applied when the range is non-empty.
* **Test:** `TestBackoffWithJitterHandlesTinyBase` — panics before the fix.

### F8 — Unbounded pagination (Low)

* **Evidence:** `indexer.Search` accepted any `page`, so `page=1000000`
  produced an `OFFSET` of 20 million rows — a cheap way to make the database
  work.
* **Fix:** `page` is clamped to `MaxPage` (1000) and `size` to 1..100 with
  20 as the fallback. The effective values are echoed in the response.
* **Test:** `TestSearchClampsPagination`.

### F9 — Test isolation (found while building the suite)

* **Evidence:** the first version of the integration tests shared one database
  with `TRUNCATE`, so packages running in parallel deadlocked
  (`TRUNCATE` vs. `TRUNCATE`) and saw each other's rows.
* **Fix:** every test process gets its own schema (`search_path`) that is
  dropped at the end.

---

## 3. Files changed

**Modified**

| File | Change |
|---|---|
| `internal/scheduler/scheduler.go` | Due-server query excludes `status='offline'` (F1) |
| `internal/crawler/crawler.go` | NLST fallback on empty listings (F3), `pgx.Batch` upsert (F4), stale-row pruning (F5), jitter panic guard (F7) |
| `internal/indexer/indexer.go` | `MaxPage`/`MaxSize`/`DefSize` constants and clamping (F8) |
| `README.md` | Rewritten: accurate listing strategy, status/blocklist semantics, pagination rules, configuration table, test instructions |
| `Makefile` | `make test-integration` target |

**Added**

| File | Purpose |
|---|---|
| `internal/testutil/testutil.go` | Per-process schema, migration, truncation helpers; skips when `TEST_DATABASE_URL` is unset |
| `internal/crawler/crawler_test.go` | Crawler behaviour: listing, fallback, upsert, pruning, backoff |
| `internal/crawler/fakeserver_test.go` | In-process FTP server (USER/PASS/FEAT/TYPE/EPSV/PASV/PWD/CWD/LIST/MLSD/NLST/QUIT) |
| `internal/scheduler/scheduler_test.go` | Blocklist behaviour |
| `internal/indexer/indexer_test.go` | Search: substring matching, dir filter, pagination, empty query |
| `internal/api/api_test.go` | HTTP surface: health, stats, search, bad request |
| `internal/discovery/discovery_test.go` | CIDR expansion and the /16 guard |
| `internal/config/config_test.go` | Defaults, unparsable values, worker lower bounds |
| `docs/GUIDE.md` | Full operations guide |
| `REPORT.md` | This report |

**Deleted**

| Path | Reason |
|---|---|
| `internal/parser/` (2 files) | Dead code duplicating the FTP library (F2) |
| `migrations/001_init.sql` | Byte-identical duplicate of the embedded schema (F6) |

---

## 4. Verification

```bash
export TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55432/ftpsearch?sslmode=disable'
go vet ./...            # clean
gofmt -l .              # clean
go build ./...          # clean
go test -race -count=1 ./...
```

Output of the full suite with the database available:

```
?   	github.com/example/ftp-search-engine/cmd/ftp-search	[no test files]
ok  	github.com/example/ftp-search-engine/internal/api	1.156s
ok  	github.com/example/ftp-search-engine/internal/config	1.020s
ok  	github.com/example/ftp-search-engine/internal/crawler	1.203s
?   	github.com/example/ftp-search-engine/internal/db	[no test files]
ok  	github.com/example/ftp-search-engine/internal/discovery	1.022s
ok  	github.com/example/ftp-search-engine/internal/indexer	1.158s
?   	github.com/example/ftp-search-engine/internal/models	[no test files]
ok  	github.com/example/ftp-search-engine/internal/scheduler	1.059s
?   	github.com/example/ftp-search-engine/internal/testutil	[no test files]
```

Without a database the suite still passes — the database-backed tests skip:

```
ok  	github.com/example/ftp-search-engine/internal/api	0.008s
ok  	github.com/example/ftp-search-engine/internal/config	0.003s
ok  	github.com/example/ftp-search-engine/internal/crawler	0.012s
ok  	github.com/example/ftp-search-engine/internal/discovery	0.004s
ok  	github.com/example/ftp-search-engine/internal/indexer	0.005s
ok  	github.com/example/ftp-search-engine/internal/scheduler	0.004s
```

Test inventory (22 test functions):

| Package | Tests |
|---|---|
| `internal/config` | defaults, unparsable values, worker bounds |
| `internal/discovery` | `/16` guard, network/broadcast skipping, single IP, scan error path |
| `internal/crawler` | parsed listing, NLST fallback, upsert/update, prune (unit + end-to-end), backoff panic |
| `internal/scheduler` | blocklist exclusion |
| `internal/indexer` | substring match, dir filter, pagination clamp, empty query |
| `internal/api` | health, stats, search, missing `q` |

### Red-before-green evidence

| Test | Failure before the fix |
|---|---|
| `TestFetchDueSkipsOfflineServers` | `offline server was returned as due; hosts=map[due.offline.test:true …]` |
| `TestCrawlServerFallsBackToNameList` | `indexed files = [], want [photo.jpg total]` |
| `TestPruneStaleFilesRemovesRowsNotSeenSince` | build failure: `c.pruneStaleFiles undefined` |
| `TestCrawlServerRemovesVanishedFiles` | build failure: `c.dbNow undefined` |
| `TestBackoffWithJitterHandlesTinyBase` | `panic: invalid argument to Int63n` |
| `TestSearchClampsPagination` | build failure: `undefined: MaxPage` |

---

## 5. Residual risks and known limitations

1. **NLST fallback is lossy.** When a listing format cannot be parsed, only
   names are recovered: size 0, no directory flag, subtrees not descended.
   The names are searchable, the tree is not complete.
2. **Pruning is conservative.** If any directory listing failed during a
   crawl, no rows are pruned for that server; stale entries survive until the
   next fully successful crawl.
3. **Concurrent crawls of the same server.** `crawl-once` and `serve` running
   at the same time can interleave writes on one server and can make a prune
   remove rows the other process just wrote. Do not run both at once.
4. **Page clamping is silent.** `page=99999` returns page 1000 rather than an
   error; the response echoes the effective page.
5. **The API has no authentication.** It is a public search endpoint by
   design; put it behind a reverse proxy if that is a problem.
6. **Discovery is hardcoded to TCP/21** and to anonymous logins; per-port and
   per-credential scanning would need a schema change.
7. **The scheduler is not multi-replica safe.** Several `serve` replicas would
   crawl the same servers, because work is claimed through `last_crawled_at`
   rather than a lease.
8. **No FTP client retry on partial reads** — a listing interrupted mid-stream
   is treated as a failed directory and skipped for that crawl.
9. **`servers.banner` is always empty**; `discovery` never captures the
   greeting banner (cosmetic, left as is).

---

## 6. Legal note

The engine scans third-party servers. Only scan ranges you own or are
authorised to test, keep `RATE_LIMIT_RPS ≤ 2`, and blocklist operators who ask
you to stop (`UPDATE servers SET status='offline'`). See section 12 of the
[guide](docs/GUIDE.md).
