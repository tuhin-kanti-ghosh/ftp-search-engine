package indexer

// Package indexer is the read path over the PostgreSQL full-text index.
//
// Design decision: PostgreSQL FTS (tsvector + GIN) instead of Elasticsearch.
//   - One fewer stateful service to operate; transactional consistency with
//     the crawl writes (no dual-write drift).
//   - plainto_tsquery + ts_rank handles multi-word queries well; pg_trgm
//     (ILIKE / similarity) catches substrings like "ubuntu-22" that FTS
//     stemming would miss.
//   - If you outgrow PG (100M+ rows, faceting), add an ES sink here behind
//     the Search interface without touching api/scheduler.

import (
	"context"
	"fmt"
	"time"

	"github.com/example/ftp-search-engine/internal/models"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Indexer struct {
	pool *pgxpool.Pool
}

// Pagination bounds. Size is clamped to 1..100 and the page number is capped
// so a client cannot ask for an unbounded OFFSET.
const (
	MaxPage = 1000
	MaxSize = 100
	DefSize = 20
)

func New(pool *pgxpool.Pool) *Indexer { return &Indexer{pool: pool} }

// Search runs a paginated full-text + trigram search over files.
// Only non-directory entries are returned by default.
func (ix *Indexer) Search(ctx context.Context, q string, page, size int, includeDirs bool) (models.SearchResponse, error) {
	resp := models.SearchResponse{Query: q, Page: page, Size: size, Results: []models.SearchResult{}}
	if q == "" {
		return resp, fmt.Errorf("empty query")
	}
	if page < 1 {
		page = 1
	}
	if page > MaxPage {
		page = MaxPage
	}
	if size < 1 || size > MaxSize {
		size = DefSize
	}
	resp.Page, resp.Size = page, size
	offset := (page - 1) * size

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	dirFilter := "AND f.is_dir = FALSE"
	if includeDirs {
		dirFilter = ""
	}

	// Count first (same predicate as the page query).
	countSQL := fmt.Sprintf(`
SELECT count(*)
FROM files f JOIN servers s ON s.id = f.server_id
WHERE (f.search_vector @@ plainto_tsquery('english', $1)
   OR f.filename ILIKE '%%' || $1 || '%%'
   OR f.full_path ILIKE '%%' || $1 || '%%')
%s`, dirFilter)
	if err := ix.pool.QueryRow(ctx, countSQL, q).Scan(&resp.Total); err != nil {
		return resp, fmt.Errorf("count: %w", err)
	}
	if resp.Total == 0 {
		return resp, nil
	}

	pageSQL := fmt.Sprintf(`
SELECT f.filename, f.full_path, ('ftp://' || s.host || CASE WHEN s.port=21 THEN '' ELSE ':'||s.port END || f.full_path),
        s.host, f.size, f.modified_at,
        ts_rank(f.search_vector, plainto_tsquery('english', $1)) AS rnk
FROM files f JOIN servers s ON s.id = f.server_id
WHERE (f.search_vector @@ plainto_tsquery('english', $1)
   OR f.filename ILIKE '%%' || $1 || '%%'
   OR f.full_path ILIKE '%%' || $1 || '%%')
%s
ORDER BY rnk DESC, f.size DESC
LIMIT $2 OFFSET $3`, dirFilter)
	rows, err := ix.pool.Query(ctx, pageSQL, q, size, offset)
	if err != nil {
		return resp, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r models.SearchResult
		var mod *time.Time
		var url string
		if err := rows.Scan(&r.Filename, &r.Path, &url, &r.Server, &r.Size, &mod, new(float64)); err != nil {
			return resp, err
		}
		r.FTPURL = url
		if mod != nil {
			r.Modified = *mod
		}
		resp.Results = append(resp.Results, r)
	}
	return resp, rows.Err()
}

// Stats powers GET /stats and ops dashboards.
type Stats struct {
	Servers int64 `json:"servers"`
	Files   int64 `json:"files"`
}

func (ix *Indexer) Stats(ctx context.Context) (Stats, error) {
	var st Stats
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ix.pool.QueryRow(ctx, `SELECT count(*) FROM servers`).Scan(&st.Servers); err != nil {
		return st, err
	}
	if err := ix.pool.QueryRow(ctx, `SELECT count(*) FROM files WHERE is_dir=FALSE`).Scan(&st.Files); err != nil {
		return st, err
	}
	return st, nil
}
