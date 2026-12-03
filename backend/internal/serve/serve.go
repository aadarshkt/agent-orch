// Package serve runs an HTTP server until its context is cancelled, then
// shuts it down gracefully.
package serve

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// ShutdownGrace is how long in-flight requests get to finish on shutdown.
const ShutdownGrace = 10 * time.Second

// Run serves handler on addr until ctx is done.
//
// There is deliberately no WriteTimeout: SSE streams (trial events, gateway
// streaming) stay open for as long as a trial runs.
func Run(ctx context.Context, name, addr string, handler http.Handler) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errs := make(chan error, 1)
	go func() {
		slog.Info(name+" listening", "addr", addr)
		errs <- srv.ListenAndServe()
	}()
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownGrace)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		if err := <-errs; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
