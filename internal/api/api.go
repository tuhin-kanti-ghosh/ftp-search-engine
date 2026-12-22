package api

// Package api exposes the public REST surface using Gin.

import (
	"net/http"
	"strconv"

	"github.com/example/ftp-search-engine/internal/indexer"
	"github.com/gin-gonic/gin"
)

// Server wires HTTP routes to the search index.
type Server struct {
	ix     *indexer.Indexer
	router *gin.Engine
}

func New(ix *indexer.Indexer) *Server {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery(), gin.Logger())
	s := &Server{ix: ix, router: r}
	r.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/stats", s.handleStats)
	r.GET("/search", s.handleSearch)
	return s
}

func (s *Server) Handler() *gin.Engine { return s.router }

// GET /search?q=<query>&page=1&size=20[&dirs=true]
func (s *Server) handleSearch(c *gin.Context) {
	q := c.Query("q")
	if q == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "missing required query param 'q'"})
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	includeDirs := c.Query("dirs") == "true" || c.Query("dirs") == "1"

	resp, err := s.ix.Search(c.Request.Context(), q, page, size, includeDirs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, resp)
}

func (s *Server) handleStats(c *gin.Context) {
	st, err := s.ix.Stats(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, st)
}
