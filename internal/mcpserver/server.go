// Package mcpserver exposes shamela-engine search, page reading, scholarly
// filtering, and citation tools over MCP stdio and Streamable HTTP.
package mcpserver

import (
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

// Dependencies holds shared runtime services for MCP tool handlers.
type Dependencies struct {
	Store    *store.Store
	Searcher *hybrid.Searcher
	Version  string
}

// NewServer constructs an MCP Server with all 12 shamela-engine tools registered.
func NewServer(deps Dependencies) *mcp.Server {
	version := deps.Version
	if version == "" {
		version = "dev"
	}
	if deps.Searcher == nil {
		deps.Searcher = &hybrid.Searcher{Store: deps.Store}
	}
	server := mcp.NewServer(
		&mcp.Implementation{
			Name:    "shamela-engine",
			Version: version,
		},
		&mcp.ServerOptions{
			Instructions: "Headless Al-Maktaba al-Shamela & Quran search engine. Every search hit, page record, and citation returns a canonical URI (shamela:<book_id>:<vol>:<page> or quran:<surah>:<ayah>).",
		},
	)
	registerTools(server, deps)
	return server
}

// NewHTTPHandler returns an http.Handler serving Streamable HTTP MCP on endpoint (default /mcp).
func NewHTTPHandler(server *mcp.Server, endpoint string) http.Handler {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = "/mcp"
	}
	mcpHandler := mcp.NewStreamableHTTPHandler(
		func(_ *http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			Stateless:           true,
			MaxRequestBodyBytes: 4 * 1024 * 1024,
		},
	)
	mux := http.NewServeMux()
	mux.Handle(endpoint, mcpHandler)
	return mux
}
