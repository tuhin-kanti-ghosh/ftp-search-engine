package discovery

// Package discovery scans IP ranges for publicly reachable FTP servers
// with anonymous login enabled and records them in PostgreSQL.
//
// Politeness: bounded worker pool, per-host dial timeout, single login
// attempt per host, caller-supplied context for cancellation.

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jlaffaye/ftp"
)

// Scanner probes hosts for open FTP + anonymous login.
type Scanner struct {
	pool        *pgxpool.Pool
	workers     int
	dialTimeout time.Duration
	ftpUser     string
	ftpPass     string
	ftpTimeout  time.Duration
	log         *slog.Logger
}

// New creates a Scanner.
func New(pool *pgxpool.Pool, workers int, dialTimeout time.Duration, user, pass string, ftpTimeout time.Duration, log *slog.Logger) *Scanner {
	if log == nil {
		log = slog.Default()
	}
	return &Scanner{pool: pool, workers: workers, dialTimeout: dialTimeout, ftpUser: user, ftpPass: pass, ftpTimeout: ftpTimeout, log: log}
}

// ExpandCIDR returns all usable host IPs in a CIDR. To avoid accidental
// Internet-wide scans it errors out on prefixes smaller than /16
// (i.e. >65k hosts). Callers scanning larger ranges should iterate /24s.
func ExpandCIDR(cidr string) ([]string, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		// Also accept a single IP.
		if ip := net.ParseIP(cidr); ip != nil {
			return []string{ip.String()}, nil
		}
		return nil, fmt.Errorf("invalid CIDR %q: %w", cidr, err)
	}
	ones, _ := ipnet.Mask.Size()
	if ones < 16 {
		return nil, fmt.Errorf("refusing to expand %s: prefix /%d too large (min /16)", cidr, ones)
	}
	var out []string
	for ip := ipnet.IP.Mask(ipnet.Mask); ipnet.Contains(ip); incIP(ip) {
		dup := make(net.IP, len(ip))
		copy(dup, ip)
		// Skip network/broadcast for IPv4 /<31.
		if ones <= 30 {
			if isNetworkOrBroadcast(ipnet, dup) {
				continue
			}
		}
		out = append(out, dup.String())
	}
	return out, nil
}

func incIP(ip net.IP) {
	for j := len(ip) - 1; j >= 0; j-- {
		ip[j]++
		if ip[j] > 0 {
			break
		}
	}
}

func isNetworkOrBroadcast(ipnet *net.IPNet, ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	mask := net.IP(ipnet.Mask).To4()
	network := ipnet.IP.To4()
	broadcast := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		broadcast[i] = network[i] | ^mask[i]
	}
	return ip4.Equal(network) || ip4.Equal(broadcast)
}

// ScanCIDR expands cidr and probes every host with a bounded worker pool.
// Successful anonymous logins are upserted; failures are logged at debug.
func (s *Scanner) ScanCIDR(ctx context.Context, cidr string) (found int, err error) {
	hosts, err := ExpandCIDR(cidr)
	if err != nil {
		return 0, err
	}
	s.log.Info("scanning range", "cidr", cidr, "hosts", len(hosts), "workers", s.workers)

	jobs := make(chan string)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < s.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for host := range jobs {
				select {
				case <-ctx.Done():
					return
				default:
				}
				ok, banner := s.probeHost(host)
				if ok {
					mu.Lock()
					found++
					mu.Unlock()
					if err := s.upsertServer(ctx, host, 21, true, banner); err != nil {
						s.log.Warn("upsert server failed", "host", host, "err", err)
					} else {
						s.log.Info("anonymous FTP found", "host", host)
					}
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, h := range hosts {
			select {
			case <-ctx.Done():
				return
			case jobs <- h:
			}
		}
	}()
	wg.Wait()
	return found, ctx.Err()
}

// probeHost dials port 21 and attempts login. Fast path: TCP connect with
// short timeout before the heavier FTP handshake.
func (s *Scanner) probeHost(host string) (bool, string) {
	addr := net.JoinHostPort(host, "21")
	conn, err := net.DialTimeout("tcp", addr, s.dialTimeout)
	if err != nil {
		return false, ""
	}
	_ = conn.Close()

	c, err := ftp.Dial(addr, ftp.DialWithTimeout(s.ftpTimeout))
	if err != nil {
		return false, ""
	}
	defer func() { _ = c.Quit() }()

	if err := c.Login(s.ftpUser, s.ftpPass); err != nil {
		return false, ""
	}
	return true, ""
}

func (s *Scanner) upsertServer(ctx context.Context, host string, port int, anon bool, banner string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, `
INSERT INTO servers (host, port, anonymous_ok, banner, status, last_seen_at, updated_at)
VALUES ($1,$2,$3,$4,'online',now(),now())
ON CONFLICT (host, port) DO UPDATE SET
  anonymous_ok=EXCLUDED.anonymous_ok,
  banner=EXCLUDED.banner,
  status='online',
  last_seen_at=now(),
  updated_at=now()`, host, port, anon, banner)
	return err
}
