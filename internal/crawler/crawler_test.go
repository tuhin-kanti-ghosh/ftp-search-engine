package crawler

import (
	"context"
	"log/slog"
	"sort"
	"testing"
	"time"

	"github.com/example/ftp-search-engine/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testOptions returns crawler options that are fast and deterministic.
func testOptions() Options {
	return Options{
		RateRPS:      1000,
		RateBurst:    1000,
		MaxDepth:     5,
		MaxFiles:     1000,
		DialTimeout:  5 * time.Second,
		RetryMax:     0,
		RetryBackoff: time.Millisecond,
		ExcludeDirs:  map[string]struct{}{},
		User:         "anonymous",
		Password:     "anonymous@",
	}
}

// insertServer inserts a server row and returns its id.
func insertServer(t *testing.T, pool *pgxpool.Pool, host string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(),
		`INSERT INTO servers (host, port, status) VALUES ($1, 21, 'online') RETURNING id`, host).Scan(&id)
	if err != nil {
		t.Fatalf("insert server: %v", err)
	}
	return id
}

// indexedFiles returns the filenames stored for a server, sorted.
func indexedFiles(t *testing.T, pool *pgxpool.Pool, serverID int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT filename FROM files WHERE server_id=$1 ORDER BY filename`, serverID)
	if err != nil {
		t.Fatalf("query files: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// TestCrawlServerIndexesParsedListing covers the happy path: an MLSD listing
// the library understands is stored in the files table.
func TestCrawlServerIndexesParsedListing(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)

	srv := newFakeFTPServer(t,
		[]string{"MLST"},
		map[string][]string{
			"/": {
				"type=file;size=1024;modify=20230102103045; readme.txt",
				"type=dir;size=4096;modify=20230102103045; pub",
			},
			"/pub": {
				"type=file;size=2048;modify=20230102103045; archive.tar.gz",
			},
		},
		nil,
	)
	host, port := srv.Addr()
	serverID := insertServer(t, pool, host)

	c := New(pool, testOptions(), slog.Default())
	if err := c.CrawlServer(context.Background(), serverID, host, port); err != nil {
		t.Fatalf("crawl: %v", err)
	}

	got := indexedFiles(t, pool, serverID)
	want := []string{"archive.tar.gz", "pub", "readme.txt"}
	if len(got) != len(want) {
		t.Fatalf("indexed files = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("indexed files = %v, want %v", got, want)
		}
	}
}

// TestUpsertBatchStoresAndUpdates covers the write path: rows are inserted,
// and re-crawling the same path updates the existing row instead of
// duplicating it.
func TestUpsertBatchStoresAndUpdates(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	ctx := context.Background()

	serverID := insertServer(t, pool, "batch.test")
	c := New(pool, testOptions(), slog.Default())

	rows := []fileRow{
		{filename: "a.txt", fullPath: "/a.txt", size: 10, modTime: time.Unix(1700000000, 0), isDir: false},
		{filename: "b.txt", fullPath: "/b.txt", size: 20, modTime: time.Unix(1700000000, 0), isDir: false},
	}
	if err := c.upsertBatch(ctx, serverID, rows); err != nil {
		t.Fatalf("upsertBatch: %v", err)
	}

	got := indexedFiles(t, pool, serverID)
	if len(got) != 2 || got[0] != "a.txt" || got[1] != "b.txt" {
		t.Fatalf("stored files = %v, want [a.txt b.txt]", got)
	}

	// Re-crawl with a different size must update in place.
	rows[0].size = 999
	if err := c.upsertBatch(ctx, serverID, rows); err != nil {
		t.Fatalf("upsertBatch (update): %v", err)
	}
	var size int64
	if err := pool.QueryRow(ctx, `SELECT size FROM files WHERE server_id=$1 AND full_path='/a.txt'`, serverID).Scan(&size); err != nil {
		t.Fatalf("query size: %v", err)
	}
	if size != 999 {
		t.Errorf("size = %d, want 999", size)
	}
	if got := indexedFiles(t, pool, serverID); len(got) != 2 {
		t.Errorf("stored files = %v, want 2 rows", got)
	}
}

// TestBackoffWithJitterHandlesTinyBase covers the jitter helper: a zero or
// nanosecond base backoff must not panic (rand.Int63n(0) panics).
func TestBackoffWithJitterHandlesTinyBase(t *testing.T) {
	ctx := context.Background()
	for _, base := range []time.Duration{0, time.Nanosecond, time.Millisecond} {
		for attempt := 1; attempt <= 3; attempt++ {
			backoffWithJitter(ctx, base, attempt)
		}
	}
}

// TestPruneStaleFilesRemovesRowsNotSeenSince covers index hygiene: files that
// disappeared from the server must be dropped from the index, files that were
// (re)seen during the crawl must stay.
func TestPruneStaleFilesRemovesRowsNotSeenSince(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	ctx := context.Background()

	serverID := insertServer(t, pool, "prune.test")
	c := New(pool, testOptions(), slog.Default())
	since, err := c.dbNow(ctx)
	if err != nil {
		t.Fatalf("dbNow: %v", err)
	}
	// gone.txt was last written before the crawl started, here.txt after.
	if _, err := pool.Exec(ctx,
		`INSERT INTO files (server_id, filename, full_path, updated_at) VALUES ($1,'gone.txt','/gone.txt', $2::timestamptz - interval '2 days')`,
		serverID, since); err != nil {
		t.Fatalf("insert stale file: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO files (server_id, filename, full_path, updated_at) VALUES ($1,'here.txt','/here.txt', $2::timestamptz + interval '1 minute')`,
		serverID, since); err != nil {
		t.Fatalf("insert fresh file: %v", err)
	}

	deleted, err := c.pruneStaleFiles(ctx, serverID, since)
	if err != nil {
		t.Fatalf("pruneStaleFiles: %v", err)
	}
	if deleted != 1 {
		t.Errorf("deleted = %d, want 1", deleted)
	}
	got := indexedFiles(t, pool, serverID)
	if len(got) != 1 || got[0] != "here.txt" {
		t.Errorf("remaining files = %v, want [here.txt]", got)
	}
}

