// Command ftp-search runs the FTP search engine.
//
// Usage:
// ftp-search serve                      — API + scheduler (production default)
// ftp-search discover <CIDR>            — one-shot discovery scan, then exit
// ftp-search crawl-once                 — crawl all due servers once, then exit
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/example/ftp-search-engine/internal/api"
	"github.com/example/ftp-search-engine/internal/config"
	"github.com/example/ftp-search-engine/internal/crawler"
	"github.com/example/ftp-search-engine/internal/db"
	"github.com/example/ftp-search-engine/internal/discovery"
	"github.com/example/ftp-search-engine/internal/indexer"
	"github.com/example/ftp-search-engine/internal/scheduler"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("db connect: %w", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	crawl := crawler.New(pool, crawler.Options{
		RateRPS:      cfg.RateLimitRPS,
		RateBurst:    cfg.RateBurst,
		MaxDepth:     cfg.MaxDepth,
		MaxFiles:     cfg.MaxFilesPerServe,
		DialTimeout:  cfg.FTPTimeout,
		RetryMax:     cfg.RetryMax,
		RetryBackoff: cfg.RetryBaseBackoff,
		ExcludeDirs:  toSet(cfg.ExcludeDirs),
		User:         cfg.FTPUser,
		Password:     cfg.FTPPassword,
	}, log)
	ix := indexer.New(pool)

	mode := "serve"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "discover":
		if len(os.Args) < 3 {
			return fmt.Errorf("usage: ftp-search discover <CIDR>")
		}
		sc := discovery.New(pool, cfg.DiscoveryWorkers, cfg.DiscoveryTimeout, cfg.FTPUser, cfg.FTPPassword, cfg.FTPTimeout, log)
		n, err := sc.ScanCIDR(ctx, os.Args[2])
		if err != nil && ctx.Err() == nil {
			return err
		}
		log.Info("discovery done", "found", n)
		return nil
	case "crawl-once":
		return crawlAllDue(ctx, pool, crawl, cfg.CrawlerWorkers, log)
	default: // "serve"
		sched := scheduler.New(pool, crawl, cfg.CrawlerWorkers, cfg.CrawlInterval, log)
		go func() {
			if err := sched.Run(ctx); err != nil && ctx.Err() == nil {
				log.Error("scheduler exited", "err", err)
			}
		}()
		srv := &http.Server{Addr: cfg.HTTPAddr, Handler: api.New(ix).Handler()}
		go func() {
			<-ctx.Done()
			shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = srv.Shutdown(shut)
		}()
		log.Info("api listening", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	}
}

func toSet(ss []string) map[string]struct{} {
	m := map[string]struct{}{}
	for _, s := range ss {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			m[s] = struct{}{}
		}
	}
	return m
}

// crawlAllDue crawls every known server once with bounded parallelism.
// Used by `crawl-once` and cronjobs; the long-running scheduler calls the
// same CrawlServer method on a ticker.
func crawlAllDue(ctx context.Context, pool *pgxpool.Pool, crawl *crawler.Crawler, workers int, log *slog.Logger) error {
	rows, err := pool.Query(ctx, `SELECT id, host, port FROM servers WHERE status != 'offline' LIMIT 5000`)
	if err != nil {
		return err
	}
	type due struct {
		id   int64
		host string
		port int
	}
	var dueList []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.host, &d.port); err != nil {
			rows.Close()
			return err
		}
		dueList = append(dueList, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(max(workers, 1))
	for _, d := range dueList {
		d := d
		g.Go(func() error {
			if err := crawl.CrawlServer(ctx, d.id, d.host, d.port); err != nil {
				log.Warn("crawl failed", "host", d.host, "err", err)
			}
			return nil
		})
	}
	return g.Wait()
}
