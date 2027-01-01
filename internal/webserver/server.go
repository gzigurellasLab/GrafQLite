package webserver

import (
	"embed"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"net/http"
	"strings"
)

//go:embed static/*
var staticFiles embed.FS

type Server struct{ db *db.DB }

// NewHandler returns the web editor of a database for a loopback address.
func NewHandler(database *db.DB) http.Handler { return localOnly(&Server{db: database}) }

type graphResponse struct {
	Nodes         []nodeResponse `json:"nodes"`
	Relationships []relResponse  `json:"relationships"`
}

type nodeResponse struct {
	ID         string         `json:"id"`
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

type relResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Start      string         `json:"start"`
	End        string         `json:"end"`
	Properties map[string]any `json:"properties"`
}

type nodeRequest struct {
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

type relationshipRequest struct {
	Start      any            `json:"start"`
	End        any            `json:"end"`
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
}

type overviewResponse struct {
	Nodes         int          `json:"nodes"`
	Relationships int          `json:"relationships"`
	Labels        []schemaItem `json:"labels"`
	Types         []schemaItem `json:"types"`
	ReadOnly      bool         `json:"readOnly"`
}

type schemaItem struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type queryRequest struct {
	Query  string         `json:"query"`
	Params map[string]any `json:"params"`
	Offset int            `json:"offset"`
	Limit  int            `json:"limit"`
}

type queryResponse struct {
	Columns     []string      `json:"columns"`
	Rows        [][]any       `json:"rows"`
	Graph       graphResponse `json:"graph"`
	DurationMS  int64         `json:"durationMs"`
	Offset      int           `json:"offset"`
	Limit       int           `json:"limit"`
	TotalRows   int           `json:"totalRows"`
	HasMore     bool          `json:"hasMore"`
	CanPage     bool          `json:"canPage"`
	ServerLimit int           `json:"serverLimit"`
	Truncated   bool          `json:"truncated"`
	Mutated     bool          `json:"mutated"`
}

type manualDocument struct {
	Version       int                        `json:"version"`
	Labels        map[string]manualLabelDoc  `json:"labels"`
	Relationships map[string]manualEntityDoc `json:"relationships"`
}

type manualLabelDoc struct {
	Description string                    `json:"description,omitempty"`
	Fields      map[string]manualFieldDoc `json:"fields,omitempty"`
}

type manualEntityDoc struct {
	Description string                    `json:"description,omitempty"`
	Fields      map[string]manualFieldDoc `json:"fields,omitempty"`
}

type manualFieldDoc struct {
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Example     string `json:"example,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Deprecated  bool   `json:"deprecated,omitempty"`
}

type schemaResponse struct {
	Observed db.ObservedSchema `json:"observed"`
	Manual   manualDocument    `json:"manual"`
}

const (
	defaultPageSize      = 50
	maxPageSize          = 500
	connectedPageSize    = 200
	maxConnectedPageSize = 500
	maxQueryRows         = 1000
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "index.html", "text/html; charset=utf-8")
	case r.URL.Path == "/app.js":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "app.js", "text/javascript; charset=utf-8")
	case r.URL.Path == "/app.css":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "app.css", "text/css; charset=utf-8")
	case r.URL.Path == "/layout.worker.js":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "layout.worker.js", "text/javascript; charset=utf-8")
	case r.URL.Path == "/brand/grafqlite-logo-light.png":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "brand/grafqlite-logo-light.png", "image/png")
	case r.URL.Path == "/brand/grafqlite-logo-dark.png":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "brand/grafqlite-logo-dark.png", "image/png")
	case r.URL.Path == "/brand/grafqlite-logo-transparent.png":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "brand/grafqlite-logo-transparent.png", "image/png")
	case r.URL.Path == "/brand/grafqlite-mark.png":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "brand/grafqlite-mark.png", "image/png")
	case r.URL.Path == "/api/graph":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		value, err := s.snapshot()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, value)
	case r.URL.Path == "/api/overview":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.overview(w)
	case r.URL.Path == "/api/schema":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.schema(w)
	case r.URL.Path == "/api/manual":
		s.manual(w, r)
	case r.URL.Path == "/api/explore":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.explore(w, r)
	case r.URL.Path == "/api/connected":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.connected(w, r)
	case r.URL.Path == "/api/neighbors":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.neighbors(w, r)
	case r.URL.Path == "/api/query":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		s.query(w, r)
	case r.URL.Path == "/api/nodes":
		s.createNode(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/nodes/"):
		s.handleNode(w, r)
	case r.URL.Path == "/api/relationships":
		s.createRelationship(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/relationships/"):
		s.handleRelationship(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveAsset(w http.ResponseWriter, name, contentType string) {
	data, err := staticFiles.ReadFile("static/" + name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("read web asset %s: %w", name, err))
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}
