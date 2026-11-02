package api

import (
	"bytes"
	"html/template"
	"strings"
	"testing"
	"time"

	"github.com/nsilverman/archivist/internal/models"
)

func renderTemplates(t *testing.T) func(name string, data any) string {
	t.Helper()
	t.Chdir("../..")
	s := &Server{templates: make(map[string]*template.Template)}
	if err := s.initTemplates(); err != nil {
		t.Fatalf("initTemplates: %v", err)
	}
	return func(name string, data any) string {
		t.Helper()
		var buf bytes.Buffer
		if err := s.templates[name].Execute(&buf, data); err != nil {
			t.Fatalf("render %s: %v", name, err)
		}
		return buf.String()
	}
}

func TestTemplatesRender(t *testing.T) {
	render := renderTemplates(t)
	now := time.Now()

	task := models.Task{
		ID: "t1", Name: "docs", SourcePath: "/data/sources/docs", BackendIDs: []string{"b1"},
		Schedule:       models.Schedule{Type: "cron", CronExpr: "0 2 * * *"},
		ArchiveOptions: models.ArchiveOptions{Format: "tar.zst", Compression: "zstd", UseTimestamp: true},
		Enabled:        true, LastRun: &now, NextRun: &now,
	}
	backends := []models.Backend{{ID: "b1", Type: "local", Name: "nas", Enabled: true, LastTest: &now, LastTestStatus: "failed"}}

	render("tasks_list.html", []struct {
		Task  models.Task
		Stats *models.TaskStats
	}{{Task: task, Stats: &models.TaskStats{TotalExecutions: 3, SuccessCount: 2, FailureCount: 1, AverageDurationMs: 61500}}})
	render("backends_list.html", backends)
	render("executions_list.html", []models.Execution{{
		TaskName: "docs", Status: "failed", StartedAt: now, DurationMs: 1234, ArchiveSize: 5 << 20,
		ErrorMessage:   "All backend uploads failed",
		BackendResults: []models.BackendResult{{BackendName: "nas", Status: "failed", ErrorMessage: "denied"}},
	}})
	render("dashboard.html", map[string]any{
		"TotalTasks": 1, "EnabledTasks": 1, "TotalBackends": 1, "EnabledBackends": 1,
		"ExecutionStats":   &models.ExecutionsStats{Total: 3, Success: 2, Failed: 1},
		"SuccessRate":      66.6,
		"RecentExecutions": []models.Execution{{TaskName: "docs", Status: "success", StartedAt: now, DurationMs: 90}},
	})
	render("file_browser.html", map[string]any{
		"Path": "a", "ParentPath": "", "CurrentPath": "/data/sources/a",
		"Entries": []struct {
			models.SourceInfo
			RelPath string
		}{{SourceInfo: models.SourceInfo{Path: "/data/sources/a/it's", Name: "it's", FileCount: 2, Size: 2048}, RelPath: "a/it's"}},
	})
	dryRun := render("task_dry_run.html", &models.DryRunResult{
		TaskName: "docs", Mode: "archive",
		BackendPlans:   []models.BackendPlan{{BackendName: "nas", BackendType: "local", ErrorMessage: "offline"}},
		ArchiveDetails: &models.ArchiveDetails{ArchiveName: "docs.tar.gz", EstimatedArchiveSize: 700, CompressionRatio: 0.7},
		SyncDetails:    &models.SyncDetails{},
		Errors:         []string{"boom"},
	})
	if !strings.Contains(dryRun, "70%") {
		t.Errorf("dry run should show the compression ratio as a percentage")
	}
	render("task_form.html", map[string]any{"Task": &task, "Backends": backends, "Edit": true})
	render("task_form.html", map[string]any{"Task": &models.Task{}, "Backends": []models.Backend{}, "Edit": false})
	render("backend_form.html", map[string]any{"Backend": &models.Backend{Type: "local", Enabled: true}, "Edit": false})
}

func TestBackendEditFormRendersValuesButNotSecrets(t *testing.T) {
	render := renderTemplates(t)

	cfg := map[string]any{
		"bucket": "my-bucket", "region": "us-east-1", "storage_tier": "GLACIER",
		"access_key_id": "AKIAREALKEY", "secret_access_key": "REALSECRET",
		"credentials_json": `{"private_key":"PRIVATEKEY"}`,
	}
	out := render("backend_form.html", map[string]any{
		"Backend": &models.Backend{ID: "b1", Type: "s3", Name: "s3", Config: maskSensitiveFields(cfg)},
		"Edit":    true,
	})

	for _, want := range []string{`value="my-bucket"`, `value="us-east-1"`, `value="GLACIER" selected`, "Saved, leave blank to keep"} {
		if !strings.Contains(out, want) {
			t.Errorf("edit form missing %s", want)
		}
	}
	for _, secret := range []string{"AKIA", "REALSECRET", "REA***", "PRIVATEKEY", "{&#34;"} {
		if strings.Contains(out, secret) {
			t.Errorf("edit form leaks %q", secret)
		}
	}
}