// TestCrawlServerRemovesVanishedFiles covers the end-to-end behaviour: a file
// that disappears from the server is dropped from the index on the next crawl.
func TestCrawlServerRemovesVanishedFiles(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	ctx := context.Background()

	srv := newFakeFTPServer(t,
		[]string{"MLST"},
		map[string][]string{
			"/": {
				"type=file;size=1024;modify=20230102103045; keep.txt",
				"type=file;size=1024;modify=20230102103045; vanish.txt",
			},
		},
		nil,
	)
	host, port := srv.Addr()
	serverID := insertServer(t, pool, host)
	c := New(pool, testOptions(), slog.Default())

	if err := c.CrawlServer(ctx, serverID, host, port); err != nil {
		t.Fatalf("first crawl: %v", err)
	}
	if got := indexedFiles(t, pool, serverID); len(got) != 2 {
		t.Fatalf("after first crawl files = %v, want 2 entries", got)
	}

	srv.SetListing("/", []string{"type=file;size=1024;modify=20230102103045; keep.txt"})
	if err := c.CrawlServer(ctx, serverID, host, port); err != nil {
		t.Fatalf("second crawl: %v", err)
	}

	got := indexedFiles(t, pool, serverID)
	if len(got) != 1 || got[0] != "keep.txt" {
		t.Errorf("after second crawl files = %v, want [keep.txt]", got)
	}
}

// TestCrawlServerFallsBackToNameList covers servers whose listing format the
// FTP library cannot parse: List() then returns zero entries and no error, so
// the crawler must fall back to NLST instead of recording an empty directory.
func TestCrawlServerFallsBackToNameList(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)

	srv := newFakeFTPServer(t,
		[]string{"MLST"},
		map[string][]string{"/": {"total|1024", "photo.jpg|2048"}}, // unparseable
		map[string][]string{"/": {"total", "photo.jpg"}},           // NLST fallback
	)
	host, port := srv.Addr()
	serverID := insertServer(t, pool, host)

	c := New(pool, testOptions(), slog.Default())
	if err := c.CrawlServer(context.Background(), serverID, host, port); err != nil {
		t.Fatalf("crawl: %v", err)
	}

	got := indexedFiles(t, pool, serverID)
	want := []string{"photo.jpg", "total"}
	if len(got) != len(want) {
		t.Fatalf("indexed files = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("indexed files = %v, want %v", got, want)
		}
	}
}
