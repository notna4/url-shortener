// Entry point for your project.
//
// Every ATAD project is a web service in a container. The four routes below are
// the common contract and are checked automatically: keep them working exactly
// as specified and add your own routes alongside them.
//
// --version must also keep working. It prints one line of JSON and exits 0.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"atad-project/internal/storage"
	"atad-project/internal/version"
)

var (
	started     = time.Now()
	codePattern = regexp.MustCompile(`^[a-zA-Z0-9]{4,10}$`)
)

type createLinkRequest struct {
	URL  string `json:"url"`
	Code string `json:"code,omitempty"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func newMux(store *storage.Storage, log *slog.Logger) *http.ServeMux {
	mux := http.NewServeMux()

	// ---- the common contract: four routes, identical in every project -------

	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = version.WriteJSON(w)
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":         "ok",
			"uptime_seconds": int(time.Since(started).Seconds()),
		})
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8">
<title>%s</title><body>
<h1>%s</h1>
<p>Canceal Cristian-Anton, group DMWD</p>
<p>Project 1: URL Shortener with Analytics</p>
</body></html>`, version.Current().App, version.Current().App)
	})

	mux.HandleFunc("POST /reset", func(w http.ResponseWriter, r *http.Request) {
		if err := store.Reset(); err != nil {
			log.Error("failed to reset store", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to reset database state")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// ---- your own routes go below -------------------------------------------

	mux.HandleFunc("POST /links", func(w http.ResponseWriter, r *http.Request) {
		var req createLinkRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "validation", "request body must be valid JSON")
			return
		}

		if req.URL == "" {
			writeError(w, http.StatusBadRequest, "validation", "the url field is required")
			return
		}

		parsedURL, err := url.ParseRequestURI(req.URL)
		if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
			writeError(w, http.StatusBadRequest, "validation", "url must be a valid absolute http or https link")
			return
		}

		if req.Code != "" {
			if !codePattern.MatchString(req.Code) {
				writeError(w, http.StatusBadRequest, "validation", "code must be 4-10 alphanumeric characters (A-Z, a-z, 0-9)")
				return
			}
			if isReservedCode(req.Code) {
				writeError(w, http.StatusBadRequest, "validation", "code uses a reserved route name")
				return
			}
		}

		link, err := store.CreateLink(req.URL, req.Code)
		if err != nil {
			if errors.Is(err, storage.ErrConflict) {
				writeError(w, http.StatusConflict, "conflict", "specified code already exists")
				return
			}
			log.Error("failed creating link", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to persist link")
			return
		}

		writeJSON(w, http.StatusCreated, link)
	})

	mux.HandleFunc("GET /{code}", func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("code")
		if code == "" {
			writeError(w, http.StatusNotFound, "not_found", "link not found")
			return
		}

		targetURL, err := store.GetAndTrackLink(r.Context(), code)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeError(w, http.StatusNotFound, "not_found", "link not found")
				return
			}
			log.Error("failed retrieving link for redirect", "code", code, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to retrieve link")
			return
		}

		http.Redirect(w, r, targetURL, http.StatusFound)
	})

	mux.HandleFunc("GET /links", func(w http.ResponseWriter, r *http.Request) {
		links, err := store.ListLinks(r.Context())
		if err != nil {
			log.Error("failed listing links", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to list links")
			return
		}
		writeJSON(w, http.StatusOK, links)
	})

	mux.HandleFunc("GET /links/{code}/stats", func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("code")
		if code == "" {
			writeError(w, http.StatusNotFound, "not_found", "link not found")
			return
		}

		stats, err := store.GetLinkStats(r.Context(), code)
		if err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeError(w, http.StatusNotFound, "not_found", "link not found")
				return
			}
			log.Error("failed retrieving link stats", "code", code, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to retrieve link stats")
			return
		}

		writeJSON(w, http.StatusOK, stats)
	})

	mux.HandleFunc("DELETE /links/{code}", func(w http.ResponseWriter, r *http.Request) {
		code := r.PathValue("code")
		if code == "" {
			writeError(w, http.StatusNotFound, "not_found", "link not found")
			return
		}

		if err := store.DeleteLink(r.Context(), code); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				writeError(w, http.StatusNotFound, "not_found", "link not found")
				return
			}
			log.Error("failed deleting link", "code", code, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "failed to delete link")
			return
		}

		w.WriteHeader(http.StatusNoContent)
	})

	return mux
}

func run() error {
	for _, a := range os.Args[1:] {
		if a == "--version" || a == "-v" {
			return version.WriteJSON(os.Stdout)
		}
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "shortener.db"
	}

	store, err := storage.New(dbPath)
	if err != nil {
		return fmt.Errorf("initialize storage: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Error("failed closing storage", "error", err)
		}
	}()

	srv := &http.Server{
		Addr:         ":8080",
		Handler:      newMux(store, log),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Shut down cleanly on Ctrl-C or on the signal Docker sends when stopping
	// the container, so in-flight requests are allowed to finish.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr, "commit", version.Current().Commit)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// writeJSON is the one place that sets the content type, so every response in
// the service is consistent about it.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeError produces the error shape the common contract requires. Use it for
// every failure rather than writing the JSON by hand at each call site.
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"error": code, "message": message})
}

func isReservedCode(code string) bool {
	switch code {
	case "links", "health", "version", "reset":
		return true
	default:
		return false
	}
}
