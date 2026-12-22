package crawler

import (
	"bufio"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeFTPServer is a minimal in-process FTP server used by the crawler tests.
// It speaks just enough of RFC 959/2389/3659 to drive jlaffaye/ftp:
//
//	USER/PASS, FEAT, TYPE, EPSV, PASV, PWD, CWD, LIST, MLSD, NLST, NOOP, QUIT
//
// Listings are served verbatim from the maps below, so a test can hand the
// client a format the library cannot parse (to exercise the fallback path).
type fakeFTPServer struct {
	t    *testing.T
	ln   net.Listener
	addr string

	feats   []string            // FEAT feature names, e.g. {"MLST"}
	listing map[string][]string // path -> raw MLSD/LIST lines
	names   map[string][]string // path -> raw NLST names

	mu     sync.Mutex
	dataLn net.Listener
	closed bool
}

func newFakeFTPServer(t *testing.T, feats []string, listing, names map[string][]string) *fakeFTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	s := &fakeFTPServer{
		t:       t,
		ln:      ln,
		addr:    ln.Addr().String(),
		feats:   feats,
		listing: listing,
		names:   names,
	}
	go s.acceptLoop()
	t.Cleanup(s.Close)
	return s
}

func (s *fakeFTPServer) Addr() (host string, port int) {
	host, portStr, err := net.SplitHostPort(s.addr)
	if err != nil {
		s.t.Fatalf("split addr: %v", err)
	}
	port, _ = strconv.Atoi(portStr)
	return host, port
}

func (s *fakeFTPServer) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	_ = s.ln.Close()
	if s.dataLn != nil {
		_ = s.dataLn.Close()
	}
}

// SetListing replaces the raw listing served for a path.
func (s *fakeFTPServer) SetListing(path string, lines []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listing[path] = lines
}

func (s *fakeFTPServer) listingFor(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listing[path]
}

func (s *fakeFTPServer) namesFor(path string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[path]
}

func (s *fakeFTPServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeFTPServer) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	w := bufio.NewWriter(conn)

	reply := func(format string, args ...any) {
		fmt.Fprintf(w, format+"\r\n", args...)
		_ = w.Flush()
	}

	reply("220 fake ftp ready")

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(cmd) {
		case "USER":
			reply("331 Password required for %s", arg)
		case "PASS":
			reply("230 Login successful")
		case "FEAT":
			fmt.Fprintf(w, "211-Features:\r\n")
			for _, f := range s.feats {
				fmt.Fprintf(w, " %s\r\n", f)
			}
			reply("211 End")
		case "TYPE":
			reply("200 Type set to %s", arg)
		case "SYST":
			reply("215 UNIX Type: L8")
		case "PWD":
			reply("257 \"/\" is the current directory")
		case "CWD":
			reply("250 Directory changed")
		case "EPSV":
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				reply("425 Cannot open data connection")
				continue
			}
			s.mu.Lock()
			if s.dataLn != nil {
				_ = s.dataLn.Close()
			}
			s.dataLn = ln
			s.mu.Unlock()
			port := ln.Addr().(*net.TCPAddr).Port
			reply("229 Entering Extended Passive Mode (|||%d|)", port)
		case "PASV":
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				reply("425 Cannot open data connection")
				continue
			}
			s.mu.Lock()
			if s.dataLn != nil {
				_ = s.dataLn.Close()
			}
			s.dataLn = ln
			s.mu.Unlock()
			p := ln.Addr().(*net.TCPAddr).Port
			reply("227 Entering Passive Mode (127,0,0,1,%d,%d)", p/256, p%256)
		case "LIST", "MLSD", "NLST":
			path := arg
			if path == "" {
				path = "/"
			}
			var data []string
			switch strings.ToUpper(cmd) {
			case "NLST":
				data = s.namesFor(path)
			default:
				data = s.listingFor(path)
			}
			reply("150 Opening data connection")
			s.sendData(data)
			reply("226 Transfer complete")
		case "NOOP":
			reply("200 NOOP ok")
		case "QUIT":
			reply("221 Goodbye")
			return
		default:
			reply("500 Unknown command")
		}
	}
}

// sendData writes the listing over the pending data connection.
func (s *fakeFTPServer) sendData(lines []string) {
	s.mu.Lock()
	ln := s.dataLn
	s.dataLn = nil
	s.mu.Unlock()
	if ln == nil {
		return
	}
	defer ln.Close()

	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	for _, l := range lines {
		fmt.Fprintf(conn, "%s\r\n", l)
	}
}
