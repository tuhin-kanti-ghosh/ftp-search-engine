package scheduler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/example/ftp-search-engine/internal/testutil"
)

// TestFetchDueSkipsOfflineServers covers the blocklist contract: a server
// whose status is 'offline' is never re-crawled, even when it is overdue.
func TestFetchDueSkipsOfflineServers(t *testing.T) {
	pool := testutil.Pool(t)
	testutil.Reset(t, pool)
	ctx := context.Background()

	old := time.Now().Add(-48 * time.Hour)
	recent := time.Now().Add(-time.Hour)
	rows := []struct {
		host    string
		status  string
		crawled time.Time
	}{
		{"due.online.test", "online", old},
		{"due.offline.test", "offline", old},
		{"recent.online.test", "online", recent},
	}
	for _, r := range rows {
		if _, err := pool.Exec(ctx,
			`INSERT INTO servers (host, port, status, last_crawled_at) VALUES ($1, 21, $2, $3)`,
			r.host, r.status, r.crawled); err != nil {
			t.Fatalf("insert server %s: %v", r.host, err)
		}
	}

	s := New(pool, nil, 1, 24*time.Hour, slog.Default())
	due, err := s.fetchDue(ctx, 100)
	if err != nil {
		t.Fatalf("fetchDue: %v", err)
	}

	got := map[string]bool{}
	for _, d := range due {
		got[d.host] = true
	}
	if got["due.offline.test"] {
		t.Errorf("offline server was returned as due; hosts=%v", got)
	}
	if !got["due.online.test"] {
		t.Errorf("overdue online server missing from due set; hosts=%v", got)
	}
	if got["recent.online.test"] {
		t.Errorf("recently crawled server was returned as due; hosts=%v", got)
	}
}
