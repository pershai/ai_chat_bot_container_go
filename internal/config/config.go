// Package config loads application configuration from the environment.
//
// Values are read once at startup. A local .env file (if present) is loaded
// first for developer convenience; real deployments inject env vars directly.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
)

// Config holds all runtime configuration for the service.
type Config struct {
	// Server
	AppHost string
	AppPort int
	// ChatTimeout bounds the processing of one /chat request: history,
	// retrieval, the model call and saving the exchange.
	ChatTimeout time.Duration

	// Gemini (LLM + embeddings)
	GeminiAPIKey       string
	LLMModelName       string
	EmbeddingModelName string

	// RAG / Qdrant
	QdrantURL            string
	QdrantAPIKey         string
	QdrantCollectionName string
	RAGTopK              int

	// DocumentMaxChunks limits the chunks of one uploaded document
	// (DOCUMENT_MAX_CHUNKS). 0, when unset or not a number, leaves the
	// default to ingest.NewService.
	DocumentMaxChunks int

	// Internet search (optional)
	SerpAPIKey string

	// Postgres
	DatabaseURL string

	// Redis
	RedisAddr string

	// Auth
	JWTSecretKey string

	// Bot behaviour
	EnableInternetSearch bool
}

// Load reads configuration from the environment, applying sensible defaults.
// It returns an error when a required value is missing.
func Load() (*Config, error) {
	// Best-effort: ignore error if .env is absent.
	_ = godotenv.Load()

	c := &Config{
		AppHost:              getenv("APP_HOST", "0.0.0.0"),
		AppPort:              getenvInt("APP_PORT", 8000),
		ChatTimeout:          getenvDuration("CHAT_TIMEOUT", 45*time.Second),
		GeminiAPIKey:         os.Getenv("GEMINI_API_KEY"),
		LLMModelName:         getenv("LLM_MODEL_NAME", "gemini-flash-lite-latest"),
		EmbeddingModelName:   getenv("EMBEDDING_MODEL_NAME", "gemini-embedding-001"),
		QdrantURL:            getenv("QDRANT_URL", "http://localhost:6333"),
		QdrantAPIKey:         os.Getenv("QDRANT_API_KEY"),
		QdrantCollectionName: getenv("QDRANT_COLLECTION_NAME", "documents"),
		RAGTopK:              getenvInt("RAG_TOP_K", 3),
		DocumentMaxChunks:    getenvInt("DOCUMENT_MAX_CHUNKS", 0),
		SerpAPIKey:           os.Getenv("SERPAPI_API_KEY"),
		DatabaseURL:          databaseURL(),
		RedisAddr:            redisAddr(),
		JWTSecretKey:         os.Getenv("JWT_SECRET_KEY"),
		EnableInternetSearch: getenvBool("ENABLE_INTERNET_SEARCH", false),
	}

	if c.GeminiAPIKey == "" {
		return nil, fmt.Errorf("GEMINI_API_KEY is required")
	}
	if c.JWTSecretKey == "" {
		return nil, fmt.Errorf("JWT_SECRET_KEY is required")
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("DATABASE_URL (or POSTGRES_* vars) is required")
	}
	return c, nil
}

// databaseURL returns DATABASE_URL if set, otherwise builds it from POSTGRES_* parts.
func databaseURL() string {
	if url := os.Getenv("DATABASE_URL"); url != "" {
		return url
	}
	host := os.Getenv("POSTGRES_HOST")
	db := os.Getenv("POSTGRES_DB")
	user := os.Getenv("POSTGRES_USER")
	pass := os.Getenv("POSTGRES_PASSWORD")
	if host == "" || db == "" || user == "" {
		return ""
	}
	port := getenv("POSTGRES_PORT", "5432")
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, pass, host, port, db)
}

func redisAddr() string {
	if addr := os.Getenv("REDIS_ADDR"); addr != "" {
		return addr
	}
	host := getenv("REDIS_HOST", "localhost")
	port := getenv("REDIS_PORT", "6379")
	return host + ":" + port
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// getenvDuration reads a Go duration such as "45s" or "2m". A value that does
// not parse, or is not positive, gives the fallback.
func getenvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

func getenvBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}
