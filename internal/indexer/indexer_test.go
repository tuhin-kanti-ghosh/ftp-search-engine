package indexer

import (
	"context"
	"testing"

	"github.com/example/ftp-search-engine/internal/testutil"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seed inserts one server with a few files and returns the server id.
func seed(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	ctx := context.Background()
	var id int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO servers (host, port, status) VALUES ('203.0.113.10', 21, 'online') RETURNING id`).Scan(&id); err != nil {
		t.Fatalf("insert server: %v", err)
	}
	rows := []struct {
		name  string
		path  string
		isDir bool
	}{
		{"ubuntu-22.04.iso", "/pub/ubuntu-22.04.iso", false},
		{"ubuntu-24.04.iso", "/pub/ubuntu-24.04.iso", false},
		{"notes.txt", "/pub/notes.txt", false},
		{"ubuntu", "/pub/ubuntu", true},
	}
	for _, r := range rows {
		if _, err := pool.Exec(ctx,
			`INSERT INTO files (server_id, filename, full_path, is_dir, size) VALUES ($1,$2,$3,$4,1024)`,
			id, r.name, r.path, r.isDir); err != nil {
			t.Fatalf("insert file %s: %v", r.name, err)
		}
	}
	return id
}

// TestSearchMatchesSubstrings covers the pg_trgm fallback: a query that full
// text search alone would miss ("ubuntu-22") still matches.
func TestSearchMatchesSubstrings(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	seed(t, pool)

	ix := New(pool)
	resp, err := ix.Search(context.Background(), "ubuntu-22", 1, 20, false)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if resp.Total != 1 {
		t.Fatalf("total = %d, want 1", resp.Total)
	}
	if len(resp.Results) != 1 || resp.Results[0].Filename != "ubuntu-22.04.iso" {
		t.Fatalf("results = %+v, want ubuntu-22.04.iso", resp.Results)
	}
	if resp.Results[0].FTPURL != "ftp://203.0.113.10/pub/ubuntu-22.04.iso" {
		t.Errorf("ftp_url = %q", resp.Results[0].FTPURL)
	}
}

// TestSearchExcludesDirectoriesByDefault covers the dirs filter.
func TestSearchExcludesDirectoriesByDefault(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	seed(t, pool)

	ix := New(pool)
	resp, err := ix.Search(context.Background(), "ubuntu", 1, 20, false)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if resp.Total != 2 {
		t.Errorf("total without dirs = %d, want 2", resp.Total)
	}
	for _, r := range resp.Results {
		if r.Filename == "ubuntu" {
			t.Errorf("directory returned in file results: %+v", resp.Results)
		}
	}

	withDirs, err := ix.Search(context.Background(), "ubuntu", 1, 20, true)
	if err != nil {
		t.Fatalf("search with dirs: %v", err)
	}
	if withDirs.Total != 3 {
		t.Errorf("total with dirs = %d, want 3", withDirs.Total)
	}
}

// TestSearchClampsPagination covers the pagination bounds: an absurd page
// number must not turn into an unbounded OFFSET.
func TestSearchClampsPagination(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	seed(t, pool)

	ix := New(pool)
	resp, err := ix.Search(context.Background(), "ubuntu", 1_000_000, 20, false)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if resp.Page != MaxPage {
		t.Errorf("page = %d, want %d", resp.Page, MaxPage)
	}

	resp, err = ix.Search(context.Background(), "ubuntu", 0, 5000, false)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if resp.Page != 1 {
		t.Errorf("page = %d, want 1", resp.Page)
	}
	if resp.Size != 20 {
		t.Errorf("size = %d, want 20", resp.Size)
	}
}

// TestSearchEmptyQueryRejected covers the guard on an empty query.
func TestSearchEmptyQueryRejected(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)

	ix := New(pool)
	if _, err := ix.Search(context.Background(), "", 1, 20, false); err == nil {
		t.Fatal("expected an error for an empty query")
	}
}
