package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// shutdownTimeout bounds how long in-flight scrapes may delay process exit.
const shutdownTimeout = 5 * time.Second

// opsHandler serves /metrics, /healthz and /readyz. There is no TLS or
// authentication; the listener belongs on localhost or a private interface.
func opsHandler(metricsHandler http.Handler, ready func() error) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metricsHandler)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := ready(); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, "not ready: %v\n", err)
			return
		}
		_, _ = fmt.Fprintln(w, "ok")
	})
	return mux
}

// listenOps binds addr up front so a bad or busy address fails startup
// instead of surfacing later in a goroutine.
func listenOps(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", addr, err)
	}
	return ln, nil
}

func newOpsServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}
}

// drain waits for Serve to return after a shutdown; ErrServerClosed is expected.
func drain(errc <-chan error) {
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Warn("ops server", "err", err)
	}
}

// serveOps serves on ln until ctx is canceled, then shuts the server down
// gracefully, waiting at most timeout. It returns a serve error or the
// shutdown error; a clean stop returns nil.
func serveOps(ctx context.Context, srv *http.Server, ln net.Listener, timeout time.Duration) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	sctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		slog.Warn("ops server shutdown", "err", err)
		_ = srv.Close()
		drain(errc)
		return err
	}
	drain(errc)
	return nil
}
