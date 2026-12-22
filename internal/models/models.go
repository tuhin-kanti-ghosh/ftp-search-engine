package models

import "time"

// Server is a discovered FTP server.
type Server struct {
	ID            int64     `json:"id"`
	Host          string    `json:"host"`
	Port          int       `json:"port"`
	AnonymousOK   bool      `json:"anonymous_ok"`
	Banner        string    `json:"banner,omitempty"`
	Status        string    `json:"status"` // pending | online | offline | crawl_error
	FileCount     int64     `json:"file_count"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	LastCrawledAt time.Time `json:"last_crawled_at,omitempty"`
	Error         string    `json:"error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// FileEntry is one crawled file (or directory, IsDir=true).
// Directories are stored too so the UI can browse, but search defaults to files.
type FileEntry struct {
	ID         int64     `json:"id"`
	ServerID   int64     `json:"server_id"`
	Filename   string    `json:"filename"`
	FullPath   string    `json:"path"`
	Size       int64     `json:"size"`
	ModifiedAt time.Time `json:"modified"`
	IsDir      bool      `json:"is_dir"`
	Extension  string    `json:"extension,omitempty"`
}

// SearchResult is what GET /search returns per hit.
type SearchResult struct {
	Filename string    `json:"filename"`
	Path     string    `json:"path"`
	Server   string    `json:"server"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	FTPURL   string    `json:"ftp_url"`
}

// SearchResponse envelopes paginated results.
type SearchResponse struct {
	Query   string         `json:"query"`
	Page    int            `json:"page"`
	Size    int            `json:"size"`
	Total   int64          `json:"total"`
	Results []SearchResult `json:"results"`
}
