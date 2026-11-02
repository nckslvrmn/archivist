package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nsilverman/archivist/internal/backend"
	"github.com/nsilverman/archivist/internal/config"
	"github.com/nsilverman/archivist/internal/models"
)

// listBackends handles GET /api/v1/backends
func (s *Server) listBackends(w http.ResponseWriter, r *http.Request) {
	backends := s.config.GetBackends()

	// Mask sensitive fields
	for i := range backends {
		backends[i].Config = maskSensitiveFields(backends[i].Config)
	}

	s.success(w, backends)
}

// getBackend handles GET /api/v1/backends/{id}
func (s *Server) getBackend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	backend, err := s.config.GetBackend(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Backend not found", http.StatusNotFound)
		return
	}

	// Mask sensitive fields
	backend.Config = maskSensitiveFields(backend.Config)

	s.success(w, backend)
}

// createBackend handles POST /api/v1/backends
func (s *Server) createBackend(w http.ResponseWriter, r *http.Request) {
	// Parse form data
	if err := r.ParseForm(); err != nil {
		s.error(w, "VALIDATION_ERROR", "Invalid request body", http.StatusBadRequest)
		return
	}

	backendData := backendFromForm(r)

	// Validate required fields
	if backendData.Type == "" {
		s.error(w, "VALIDATION_ERROR", "Backend type is required", http.StatusBadRequest)
		return
	}
	if backendData.Name == "" {
		s.error(w, "VALIDATION_ERROR", "Backend name is required", http.StatusBadRequest)
		return
	}

	// Add backend
	if err := s.config.AddBackend(&backendData); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Mask sensitive fields in response
	backendData.Config = maskSensitiveFields(backendData.Config)

	notify(w, "Backend created", "backendUpdated", "closeModal")
	s.success(w, backendData)
}

// updateBackend handles PUT /api/v1/backends/{id}
func (s *Server) updateBackend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Get existing backend to preserve masked sensitive fields
	existing, err := s.config.GetBackend(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Backend not found", http.StatusNotFound)
		return
	}

	// Parse form data
	if err := r.ParseForm(); err != nil {
		s.error(w, "VALIDATION_ERROR", "Invalid request body", http.StatusBadRequest)
		return
	}

	backendData := backendFromForm(r)
	// The type is fixed at creation; the edit form does not submit it.
	backendData.Type = existing.Type

	if backendData.Name == "" {
		s.error(w, "VALIDATION_ERROR", "Backend name is required", http.StatusBadRequest)
		return
	}

	// Merge config, preserving original values for masked fields
	backendData.Config = unmaskSensitiveFields(backendData.Config, existing.Config)

	// Update backend
	if err := s.config.UpdateBackend(id, &backendData); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Mask sensitive fields in response
	backendData.Config = maskSensitiveFields(backendData.Config)

	notify(w, "Backend updated", "backendUpdated", "closeModal")
	s.success(w, backendData)
}

// backendFromForm maps the backend form onto a Backend. Config fields arrive
// prefixed with config_; empty values are dropped.
func backendFromForm(r *http.Request) models.Backend {
	b := models.Backend{
		Name:    r.FormValue("name"),
		Type:    r.FormValue("type"),
		Enabled: r.FormValue("enabled") == "true",
		Config:  make(map[string]any),
	}
	for key, values := range r.Form {
		if configKey, ok := strings.CutPrefix(key, "config_"); ok && configKey != "" && values[0] != "" {
			b.Config[configKey] = values[0]
		}
	}
	return b
}

// deleteBackend handles DELETE /api/v1/backends/{id}
func (s *Server) deleteBackend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := s.config.DeleteBackend(id); err != nil {
		if errors.Is(err, config.ErrBackendInUse) {
			s.error(w, "BACKEND_IN_USE", err.Error(), http.StatusConflict)
		} else {
			s.error(w, "NOT_FOUND", "Backend not found", http.StatusNotFound)
		}
		return
	}

	notify(w, "Backend deleted", "backendUpdated")
	s.success(w, map[string]string{"message": "Backend deleted successfully"})
}

// testBackend handles POST /api/v1/backends/{id}/test
func (s *Server) testBackend(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	backendCfg, err := s.config.GetBackend(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Backend not found", http.StatusNotFound)
		return
	}

	recordTest := func(status string) {
		now := time.Now()
		backendCfg.LastTest = &now
		backendCfg.LastTestStatus = status
		if err := s.config.UpdateBackend(id, backendCfg); err != nil {
			log.Printf("Warning: failed to update backend test status: %v", err)
		}
		notify(w, "", "backendUpdated")
	}

	// Create backend instance
	start := time.Now()
	backendInstance, err := backend.Factory(backendCfg, s.config)
	if err != nil {
		recordTest("failed")
		s.error(w, "CONNECTION_FAILED", err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() {
		if err := backendInstance.Close(); err != nil {
			log.Printf("Error closing backend instance: %v", err)
		}
	}()

	// Test connection
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	if err := backendInstance.Test(); err != nil {
		recordTest("failed")
		s.error(w, "CONNECTION_FAILED", err.Error(), http.StatusInternalServerError)
		return
	}

	latency := time.Since(start).Milliseconds()

	// Get storage usage
	usage, _ := backendInstance.GetUsage(ctx)

	recordTest("success")
	notify(w, fmt.Sprintf("Connection successful (%d ms)", latency), "backendUpdated")

	result := map[string]any{
		"status":     "success",
		"message":    "Connection successful",
		"latency_ms": latency,
	}

	if usage != nil {
		result["storage_usage"] = usage
	}

	s.success(w, result)
}

// sensitiveFields are backend config keys that hold credentials. They are
// masked in API responses and never rendered back into edit forms.
var sensitiveFields = []string{"access_key_id", "secret_access_key", "account_key", "application_key", "credentials_json", "refresh_token", "sas_token", "connection_string"}

// maskSensitiveFields masks sensitive configuration values
func maskSensitiveFields(config map[string]any) map[string]any {
	masked := make(map[string]any)
	for k, v := range config {
		switch {
		case slices.Contains(sensitiveFields, k):
			if str, ok := v.(string); ok && len(str) > 0 {
				// Show first 3 chars if available, otherwise just ***
				if len(str) > 4 {
					masked[k] = str[:3] + "***"
				} else {
					masked[k] = "***"
				}
			} else {
				masked[k] = ""
			}
		default:
			masked[k] = v
		}
	}
	return masked
}

// unmaskSensitiveFields restores original sensitive values when the new value
// is blank, absent or masked, so an edit form left empty keeps the secret.
func unmaskSensitiveFields(newConfig, oldConfig map[string]any) map[string]any {
	merged := make(map[string]any)
	maps.Copy(merged, newConfig)

	for _, field := range sensitiveFields {
		if newStr, _ := newConfig[field].(string); newStr != "" && !strings.HasSuffix(newStr, "***") {
			continue
		}
		if oldVal, ok := oldConfig[field]; ok {
			merged[field] = oldVal
		}
	}

	return merged
}
