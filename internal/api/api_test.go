package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/example/ftp-search-engine/internal/indexer"
	"github.com/example/ftp-search-engine/internal/testutil"
)

func TestHealth(t *testing.T) {
	s := New(indexer.New(testutil.Pool(t)))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestSearchRequiresQuery(t *testing.T) {
	s := New(indexer.New(testutil.Pool(t)))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/search", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestSearchReturnsResults(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	ctx := context.Background()
	var serverID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO servers (host, port, status) VALUES ('203.0.113.10', 21, 'online') RETURNING id`).Scan(&serverID); err != nil {
		t.Fatalf("insert server: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO files (server_id, filename, full_path, is_dir) VALUES ($1,'ubuntu.iso','/pub/ubuntu.iso',FALSE)`,
		serverID); err != nil {
		t.Fatalf("insert file: %v", err)
	}

	s := New(indexer.New(pool))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/search?q=ubuntu", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var body struct {
		Query   string `json:"query"`
		Total   int64  `json:"total"`
		Results []struct {
			Filename string `json:"filename"`
			FTPURL   string `json:"ftp_url"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Query != "ubuntu" || body.Total != 1 {
		t.Fatalf("body = %+v, want 1 result for 'ubuntu'", body)
	}
	if len(body.Results) != 1 || body.Results[0].Filename != "ubuntu.iso" {
		t.Fatalf("results = %+v", body.Results)
	}
	if body.Results[0].FTPURL != "ftp://203.0.113.10/pub/ubuntu.iso" {
		t.Errorf("ftp_url = %q", body.Results[0].FTPURL)
	}
}

func TestStats(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)

	s := New(indexer.New(pool))
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stats", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Servers int64 `json:"servers"`
		Files   int64 `json:"files"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body.Servers != 0 || body.Files != 0 {
		t.Errorf("stats = %+v, want zeros", body)
	}
}
