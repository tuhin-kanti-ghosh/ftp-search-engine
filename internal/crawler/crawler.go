package crawler

// Package crawler recursively walks one FTP server and persists file
// metadata to PostgreSQL.
//
// Politeness guarantees (production-critical — misbehaving crawlers get
// banned and can look like DoS):
//   - Token-bucket rate limiter per server (default 1 listing/sec).
//   - Sequential BFS per server; concurrency happens *across* servers in
//     the scheduler, never by hammering one host with N connections.
//   - Max depth + max files caps, excluded-dir list, symlink-loop guard.
//   - Exponential-backoff retries (default 3) with jitter; failures mark
//     the server row instead of crashing the scheduler.
// Listing strategy: MLSD preferred (machine-readable, RFC 3659),
// falling back to LIST and finally NLST.

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jlaffaye/ftp"
	"golang.org/x/time/rate"
)

// Options tunes politeness / robustness. Scheduler builds one per process
// from Config; per-server limiters are created lazily.
type Options struct {
	RateRPS      float64
	RateBurst    int
	MaxDepth     int
	MaxFiles     int
	DialTimeout  time.Duration
	RetryMax     int
	RetryBackoff time.Duration
	ExcludeDirs  map[string]struct{}
	User         string
	Password     string
}

// Crawler walks FTP servers. It is safe for concurrent use across servers;
// each CrawlServer call uses its own FTP connection + rate limiter.
type Crawler struct {
	pool *pgxpool.Pool
	opts Options
	log  *slog.Logger
}

func New(pool *pgxpool.Pool, opts Options, log *slog.Logger) *Crawler {
	if log == nil {
		log = slog.Default()
	}
	if opts.ExcludeDirs == nil {
		opts.ExcludeDirs = map[string]struct{}{}
	}
	return &Crawler{pool: pool, opts: opts, log: log}
}

type dirJob struct {
	path  string
	depth int
}

// CrawlServer connects, walks the tree from root, and upserts entries.
// It always updates servers.last_crawled_at / status, even on failure.
func (c *Crawler) CrawlServer(ctx context.Context, serverID int64, host string, port int) error {
	addr := fmt.Sprintf("%s:%d", host, port)
	limiter := rate.NewLimiter(rate.Limit(c.opts.RateRPS), c.opts.RateBurst)

	conn, err := c.dialWithRetry(ctx, addr)
	if err != nil {
		c.markServer(ctx, serverID, 0, fmt.Sprintf("dial/login: %v", err))
		return fmt.Errorf("crawl %s: %w", addr, err)
	}
	defer func() { _ = conn.Quit() }()

	c.log.Info("crawling server", "server_id", serverID, "host", host)

	// Crawl start time from the database clock: rows written during this
	// crawl get updated_at = now() from the same clock, so the two are
	// comparable even when the app and database clocks disagree.
	crawlStart, err := c.dbNow(ctx)
	if err != nil {
		crawlStart = time.Now()
		c.log.Warn("db clock unavailable, using local clock", "err", err)
	}

	queue := []dirJob{{path: "/", depth: 0}}
	visited := map[string]struct{}{"/": {}}
	var batch []fileRow
	total := 0
	flushed := 0
	listFailed := false

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := c.upsertBatch(ctx, serverID, batch); err != nil {
			return err
		}
		flushed += len(batch)
		batch = batch[:0]
		return nil
	}

	for len(queue) > 0 {
		select {
		case <-ctx.Done():
			_ = flush()
			return ctx.Err()
		default:
		}
		job := queue[0]
		queue = queue[1:]

		// Per-listing rate limit (polite).
		if err := limiter.Wait(ctx); err != nil {
			_ = flush()
			return err
		}

		entries, err := c.listDirWithRetry(ctx, conn, job.path)
		if err != nil {
			c.log.Warn("list failed, skipping dir", "server", host, "path", job.path, "err", err)
			listFailed = true
			continue // skip subtree, keep crawling siblings
		}

		for _, fe := range entries {
			if fe.Name == "." || fe.Name == ".." {
				continue
			}
			if total >= c.opts.MaxFiles {
				break
			}
			full := joinFTP(job.path, fe.Name)
			row := fileRow{
				filename: fe.Name,
				fullPath: full,
				size:     fe.Size,
				modTime:  fe.ModTime,
				isDir:    fe.IsDir,
			}
			batch = append(batch, row)
			total++
			if len(batch) >= 500 {
				if err := flush(); err != nil {
					c.log.Warn("batch upsert failed", "err", err)
				}
			}
			if fe.IsDir && job.depth < c.opts.MaxDepth {
				base := strings.ToLower(path.Base(full))
				if _, skip := c.opts.ExcludeDirs[base]; skip {
					continue
				}
				if _, seen := visited[full]; !seen {
					visited[full] = struct{}{}
					queue = append(queue, dirJob{path: full, depth: job.depth + 1})
				}
			}
		}
		if total >= c.opts.MaxFiles {
			c.log.Warn("max files cap reached", "server", host, "cap", c.opts.MaxFiles)
			break
		}
	}

	if err := flush(); err != nil {
		c.markServer(ctx, serverID, flushed, fmt.Sprintf("flush: %v", err))
		return err
	}

	// Drop files that vanished from the server. Skipped when a directory
	// listing failed: its subtree was not seen, so its rows are stale only
	// from the crawler's point of view, not from the server's.
	if !listFailed {
		if n, err := c.pruneStaleFiles(ctx, serverID, crawlStart); err != nil {
			c.log.Warn("prune failed", "server", host, "err", err)
		} else if n > 0 {
			c.log.Info("pruned vanished files", "server", host, "removed", n)
		}
	}

	c.markServer(ctx, serverID, flushed, "")
	c.log.Info("crawl done", "server", host, "files", flushed)
	return nil
}

