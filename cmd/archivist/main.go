package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/nsilverman/archivist/internal/api"
	"github.com/nsilverman/archivist/internal/config"
	"github.com/nsilverman/archivist/internal/executor"
	"github.com/nsilverman/archivist/internal/scheduler"
	"github.com/nsilverman/archivist/internal/storage"
)

const (
	defaultPort    = "8080"
	defaultRootDir = "/data"
)

// Set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// Parse command line flags
	port := flag.String("port", getEnv("ARCHIVIST_PORT", defaultPort), "HTTP server port")
	rootDir := flag.String("root", getEnv("ARCHIVIST_ROOT", defaultRootDir), "Root data directory")
	logLevel := flag.String("log-level", getEnv("ARCHIVIST_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
	allowedOrigins := flag.String("allowed-origins", getEnv("ARCHIVIST_ALLOWED_ORIGINS", ""),
		"Comma-separated extra origins allowed to open the progress WebSocket (same-origin is always allowed)")
	flag.Parse()

	// Derive paths from root directory
	configPath := filepath.Join(*rootDir, "config", "config.json")
	dbPath := filepath.Join(*rootDir, "config", "archivist.db")
	tempDir := filepath.Join(*rootDir, "temp")
	sourcesDir := filepath.Join(*rootDir, "sources")

	// Setup logging
	setupLogging(*logLevel)

	log.Println("Starting Archivist...")
	log.Printf("Version: %s", version)
	log.Printf("Root directory: %s", *rootDir)
	log.Printf("Config: %s", configPath)
	log.Printf("Database: %s", dbPath)

	// Ensure required directories exist
	if err := ensureDirectories(*rootDir, tempDir, sourcesDir); err != nil {
		log.Fatalf("Failed to create directories: %v", err)
	}

	// Initialize configuration manager
	configMgr, err := config.NewManager(configPath, *rootDir)
	if err != nil {
		log.Fatalf("Failed to initialize configuration manager: %v", err)
	}

	// Load or create default configuration
	if err := configMgr.Load(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			log.Println("No configuration file found, creating default configuration...")
			if err := configMgr.CreateDefaultWithPaths(tempDir, sourcesDir); err != nil {
				log.Fatalf("Failed to create default configuration: %v", err)
			}
			log.Println("Default configuration created")
		} else {
			log.Fatalf("Failed to load configuration: %v", err)
		}
	}
	log.Println("Configuration loaded")

	// Initialize database
	log.Println("Initializing database...")
	db, err := storage.NewDatabase(dbPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Printf("Error closing database: %v", err)
		}
	}()
	log.Println("Database initialized")

	// Any execution still marked running belongs to a run that died with the
	// previous process; close them out before the scheduler starts.
	if interrupted, err := db.ReconcileRunningExecutions(); err != nil {
		log.Printf("Warning: failed to reconcile interrupted executions: %v", err)
	} else if interrupted > 0 {
		log.Printf("Marked %d interrupted execution(s) as failed", interrupted)
	}

	// Drop execution records past the retention window before serving.
	if days := configMgr.GetSettings().ExecutionHistoryDays; days > 0 {
		if pruned, err := db.PruneExecutions(time.Now().AddDate(0, 0, -days)); err != nil {
			log.Printf("Warning: failed to prune execution history: %v", err)
		} else if pruned > 0 {
			log.Printf("Pruned %d execution record(s) older than %d days", pruned, days)
		}
	}

	// Initialize backup executor
	log.Println("Initializing executor...")
	exec := executor.NewExecutor(configMgr, db)
	log.Println("Executor initialized")

	// Initialize scheduler
	log.Println("Initializing scheduler...")
	sched := scheduler.NewScheduler(exec, configMgr)
	if err := sched.Start(); err != nil {
		log.Fatalf("Failed to start scheduler: %v", err)
	}
	defer sched.Stop()
	log.Println("Scheduler started")

	// Initialize API server
	log.Println("Initializing API server...")
	server := api.NewServer(configMgr, db, exec, sched, api.Options{
		AllowedOrigins: splitList(*allowedOrigins),
		Version:        version,
	})
	log.Println("API server initialized")
	httpServer := &http.Server{
		Addr:         fmt.Sprintf(":%s", *port),
		Handler:      server.Router(),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Start HTTP server in a goroutine
	go func() {
		log.Printf("HTTP server listening on port %s", *port)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Wait for interrupt signal to gracefully shutdown the server
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-sigCtx.Done()

	log.Println("Shutting down server...")

	// Graceful shutdown with timeout
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("Server forced to shutdown: %v", err)
	}

	log.Println("Server stopped")
}

// getEnv gets an environment variable or returns a default value
func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// splitList splits a comma-separated flag value, dropping empty entries.
func splitList(value string) []string {
	var out []string
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// ensureDirectories creates required directories if they don't exist
func ensureDirectories(rootDir, tempDir, sourcesDir string) error {
	// The config directory holds cleartext backend credentials and any
	// service-account JSON files, so it is owner-only; the rest are not.
	dirs := map[string]os.FileMode{
		filepath.Join(rootDir, "config"): 0700,
		tempDir:                          0755,
		sourcesDir:                       0755,
	}

	for dir, mode := range dirs {
		if err := os.MkdirAll(dir, mode); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	log.Printf("Ensured directories exist: config, temp, sources")
	return nil
}

// setupLogging configures the logging based on the log level
func setupLogging(level string) {
	log.SetFlags(log.Ldate | log.Ltime | log.Lshortfile)
	// In a more complete implementation, we would set up structured logging
	// with proper levels using a library like logrus or zap
}
