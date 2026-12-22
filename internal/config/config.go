package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime configuration. Everything is sourced from
// environment variables so the binary runs unchanged in Docker/K8s.
// Prefix: none, plain names (DB_DSN, HTTP_ADDR, ...) for brevity.
type Config struct {
	// Postgres DSN, e.g. postgres://user:pass@db:5432/ftpsearch?sslmode=disable
	DatabaseURL string
	HTTPAddr    string

	// Discovery
	DiscoveryWorkers int
	DiscoveryTimeout time.Duration
	FTPUser          string
	FTPPassword      string

	// Crawler politeness knobs
	CrawlerWorkers   int
	RateLimitRPS     float64 // per-server requests per second
	RateBurst        int
	MaxDepth         int
	MaxFilesPerServe int
	FTPTimeout       time.Duration
	RetryMax         int
	RetryBaseBackoff time.Duration
	ExcludeDirs      []string // dir names to skip (e.g. /proc lookalikes, huge archives)

	// Scheduler
	CrawlInterval time.Duration // re-crawl servers older than this
}

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getenvInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return n
}

func getenvFloat(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return def
	}
	return f
}

func getenvDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return def
	}
	return d
}

// Load reads configuration from the environment, applying sane production defaults.
func Load() (*Config, error) {
	c := &Config{
		DatabaseURL:      getenv("DB_DSN", "postgres://ftp:ftp@localhost:5432/ftpsearch?sslmode=disable"),
		HTTPAddr:         getenv("HTTP_ADDR", ":8080"),
		DiscoveryWorkers: getenvInt("DISCOVERY_WORKERS", 50),
		DiscoveryTimeout: getenvDuration("DISCOVERY_TIMEOUT", 5*time.Second),
		FTPUser:          getenv("FTP_USER", "anonymous"),
		FTPPassword:      getenv("FTP_PASSWORD", "anonymous@"),
		CrawlerWorkers:   getenvInt("CRAWLER_WORKERS", 5),
		RateLimitRPS:     getenvFloat("RATE_LIMIT_RPS", 1.0), // 1 dir listing / sec / server = polite
		RateBurst:        getenvInt("RATE_BURST", 2),
		MaxDepth:         getenvInt("CRAWL_MAX_DEPTH", 12),
		MaxFilesPerServe: getenvInt("CRAWL_MAX_FILES", 200_000),
		FTPTimeout:       getenvDuration("FTP_TIMEOUT", 15*time.Second),
		RetryMax:         getenvInt("CRAWL_RETRY_MAX", 3),
		RetryBaseBackoff: getenvDuration("CRAWL_RETRY_BACKOFF", 2*time.Second),
		CrawlInterval:    getenvDuration("CRAWL_INTERVAL", 24*time.Hour),
		ExcludeDirs: strings.Split(
			getenv("CRAWL_EXCLUDE_DIRS", ".snapshot,.zfs"),
			",",
		),
	}
	if c.DiscoveryWorkers < 1 {
		c.DiscoveryWorkers = 1
	}
	if c.CrawlerWorkers < 1 {
		c.CrawlerWorkers = 1
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DB_DSN is required")
	}
	return c, nil
}
