package api

import (
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nsilverman/archivist/internal/config"
	"github.com/nsilverman/archivist/internal/executor"
	"github.com/nsilverman/archivist/internal/models"
	"github.com/nsilverman/archivist/internal/scheduler"
	"github.com/nsilverman/archivist/internal/storage"
)

// Server represents the HTTP API server
type Server struct {
	config    *config.Manager
	db        *storage.Database
	executor  *executor.Executor
	scheduler *scheduler.Scheduler
	templates map[string]*template.Template
	wsClients map[*websocket.Conn]bool
	wsMu      sync.RWMutex
	upgrader  websocket.Upgrader
	// allowedOrigins holds lowercased host[:port] values accepted in addition
	// to the request's own Host.
	allowedOrigins map[string]bool
	version        string
}

// Response represents a standard API response
type Response struct {
	Success bool       `json:"success"`
	Data    any        `json:"data,omitempty"`
	Error   *ErrorInfo `json:"error,omitempty"`
}

// ErrorInfo represents error information
type ErrorInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// Options configures optional server behaviour.
type Options struct {
	// AllowedOrigins lists extra origins permitted to open a WebSocket, for
	// deployments served under a different host than the browser addresses
	// (e.g. behind a proxy that rewrites Host). Same-origin is always allowed.
	AllowedOrigins []string
	// Version is reported by the health endpoint.
	Version string
}

// NewServer creates a new API server
func NewServer(cfg *config.Manager, db *storage.Database, exec *executor.Executor, sched *scheduler.Scheduler, opts Options) *Server {
	s := &Server{
		config:         cfg,
		db:             db,
		executor:       exec,
		scheduler:      sched,
		templates:      make(map[string]*template.Template),
		wsClients:      make(map[*websocket.Conn]bool),
		allowedOrigins: normalizeOrigins(opts.AllowedOrigins),
		version:        opts.Version,
	}
	s.upgrader = websocket.Upgrader{CheckOrigin: s.checkOrigin}

	// Initialize templates
	if err := s.initTemplates(); err != nil {
		log.Fatalf("Failed to initialize templates: %v", err)
	}

	// Set executor's progress broadcaster
	exec.SetProgressBroadcaster(s)

	return s
}

// initTemplates loads and caches all HTML templates at startup
func (s *Server) initTemplates() error {
	templateFiles := []string{
		"backends_list.html",
		"task_dry_run.html",
		"tasks_list.html",
		"dashboard.html",
		"executions_list.html",
		"file_browser.html",
		"task_form.html",
		"backend_form.html",
	}

	for _, tmplName := range templateFiles {
		tmplPath := filepath.Join("web", "templates", tmplName)
		tmpl, err := template.New(tmplName).Funcs(templateFuncs).ParseFiles(tmplPath)
		if err != nil {
			return err
		}
		s.templates[tmplName] = tmpl
	}

	log.Printf("Cached %d templates at startup", len(s.templates))
	return nil
}

