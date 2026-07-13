// Command server is the entrypoint for the AI Chat Bot HTTP service.
//
// It wires configuration, PostgreSQL, Redis, the Gemini LLM + embeddings, the
// Qdrant-backed hybrid RAG search, the native guard layer, and the MAF-Go agent
// into a single HTTP server with a small embedded web UI.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	agentpkg "github.com/pershai/ai_chat_bot_container_go/internal/agent"
	"github.com/pershai/ai_chat_bot_container_go/internal/auth"
	"github.com/pershai/ai_chat_bot_container_go/internal/cache"
	"github.com/pershai/ai_chat_bot_container_go/internal/chat"
	"github.com/pershai/ai_chat_bot_container_go/internal/config"
	"github.com/pershai/ai_chat_bot_container_go/internal/embeddings"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/httpapi"
	"github.com/pershai/ai_chat_bot_container_go/internal/logging"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
	"google.golang.org/genai"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	log := logging.New()

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	ctx := context.Background()

	// PostgreSQL.
	st, err := store.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	log.Info("database ready")

	// Redis cache.
	cch := cache.New(cfg.RedisAddr)
	defer func() { _ = cch.Close() }()

	// Gemini client (shared by the LLM agent and the embedder).
	gclient, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:  cfg.GeminiAPIKey,
		Backend: genai.BackendGeminiAPI,
	})
	if err != nil {
		return fmt.Errorf("init gemini client: %w", err)
	}

	// Embeddings + Qdrant + hybrid search.
	embedder := embeddings.New(gclient, cfg.EmbeddingModelName)
	qdrant := rag.NewQdrant(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollectionName)
	if dim, err := embedder.Dimension(ctx); err != nil {
		log.Warn("could not probe embedding dimension; skipping Qdrant collection setup", "error", err)
	} else if err := qdrant.EnsureCollection(ctx, dim); err != nil {
		log.Warn("could not ensure Qdrant collection", "error", err, "dim", dim)
	} else {
		log.Info("qdrant collection ready", "dim", dim)
	}
	search := rag.NewHybridSearch(qdrant, embedder, log)

	// Agent + services.
	builder := agentpkg.NewBuilder(gclient, search, cfg, log)
	scanner := guard.NewDefault(guard.Config{})
	chatSvc := chat.NewService(builder, st, cch, scanner, log)
	authSvc := auth.NewService(st, cfg.JWTSecretKey)

	api := httpapi.New(authSvc, chatSvc, st, log)

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.AppHost, cfg.AppPort),
		Handler:           api.Router(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Graceful shutdown.
	shutdownErr := make(chan error, 1)
	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
		<-stop
		log.Info("shutting down")
		shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		shutdownErr <- srv.Shutdown(shCtx)
	}()

	log.Info("server listening", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server: %w", err)
	}
	return <-shutdownErr
}
