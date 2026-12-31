package webserver

import (
	"embed"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"net/http"
)

//go:embed static/*
var staticFiles embed.FS

type Server struct{ db *db.DB }

// NewHandler returns the web editor of a database for a loopback address.
func NewHandler(database *db.DB) http.Handler {
	server, mux := &Server{db: database}, http.NewServeMux()
	for pattern, serve := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { serve(server, w, r) })
	}
	return localOnly(mux)
}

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
	Labels     []string   `json:"labels"`
	Properties properties `json:"properties"`
}

type relationshipRequest struct {
	Start      any        `json:"start"`
	End        any        `json:"end"`
	Type       string     `json:"type"`
	Properties properties `json:"properties"`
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
	Query  string     `json:"query"`
	Params properties `json:"params"`
	Offset int        `json:"offset"`
	Limit  int        `json:"limit"`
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

// routes has what the editor serves. docs/http-api.md describes those of /api.
var routes = map[string]func(*Server, http.ResponseWriter, *http.Request){
	"GET /{$}":                                  asset("index.html", "text/html; charset=utf-8"),
	"GET /app.js":                               asset("app.js", "text/javascript; charset=utf-8"),
	"GET /app.css":                              asset("app.css", "text/css; charset=utf-8"),
	"GET /layout.worker.js":                     asset("layout.worker.js", "text/javascript; charset=utf-8"),
	"GET /brand/grafqlite-logo-light.png":       asset("brand/grafqlite-logo-light.png", "image/png"),
	"GET /brand/grafqlite-logo-dark.png":        asset("brand/grafqlite-logo-dark.png", "image/png"),
	"GET /brand/grafqlite-logo-transparent.png": asset("brand/grafqlite-logo-transparent.png", "image/png"),
	"GET /brand/grafqlite-mark.png":             asset("brand/grafqlite-mark.png", "image/png"),

	"POST /api/query":                (*Server).query,
	"GET /api/overview":              (*Server).overview,
	"GET /api/schema":                (*Server).schema,
	"GET /api/manual":                (*Server).readManual,
	"PUT /api/manual":                (*Server).saveManual,
	"GET /api/graph":                 (*Server).graph,
	"GET /api/explore":               (*Server).explore,
	"GET /api/connected":             (*Server).connected,
	"GET /api/neighbors":             (*Server).neighbors,
	"POST /api/nodes":                (*Server).createNode,
	"PATCH /api/nodes/{id}":          (*Server).updateNode,
	"DELETE /api/nodes/{id}":         (*Server).deleteNode,
	"POST /api/relationships":        (*Server).createRelationship,
	"PATCH /api/relationships/{id}":  (*Server).updateRelationship,
	"DELETE /api/relationships/{id}": (*Server).deleteRelationship,
}

func asset(name, contentType string) func(*Server, http.ResponseWriter, *http.Request) {
	return func(s *Server, w http.ResponseWriter, _ *http.Request) { s.serveAsset(w, name, contentType) }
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