// Router returns the HTTP handler
func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()

	// Tasks HTML
	mux.HandleFunc("GET /api/v1/tasks/html", s.listTasksHTML)
	mux.HandleFunc("GET /api/v1/tasks/form/create", s.createTaskFormHTML)
	mux.HandleFunc("GET /api/v1/tasks/form/edit/{id}", s.editTaskFormHTML)

	// Backends HTML
	mux.HandleFunc("GET /api/v1/backends/html", s.listBackendsHTML)
	mux.HandleFunc("GET /api/v1/backends/form/create", s.createBackendFormHTML)
	mux.HandleFunc("GET /api/v1/backends/form/edit/{id}", s.editBackendFormHTML)

	// Executions HTML
	mux.HandleFunc("GET /api/v1/executions/html", s.listExecutionsHTML)

	// Dashboard HTML
	mux.HandleFunc("GET /api/v1/dashboard/html", s.dashboardHTML)

	// Sources HTML (file browser)
	mux.HandleFunc("GET /api/v1/sources/html", s.listSourcesHTML)

	// Tasks (JSON API)
	mux.HandleFunc("GET /api/v1/tasks", s.listTasks)
	mux.HandleFunc("POST /api/v1/tasks", s.createTask)
	mux.HandleFunc("POST /api/v1/tasks/{id}/dry-run", s.dryRunTaskHTML)
	mux.HandleFunc("POST /api/v1/tasks/{id}/execute", s.executeTask)
	mux.HandleFunc("POST /api/v1/tasks/{id}/enable", s.enableTask)
	mux.HandleFunc("POST /api/v1/tasks/{id}/disable", s.disableTask)
	mux.HandleFunc("GET /api/v1/tasks/{id}", s.getTask)
	mux.HandleFunc("PUT /api/v1/tasks/{id}", s.updateTask)
	mux.HandleFunc("DELETE /api/v1/tasks/{id}", s.deleteTask)

	// Backends (JSON API)
	mux.HandleFunc("GET /api/v1/backends", s.listBackends)
	mux.HandleFunc("POST /api/v1/backends", s.createBackend)
	mux.HandleFunc("POST /api/v1/backends/{id}/test", s.testBackend)
	mux.HandleFunc("GET /api/v1/backends/{id}", s.getBackend)
	mux.HandleFunc("PUT /api/v1/backends/{id}", s.updateBackend)
	mux.HandleFunc("DELETE /api/v1/backends/{id}", s.deleteBackend)

	// Executions (JSON API)
	mux.HandleFunc("GET /api/v1/executions", s.listExecutions)
	mux.HandleFunc("DELETE /api/v1/executions", s.clearHistory)
	mux.HandleFunc("POST /api/v1/executions/{id}/cancel", s.cancelExecution)
	mux.HandleFunc("GET /api/v1/executions/{id}", s.getExecution)

	// Sources
	mux.HandleFunc("GET /api/v1/sources", s.listSources)

	// Configuration
	mux.HandleFunc("GET /api/v1/config", s.getConfig)
	mux.HandleFunc("PUT /api/v1/config/settings", s.updateSettings)

	// System
	mux.HandleFunc("GET /api/v1/system/health", s.healthCheck)
	mux.HandleFunc("GET /api/v1/system/stats", s.systemStats)

	// WebSocket
	mux.HandleFunc("/api/v1/ws/progress", s.handleWebSocket)

	// Serve static files
	fs := http.FileServer(http.Dir("./web/static"))
	mux.Handle("GET /css/", fs)
	mux.Handle("GET /js/", fs)

	// Serve index.html at root
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "./web/static/index.html")
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("%s %s", r.Method, r.URL.Path)
		mux.ServeHTTP(w, r)
	})
}

// normalizeOrigins turns configured origins ("https://host:8080", "host:8080")
// into the bare lowercased host[:port] form used for comparison.
func normalizeOrigins(origins []string) map[string]bool {
	out := make(map[string]bool, len(origins))
	for _, origin := range origins {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		if host, ok := originHost(origin); ok {
			out[host] = true
		} else {
			out[strings.ToLower(origin)] = true
		}
	}
	return out
}

// originHost extracts the lowercased host[:port] from an origin URL.
func originHost(origin string) (string, bool) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Host), true
}

// checkOrigin rejects cross-origin WebSocket upgrades. Without it any page a
// LAN browser visits can open the progress stream and read task names, source
// paths and sizes, because browsers do not apply the same-origin policy to
// WebSocket connections.
func (s *Server) checkOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		// Non-browser clients (curl, scripts) send no Origin header. They are
		// not subject to the attack this guards against.
		return true
	}

	host, ok := originHost(origin)
	if !ok {
		return false
	}
	if host == strings.ToLower(r.Host) {
		return true
	}
	if s.allowedOrigins[host] {
		return true
	}

	log.Printf("rejected WebSocket upgrade from origin %q (host %q)", origin, r.Host)
	return false
}