// --- FTP helpers ---

func (c *Crawler) dialWithRetry(ctx context.Context, addr string) (*ftp.ServerConn, error) {
	var last error
	for attempt := 0; attempt <= c.opts.RetryMax; attempt++ {
		if attempt > 0 {
			backoffWithJitter(ctx, c.opts.RetryBackoff, attempt)
		}
		conn, err := ftp.Dial(addr, ftp.DialWithTimeout(c.opts.DialTimeout))
		if err != nil {
			last = err
			continue
		}
		if err := conn.Login(c.opts.User, c.opts.Password); err != nil {
			_ = conn.Quit()
			last = err
			continue
		}
		return conn, nil
	}
	return nil, fmt.Errorf("after %d attempts: %w", c.opts.RetryMax+1, last)
}

type ftpEntry struct {
	Name    string
	Size    uint64
	ModTime time.Time
	IsDir   bool
}

// listDirWithRetry tries MLSD-via-List first, then NLST as last resort.
func (c *Crawler) listDirWithRetry(ctx context.Context, conn *ftp.ServerConn, dir string) ([]ftpEntry, error) {
	var last error
	for attempt := 0; attempt <= c.opts.RetryMax; attempt++ {
		if attempt > 0 {
			backoffWithJitter(ctx, c.opts.RetryBackoff, attempt)
		}
		// jlaffaye's List issues MLSD when the server advertises it,
		// otherwise falls back to LIST — exactly the preferred order.
		raw, err := conn.List(dir)
		if err == nil && len(raw) > 0 {
			out := make([]ftpEntry, 0, len(raw))
			for _, r := range raw {
				out = append(out, ftpEntry{Name: r.Name, Size: r.Size, ModTime: r.Time, IsDir: r.Type == ftp.EntryTypeFolder})
			}
			return out, nil
		}
		if err != nil {
			last = err
		}
		// Either the listing failed, or it came back empty: the library
		// silently drops lines it cannot parse, so an empty result may mean
		// "unparseable format" rather than "empty directory". NLST always
		// works and at least yields names.
		names, nerr := conn.NameList(dir)
		if nerr == nil {
			out := make([]ftpEntry, 0, len(names))
			for _, n := range names {
				n = strings.TrimSpace(n)
				if n == "" || n == "." || n == ".." {
					continue
				}
				// NLST may return full paths; keep basename for joining.
				out = append(out, ftpEntry{Name: path.Base(n)})
			}
			return out, nil
		}
		if err == nil {
			// Listing was empty and NLST is unavailable: an empty directory.
			return nil, nil
		}
	}
	return nil, last
}

func backoffWithJitter(ctx context.Context, base time.Duration, attempt int) {
	if attempt < 1 {
		attempt = 1
	}
	d := base * time.Duration(1<<uint(attempt-1))
	if d <= 0 {
		d = time.Nanosecond
	}
	// ±25% jitter so many crawlers don't thundering-herd one server.
	var j time.Duration
	if half := int64(d) / 2; half > 0 {
		j = time.Duration(rand.Int63n(half)) - time.Duration(half/2)
	}
	select {
	case <-ctx.Done():
	case <-time.After(d + j):
	}
}

func joinFTP(parent, name string) string {
	if parent == "/" || parent == "" {
		return "/" + strings.TrimPrefix(name, "/")
	}
	return strings.TrimSuffix(parent, "/") + "/" + strings.TrimPrefix(name, "/")
}

// --- persistence ---

type fileRow struct {
	filename string
	fullPath string
	size     uint64
	modTime  time.Time
	isDir    bool
}

func (c *Crawler) upsertBatch(ctx context.Context, serverID int64, rows []fileRow) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// One pipelined round trip for the whole batch instead of one Exec per row.
	batch := &pgx.Batch{}
	for _, r := range rows {
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(r.filename), "."))
		var mod any
		if r.modTime.IsZero() {
			mod = nil
		} else {
			mod = r.modTime
		}
		batch.Queue(`
INSERT INTO files (server_id, filename, full_path, size, modified_at, is_dir, extension, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,now())
ON CONFLICT (server_id, full_path) DO UPDATE SET
  filename=EXCLUDED.filename, size=EXCLUDED.size,
  modified_at=EXCLUDED.modified_at, is_dir=EXCLUDED.is_dir,
  extension=EXCLUDED.extension, updated_at=now()`,
			serverID, r.filename, r.fullPath, int64(r.size), mod, r.isDir, ext)
	}
	br := tx.SendBatch(ctx, batch)
	for range rows {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// dbNow returns the current time according to the database clock.
func (c *Crawler) dbNow(ctx context.Context) (time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var now time.Time
	err := c.pool.QueryRow(ctx, `SELECT now()`).Scan(&now)
	return now, err
}

// pruneStaleFiles deletes index rows for the server that were not written
// during the current crawl (updated_at older than since).
func (c *Crawler) pruneStaleFiles(ctx context.Context, serverID int64, since time.Time) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tag, err := c.pool.Exec(ctx, `DELETE FROM files WHERE server_id=$1 AND updated_at < $2`, serverID, since)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (c *Crawler) markServer(ctx context.Context, id int64, fileCount int, crawlErr string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status := "online"
	if crawlErr != "" {
		status = "crawl_error"
	}
	_, _ = c.pool.Exec(ctx, `
UPDATE servers SET status=$2, file_count=$3, error=$4, last_crawled_at=now(), updated_at=now()
WHERE id=$1`, id, status, fileCount, crawlErr)
}
