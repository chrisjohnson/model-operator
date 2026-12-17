// Package fakeengine is an HTTP stub that looks enough like an inference engine (health, metrics, model list, a canned
// chat completion) to rehearse the whole operator, its consumers and its rollouts in the cluster without a GPU.
package fakeengine

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// Run starts the stub; args are the flags after the subcommand name.
func Run(args []string) error {
	fs := flag.NewFlagSet("fake-engine", flag.ContinueOnError)
	port := fs.Int("port", 8080, "listen port")
	model := fs.String("model", "fake", "model id to answer to")
	ctxLen := fs.Int64("context", 8192, "advertised context length")
	slots := fs.Int("slots", 1, "advertised concurrent slots")
	startup := fs.Duration("startup-delay", 0, "report unhealthy for this long after start (to rehearse slow loads)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	started := time.Now()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(started) < *startup {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "# TYPE fake_engine_slots gauge\nfake_engine_slots{model=%q} %d\n# TYPE fake_engine_context_tokens gauge\nfake_engine_context_tokens{model=%q} %d\n", *model, *slots, *model, *ctxLen)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []map[string]any{{"id": *model, "object": "model", "max_model_len": *ctxLen}}})
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "fake", "object": "chat.completion", "model": *model,
			"choices": []map[string]any{{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": "fake engine"}}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3},
		})
	})

	srv := &http.Server{Addr: fmt.Sprintf(":%d", *port), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	fmt.Fprintf(os.Stderr, "fake-engine: serving %q on %s\n", *model, srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}
