package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"
)

func JSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Printf("response encoding: %v", err)
	}
}

func Error(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		JSON(w, 404, map[string]string{"error": "not found"})
		return
	}
	log.Printf("database read failed: %v", err)
	JSON(w, 503, map[string]string{"error": "database unavailable"})
}

func Serve(db *sql.DB, mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			JSON(w, 503, map[string]string{"status": "unhealthy"})
			return
		}
		JSON(w, 200, map[string]string{"status": "ok"})
	})
	server := &http.Server{Addr: ":8080", Handler: Observe(mux), ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	log.Printf("HTTP service listening on :8080")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// Internal telemetry separates data requests from health/measurement requests.
// It lets the rate-limit test verify that rejected traffic never reaches a provider.
func Observe(next http.Handler) http.Handler {
	var requests atomic.Uint64
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/metrics" {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			fmt.Fprintf(w, "supermart_data_requests_total %d\n", requests.Load())
			return
		}
		if r.URL.Path != "/healthz" {
			requests.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}
