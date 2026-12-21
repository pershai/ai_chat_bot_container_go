// Command server is the entrypoint for the AI Chat Bot HTTP service.
//
// It wires configuration, PostgreSQL, Redis, the Gemini LLM + embeddings, the
// Qdrant-backed hybrid RAG search, document upload, the native guard layer, and
// the MAF-Go agent into a single HTTP server with a small embedded web UI.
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
	"github.com/pershai/ai_chat_bot_container_go/internal/gemini"
	"github.com/pershai/ai_chat_bot_container_go/internal/guard"
	"github.com/pershai/ai_chat_bot_container_go/internal/httpapi"
	"github.com/pershai/ai_chat_bot_container_go/internal/ingest"
	"github.com/pershai/ai_chat_bot_container_go/internal/logging"
	"github.com/pershai/ai_chat_bot_container_go/internal/rag"
	"github.com/pershai/ai_chat_bot_container_go/internal/store"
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
	gclient, err := gemini.NewClient(ctx, gemini.Config{APIKey: cfg.GeminiAPIKey})
	if err != nil {
		return fmt.Errorf("init gemini client: %w", err)
	}

	// Embeddings + Qdrant + hybrid search.
	embedder := embeddings.New(gclient, cfg.EmbeddingModelName)
	qdrant := rag.NewQdrant(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollectionName)
	points := ingest.NewPoints(cfg.QdrantURL, cfg.QdrantAPIKey, cfg.QdrantCollectionName)
	// Bounded, so a stalled Gemini or Qdrant can't hold up startup.
	probeCtx, cancelProbe := context.WithTimeout(ctx, 30*time.Second)
	if dim, err := embedder.Dimension(probeCtx); err != nil {
		log.Warn("could not probe embedding dimension; skipping Qdrant collection setup", "error", err)
	} else if err := qdrant.EnsureCollection(probeCtx, dim); err != nil {
		log.Warn("could not ensure Qdrant collection", "error", err, "dim", dim)
	} else if err := points.EnsureIndexes(probeCtx); err != nil {
		// Search and upload still work without the payload indexes, only slower.
		log.Warn("could not create Qdrant payload indexes", "error", err)
	} else {
		log.Info("qdrant collection ready", "dim", dim)
	}
	cancelProbe()
	search := rag.NewHybridSearch(qdrant, embedder, log)

	// Agent + services.
	builder := agentpkg.NewBuilder(gclient, search, cfg, log)
	scanner := guard.NewDefault(guard.Config{})
	chatSvc := chat.NewService(builder, st, cch, scanner, log)
	authSvc := auth.NewService(st, cfg.JWTSecretKey)

	// Document upload. PDFium starts on the first PDF, not here: it takes a
	// few seconds and over 300 MB while it compiles.
	pdf := ingest.NewPDFium(2)
	defer func() { _ = pdf.Close() }()
	docs := ingest.NewService(st, embedder, points, pdf, cfg.DocumentMaxChunks, log)
	log.Info("document upload ready", "max_chunks_per_document", docs.MaxChunksPerDocument())
	sweepCtx, stopSweeper := context.WithCancel(ctx)
	sweeperDone := make(chan struct{})
	go func() {
		defer close(sweeperDone)
		docs.RunSweeper(sweepCtx, time.Minute)
	}()
	// Runs before the deferred closes above: the sweeper must not outlive
	// the store and the PDF pool it uses.
	defer func() {
		stopSweeper()
		<-sweeperDone
	}()

	// Postgres is required: without it nothing works. Without Redis the
	// cache is skipped, without Qdrant answers come without documents.
	api := httpapi.New(authSvc, chatSvc, st, log, cfg.ChatTimeout,
		httpapi.ReadyCheck{Name: "postgres", Ping: st.Ping, Required: true},
		httpapi.ReadyCheck{Name: "redis", Ping: cch.Ping},
		httpapi.ReadyCheck{Name: "qdrant", Ping: qdrant.Ping},
	).WithDocuments(docs)

	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.AppHost, cfg.AppPort),
		Handler:           api.Router(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		// Longer than the /chat budget, so a timed-out chat still gets its 504.
		WriteTimeout: cfg.ChatTimeout + 15*time.Second,
		IdleTimeout:  120 * time.Second,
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
