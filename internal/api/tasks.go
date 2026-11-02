package api

import (
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/nsilverman/archivist/internal/models"
)

// listTasks handles GET /api/v1/tasks
func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	tasks := s.config.GetTasks()

	// Enrich with stats
	var enrichedTasks []map[string]any
	for _, task := range tasks {
		taskMap := map[string]any{
			"id":               task.ID,
			"name":             task.Name,
			"description":      task.Description,
			"source_path":      task.SourcePath,
			"backend_ids":      task.BackendIDs,
			"schedule":         task.Schedule,
			"archive_options":  task.ArchiveOptions,
			"retention_policy": task.RetentionPolicy,
			"enabled":          task.Enabled,
			"created_at":       task.CreatedAt,
			"updated_at":       task.UpdatedAt,
			"last_run":         task.LastRun,
			"next_run":         task.NextRun,
		}

		// Add stats
		stats, err := s.db.GetTaskStats(task.ID)
		if err == nil {
			taskMap["stats"] = stats
		}

		enrichedTasks = append(enrichedTasks, taskMap)
	}

	s.success(w, enrichedTasks)
}

// getTask handles GET /api/v1/tasks/{id}
func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	task, err := s.config.GetTask(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Task not found", http.StatusNotFound)
		return
	}

	s.success(w, task)
}

// createTask handles POST /api/v1/tasks
func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	// Parse form data
	if err := r.ParseForm(); err != nil {
		s.error(w, "VALIDATION_ERROR", "Invalid request body", http.StatusBadRequest)
		return
	}

	task := taskFromForm(r)
	if msg := validateTask(&task); msg != "" {
		s.error(w, "VALIDATION_ERROR", msg, http.StatusBadRequest)
		return
	}

	// Add task
	if err := s.config.AddTask(&task); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Schedule task if enabled
	if task.Enabled && task.Schedule.Type != "manual" {
		if err := s.scheduler.ScheduleTask(task.ID); err != nil {
			log.Printf("Warning: failed to schedule task %s: %v", task.ID, err)
		}
	}

	notify(w, "Task created", "taskUpdated", "closeModal")
	s.success(w, task)
}

// validateTask returns a message for the first missing required field.
func validateTask(task *models.Task) string {
	switch {
	case task.Name == "":
		return "Task name is required"
	case task.SourcePath == "":
		return "Source path is required"
	case len(task.BackendIDs) == 0:
		return "At least one backend is required"
	}
	return ""
}

// updateTask handles PUT /api/v1/tasks/{id}
func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Parse form data
	if err := r.ParseForm(); err != nil {
		s.error(w, "VALIDATION_ERROR", "Invalid request body", http.StatusBadRequest)
		return
	}

	task := taskFromForm(r)
	if msg := validateTask(&task); msg != "" {
		s.error(w, "VALIDATION_ERROR", msg, http.StatusBadRequest)
		return
	}

	// Update task
	if err := s.config.UpdateTask(id, &task); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Reschedule task
	if err := s.scheduler.ScheduleTask(id); err != nil {
		log.Printf("Warning: failed to reschedule task %s: %v", id, err)
	}

	notify(w, "Task updated", "taskUpdated", "closeModal")
	s.success(w, task)
}

// deleteTask handles DELETE /api/v1/tasks/{id}
func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Check if task is running
	if s.executor.IsRunning(id) {
		s.error(w, "TASK_RUNNING", "Cannot delete a running task", http.StatusConflict)
		return
	}

	// Unschedule task
	s.scheduler.UnscheduleTask(id)

	// Delete task
	if err := s.config.DeleteTask(id); err != nil {
		s.error(w, "NOT_FOUND", "Task not found", http.StatusNotFound)
		return
	}

	notify(w, "Task deleted", "taskUpdated")
	s.success(w, map[string]string{"message": "Task deleted successfully"})
}

