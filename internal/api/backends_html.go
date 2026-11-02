package api

import (
	"net/http"

	"github.com/nsilverman/archivist/internal/models"
)

// listBackendsHTML handles GET /api/v1/backends/html
func (s *Server) listBackendsHTML(w http.ResponseWriter, r *http.Request) {
	backends := s.config.GetBackends()
	s.htmlResponse(w, "backends_list.html", backends)
}

// createBackendFormHTML handles GET /api/v1/backends/form/create
func (s *Server) createBackendFormHTML(w http.ResponseWriter, r *http.Request) {
	s.htmlResponse(w, "backend_form.html", map[string]any{
		"Backend": &models.Backend{Type: "local", Enabled: true},
		"Edit":    false,
	})
}

// editBackendFormHTML handles GET /api/v1/backends/form/edit/{id}
func (s *Server) editBackendFormHTML(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	backend, err := s.config.GetBackend(id)
	if err != nil {
		http.Error(w, "Backend not found", http.StatusNotFound)
		return
	}

	// The form only needs to know which secrets are set, never their values.
	backend.Config = maskSensitiveFields(backend.Config)

	s.htmlResponse(w, "backend_form.html", map[string]any{
		"Backend": backend,
		"Edit":    true,
	})
}
