package config

import (
	"testing"
	"time"
)

// TestLoadDefaults covers the production defaults for an empty environment.
func TestLoadDefaults(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, want :8080", c.HTTPAddr)
	}
	if c.CrawlerWorkers != 5 {
		t.Errorf("CrawlerWorkers = %d, want 5", c.CrawlerWorkers)
	}
	if c.RateLimitRPS != 1.0 {
		t.Errorf("RateLimitRPS = %v, want 1", c.RateLimitRPS)
	}
	if c.MaxDepth != 12 || c.MaxFilesPerServe != 200_000 {
		t.Errorf("depth/files = %d/%d, want 12/200000", c.MaxDepth, c.MaxFilesPerServe)
	}
	if c.CrawlInterval != 24*time.Hour {
		t.Errorf("CrawlInterval = %v, want 24h", c.CrawlInterval)
	}
	if c.FTPUser != "anonymous" {
		t.Errorf("FTPUser = %q, want anonymous", c.FTPUser)
	}
}

// TestLoadIgnoresUnparsableValues covers the fallback to defaults for broken
// environment values instead of failing to boot.
func TestLoadIgnoresUnparsableValues(t *testing.T) {
	t.Setenv("CRAWLER_WORKERS", "not-a-number")
	t.Setenv("RATE_LIMIT_RPS", "fast")
	t.Setenv("CRAWL_INTERVAL", "soon")
	t.Setenv("HTTP_ADDR", ":9090")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.CrawlerWorkers != 5 {
		t.Errorf("CrawlerWorkers = %d, want the default 5", c.CrawlerWorkers)
	}
	if c.RateLimitRPS != 1.0 {
		t.Errorf("RateLimitRPS = %v, want the default 1", c.RateLimitRPS)
	}
	if c.CrawlInterval != 24*time.Hour {
		t.Errorf("CrawlInterval = %v, want the default 24h", c.CrawlInterval)
	}
	if c.HTTPAddr != ":9090" {
		t.Errorf("HTTPAddr = %q, want :9090", c.HTTPAddr)
	}
}

// TestLoadClampsWorkerCounts covers the lower bound on the worker pools.
func TestLoadClampsWorkerCounts(t *testing.T) {
	t.Setenv("CRAWLER_WORKERS", "0")
	t.Setenv("DISCOVERY_WORKERS", "-3")

	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.CrawlerWorkers < 1 {
		t.Errorf("CrawlerWorkers = %d, want >= 1", c.CrawlerWorkers)
	}
	if c.DiscoveryWorkers < 1 {
		t.Errorf("DiscoveryWorkers = %d, want >= 1", c.DiscoveryWorkers)
	}
}
