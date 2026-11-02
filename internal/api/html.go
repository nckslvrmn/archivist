package api

import (
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// templateFuncs are the formatting helpers available to every template.
var templateFuncs = template.FuncMap{
	"bytes":    formatBytes,
	"duration": formatDuration,
	"datetime": func(t any) string { return formatTime(t, "Jan 2, 15:04") },
	"iso":      func(t any) string { return formatTime(t, time.RFC3339) },
	"has":      slices.Contains[[]string],
	"pct":      func(ratio float64) string { return fmt.Sprintf("%.0f%%", ratio*100) },
	// html/template does not treat hx-get as a URL attribute, so query
	// values in it need explicit escaping.
	"query": url.QueryEscape,
}

// htmlResponse renders a cached HTML template
func (s *Server) htmlResponse(w http.ResponseWriter, tmplName string, data any) {
	tmpl, ok := s.templates[tmplName]
	if !ok {
		log.Printf("Template not found: %s", tmplName)
		http.Error(w, "Template not found", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.Execute(w, data); err != nil {
		log.Printf("Template execute error for %s: %v", tmplName, err)
		http.Error(w, "Rendering error: "+err.Error(), http.StatusInternalServerError)
	}
}

func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func formatDuration(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	if d < time.Second {
		return d.String()
	}
	return d.Round(time.Second).String()
}

// formatTime accepts time.Time or *time.Time, rendering nil and zero as "".
func formatTime(v any, layout string) string {
	var t time.Time
	switch tv := v.(type) {
	case time.Time:
		t = tv
	case *time.Time:
		if tv != nil {
			t = *tv
		}
	}
	if t.IsZero() {
		return ""
	}
	return t.Local().Format(layout)
}
