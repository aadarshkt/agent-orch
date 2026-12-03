// Command gateway serves the LLM gateway.
//
//	go run ./cmd/gateway -addr :8020
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/joho/godotenv"

	"github.com/aadarshkt/agent-orch/backend/internal/serve"
)

func main() {
	_ = godotenv.Load()
	addr := flag.String("addr", ":8020", "listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// TODO(you): BUILD_GUIDE step 7. Build a database-backed
	// gateway.KeyResolver and a telemetry.PostgresBatchSink, and serve
	// gateway.New(resolver, sink, http.DefaultClient) next to /health.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "ready": false, "detail": "gateway not built yet (BUILD_GUIDE step 7)",
		})
	})

	if err := serve.Run(ctx, "gateway", *addr, mux); err != nil {
		fmt.Fprintln(os.Stderr, "[gateway]", err)
		os.Exit(1)
	}
}
