package api

import (
	"log"
	"net/http"

	"github.com/nsilverman/archivist/internal/models"
)

// listTasksHTML handles GET /api/v1/tasks/html
func (s *Server) listTasksHTML(w http.ResponseWriter, r *http.Request) {
	tasks := s.config.GetTasks()

	type TaskWithStats struct {
		Task  models.Task
		Stats *models.TaskStats
	}

	var enrichedTasks []TaskWithStats
	for _, task := range tasks {
		stats, err := s.db.GetTaskStats(task.ID)
		if err != nil {
			log.Printf("Error getting stats for task %s: %v", task.ID, err)
			stats = &models.TaskStats{}
		}
		enrichedTasks = append(enrichedTasks, TaskWithStats{
			Task:  task,
			Stats: stats,
		})
	}

	s.htmlResponse(w, "tasks_list.html", enrichedTasks)
}

// createTaskFormHTML handles GET /api/v1/tasks/form/create
func (s *Server) createTaskFormHTML(w http.ResponseWriter, r *http.Request) {
	defaults := &models.Task{
		Schedule: models.Schedule{Type: "simple", SimpleType: "hourly"},
		ArchiveOptions: models.ArchiveOptions{
			Format:       "tar.gz",
			Compression:  "gzip",
			UseTimestamp: true,
			SyncOptions:  models.SyncOptions{CompareMethod: "auto"},
		},
		RetentionPolicy: models.RetentionPolicy{KeepLast: 7},
	}

	s.htmlResponse(w, "task_form.html", map[string]any{
		"Task":     defaults,
		"Backends": s.config.GetBackends(),
		"Edit":     false,
	})
}

// editTaskFormHTML handles GET /api/v1/tasks/form/edit/{id}
func (s *Server) editTaskFormHTML(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	task, err := s.config.GetTask(id)
	if err != nil {
		http.Error(w, "Task not found", http.StatusNotFound)
		return
	}

	s.htmlResponse(w, "task_form.html", map[string]any{
		"Task":     task,
		"Backends": s.config.GetBackends(),
		"Edit":     true,
	})
}

// dryRunTaskHTML handles POST /api/v1/tasks/{id}/dry-run
func (s *Server) dryRunTaskHTML(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// Execute dry run using the executor (uses nil for backendIDs to use all task backends)
	result, err := s.executor.ExecuteDryRun(id, nil)
	if err != nil {
		http.Error(w, "Dry run failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.htmlResponse(w, "task_dry_run.html", result)
}