// wsWriteTimeout bounds each progress write. Broadcasts run under wsMu on the
// executor's goroutines, so one stalled client would otherwise stall backups.
const wsWriteTimeout = 10 * time.Second

// BroadcastProgress implements executor.ProgressBroadcaster.
// Uses an exclusive lock so concurrent task goroutines cannot write to the
// same WebSocket connection simultaneously (gorilla/websocket requires
// serialised writers).
func (s *Server) BroadcastProgress(event models.ProgressEvent) {
	s.wsMu.Lock()
	defer s.wsMu.Unlock()

	var failed []*websocket.Conn
	for client := range s.wsClients {
		if err := client.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
			failed = append(failed, client)
			continue
		}
		if err := client.WriteJSON(event); err != nil {
			failed = append(failed, client)
		}
	}
	for _, client := range failed {
		delete(s.wsClients, client)
		if err := client.Close(); err != nil {
			log.Printf("Error closing failed WebSocket client: %v", err)
		}
	}
}

// handleWebSocket handles WebSocket connections
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	s.wsMu.Lock()
	s.wsClients[conn] = true
	s.wsMu.Unlock()

	defer func() {
		s.wsMu.Lock()
		delete(s.wsClients, conn)
		s.wsMu.Unlock()
		if err := conn.Close(); err != nil {
			log.Printf("Error closing WebSocket connection: %v", err)
		}
	}()

	// Keep connection alive and handle client messages if needed
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
	}
}

// Helper functions
func (s *Server) success(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(Response{Success: true, Data: data}); err != nil {
		log.Printf("Error encoding success response: %v", err)
	}
}

// notify sets HX-Trigger so htmx fires the named events once the response
// lands, plus a success toast when message is non-empty. Browsers decode
// header values as Latin-1, so messages must stay ASCII.
func notify(w http.ResponseWriter, message string, events ...string) {
	trigger := make(map[string]any, len(events)+1)
	for _, event := range events {
		trigger[event] = struct{}{}
	}
	if message != "" {
		trigger["toast"] = map[string]string{"message": message, "type": "success"}
	}
	header, _ := json.Marshal(trigger)
	w.Header().Set("HX-Trigger", string(header))
}

func (s *Server) error(w http.ResponseWriter, code string, message string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(Response{
		Success: false,
		Error: &ErrorInfo{
			Code:    code,
			Message: message,
		},
	}); err != nil {
		log.Printf("Error encoding error response: %v", err)
	}
}

// Health check
func (s *Server) healthCheck(w http.ResponseWriter, r *http.Request) {
	s.success(w, map[string]any{
		"status":  "healthy",
		"version": s.version,
	})
}

// System stats
func (s *Server) systemStats(w http.ResponseWriter, r *http.Request) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	tasks := s.config.GetTasks()
	backends := s.config.GetBackends()

	enabledTasks := 0
	for _, task := range tasks {
		if task.Enabled {
			enabledTasks++
		}
	}

	enabledBackends := 0
	for _, backend := range backends {
		if backend.Enabled {
			enabledBackends++
		}
	}

	// Get execution statistics from database
	executionStats, err := s.db.GetExecutionStats()
	if err != nil {
		s.error(w, "STATS_ERROR", "Failed to get execution stats", http.StatusInternalServerError)
		return
	}

	stats := models.SystemStats{
		Tasks: models.TasksStats{
			Total:    len(tasks),
			Enabled:  enabledTasks,
			Disabled: len(tasks) - enabledTasks,
		},
		Backends: models.BackendsStats{
			Total:    len(backends),
			Enabled:  enabledBackends,
			Disabled: len(backends) - enabledBackends,
		},
		Executions: *executionStats,
		System: models.SystemInfo{
			MemoryUsed:  int64(m.Alloc),
			MemoryTotal: int64(m.Sys),
			Goroutines:  runtime.NumGoroutine(),
		},
	}

	s.success(w, stats)
}
