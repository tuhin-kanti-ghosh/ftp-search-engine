package scheduler

// Package scheduler keeps the index fresh by periodically re-crawling
// servers whose last_crawled_at is older than the configured interval.
//
// Concurrency model: one goroutine owns the ticker; each tick fetches due
// server IDs from Postgres (the queue — no Redis required) and fans out to
// a bounded worker pool. Workers are capped by CRAWLER_WORKERS so we never
// open more than N concurrent FTP sessions globally.

import (
	"context"
	"log/slog"
	"time"

	"github.com/example/ftp-search-engine/internal/crawler"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

type Scheduler struct {
	pool     *pgxpool.Pool
	crawler  *crawler.Crawler
	workers  int
	interval time.Duration
	log      *slog.Logger
}

func New(pool *pgxpool.Pool, c *crawler.Crawler, workers int, interval time.Duration, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{pool: pool, crawler: c, workers: workers, interval: interval, log: log}
}

// Run blocks until ctx is cancelled. It does an immediate pass on startup
// (so single-replica deploys index right away) then ticks.
func (s *Scheduler) Run(ctx context.Context) error {
	s.crawlDue(ctx)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			s.crawlDue(ctx)
		}
	}
}

type dueServer struct {
	id   int64
	host string
	port int
}

func (s *Scheduler) fetchDue(ctx context.Context, limit int) ([]dueServer, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// status='offline' is the blocklist: those servers are never re-crawled.
	rows, err := s.pool.Query(ctx, `
SELECT id, host, port FROM servers
WHERE status <> 'offline'
  AND (last_crawled_at IS NULL OR last_crawled_at < now() - ($1 * interval '1 second'))
ORDER BY last_crawled_at NULLS FIRST
LIMIT $2`, int64(s.interval.Seconds()), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dueServer
	for rows.Next() {
		var d dueServer
		if err := rows.Scan(&d.id, &d.host, &d.port); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Scheduler) crawlDue(ctx context.Context) {
	due, err := s.fetchDue(ctx, 500)
	if err != nil {
		s.log.Warn("scheduler fetch failed", "err", err)
		return
	}
	if len(due) == 0 {
		return
	}
	s.log.Info("scheduler pass starting", "due", len(due))

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(s.workers) // bounded parallelism across servers
	for _, d := range due {
		d := d
		g.Go(func() error {
			if err := s.crawler.CrawlServer(ctx, d.id, d.host, d.port); err != nil {
				s.log.Warn("crawl failed", "host", d.host, "err", err)
			}
			return nil // never fail the whole pass for one server
		})
	}
	_ = g.Wait()
	s.log.Info("scheduler pass done", "count", len(due))
}