// executeTask handles POST /api/v1/tasks/{id}/execute?dry_run=true&backend_ids=id1,id2
func (s *Server) executeTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Check for dry_run query parameter
	dryRun := r.URL.Query().Get("dry_run") == "true"

	if dryRun {
		// Parse optional backend_ids parameter
		var backendIDs []string
		if backendIDsParam := r.URL.Query().Get("backend_ids"); backendIDsParam != "" {
			backendIDs = strings.Split(backendIDsParam, ",")
			// Trim spaces from each ID
			for i, id := range backendIDs {
				backendIDs[i] = strings.TrimSpace(id)
			}
		}

		// Execute dry run
		result, err := s.executor.ExecuteDryRun(id, backendIDs)
		if err != nil {
			s.error(w, "DRY_RUN_ERROR", err.Error(), http.StatusInternalServerError)
			return
		}
		s.success(w, result)
	} else {
		// Normal execution
		executionID, err := s.executor.Execute(id)
		if err != nil {
			s.error(w, "EXECUTION_ERROR", err.Error(), http.StatusInternalServerError)
			return
		}

		notify(w, "Task started")
		s.success(w, map[string]any{
			"execution_id": executionID,
			"status":       "running",
		})
	}
}

// enableTask handles POST /api/v1/tasks/{id}/enable
func (s *Server) enableTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	task, err := s.config.GetTask(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Task not found", http.StatusNotFound)
		return
	}

	task.Enabled = true
	if err := s.config.UpdateTask(id, task); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Schedule task if not manual
	if task.Schedule.Type != "manual" {
		if err := s.scheduler.ScheduleTask(id); err != nil {
			log.Printf("Warning: failed to schedule task %s: %v", id, err)
		}
	}

	s.success(w, map[string]any{
		"id":      id,
		"enabled": true,
	})
}

// disableTask handles POST /api/v1/tasks/{id}/disable
func (s *Server) disableTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	task, err := s.config.GetTask(id)
	if err != nil {
		s.error(w, "NOT_FOUND", "Task not found", http.StatusNotFound)
		return
	}

	task.Enabled = false
	if err := s.config.UpdateTask(id, task); err != nil {
		s.error(w, "INTERNAL_ERROR", err.Error(), http.StatusInternalServerError)
		return
	}

	// Unschedule task
	s.scheduler.UnscheduleTask(id)

	s.success(w, map[string]any{
		"id":      id,
		"enabled": false,
	})
}

// taskFromForm maps a parsed task form onto a Task.
func taskFromForm(r *http.Request) models.Task {
	format, compression := archiveFormat(r.FormValue("backup_mode"), r.FormValue("compression"))

	return models.Task{
		Name:        r.FormValue("name"),
		Description: r.FormValue("description"),
		SourcePath:  r.FormValue("source_path"),
		BackendIDs:  r.Form["backend_ids"],
		Schedule: models.Schedule{
			Type:       r.FormValue("schedule_type"),
			SimpleType: r.FormValue("simple_type"),
			CronExpr:   r.FormValue("cron_expr"),
		},
		ArchiveOptions: models.ArchiveOptions{
			Format:       format,
			Compression:  compression,
			UseTimestamp: r.FormValue("use_timestamp") == "true",
			SyncOptions: models.SyncOptions{
				DeleteRemote:  r.FormValue("delete_remote") == "true",
				CompareMethod: r.FormValue("compare_method"),
			},
		},
		RetentionPolicy: models.RetentionPolicy{
			KeepLast: formInt(r.FormValue("keep_last")),
			KeepDays: formInt(r.FormValue("keep_days")),
		},
		Enabled: r.FormValue("enabled") == "true",
	}
}

// formInt parses an optional non-negative integer form field, returning 0
// for an empty, malformed or negative value.
func formInt(value string) int {
	if value == "" {
		return 0
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < 0 {
		return 0
	}
	return parsed
}

// archiveFormat maps the form's backup mode and compression choice onto the
// Format/Compression pair the builder understands. Unknown values fall back
// to gzip rather than failing the task, since compression is presentational
// next to the backup itself.
func archiveFormat(backupMode, compression string) (string, string) {
	if backupMode == "sync" {
		return "sync", ""
	}
	switch strings.ToLower(compression) {
	case "zstd":
		return "tar.zst", "zstd"
	case "none":
		return "tar", "none"
	default:
		return "tar.gz", "gzip"
	}
}
