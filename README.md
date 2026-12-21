# AI Chat Bot Container

[![CI](https://github.com/pershai/ai_chat_bot_container_go/actions/workflows/ci.yml/badge.svg)](https://github.com/pershai/ai_chat_bot_container_go/actions/workflows/ci.yml)

A production-oriented AI chatbot written in Go on top of
[microsoft/agent-framework-go](https://github.com/microsoft/agent-framework-go)
(MAF-Go). It ships as a single static binary in a distroless container.

## What it does

- **Chat** — a MAF-Go agent (Gemini) driving each turn.
- **RAG** — hybrid retrieval over Qdrant: vector search (Gemini embeddings) + BM25,
  fused with Reciprocal Rank Fusion (RRF). The model reaches it through the
  `search_knowledge_base` tool (at most 3 tool rounds per message).
- **Guards** — native input/output scanning (token limit, prompt-injection
  heuristics, toxicity, refusal detection) behind a `Scanner` interface.
- **Auth** — bcrypt passwords + JWT bearer tokens.
- **History** — conversations and messages persisted in PostgreSQL.
- **Caching** — stateless responses cached in Redis (1h TTL).
- **Web UI** — a minimal chat page embedded in the binary (`GET /`).

## Architecture

| Concern | Implementation | Package |
|---|---|---|
| Agent | MAF-Go agent, `geminiprovider` | `internal/agent` |
| LLM | Gemini (`gemini-flash-lite-latest`) via `google.golang.org/genai`, API `v1beta` | `internal/agent`, `internal/gemini` |
| Embeddings | Gemini (`gemini-embedding-001`) | `internal/embeddings` |
| Vector store | Qdrant (REST) | `internal/rag` |
| Hybrid search | vector + BM25 + RRF | `internal/rag` |
| Guards | native heuristics | `internal/guard` |
| HTTP | `net/http` (Go 1.22 routing) | `internal/httpapi` |
| Persistence | pgx (auto-migrated on start) | `internal/store` |
| Cache | go-redis | `internal/cache` |
| Web UI | embedded HTML/JS (`go:embed`) | `internal/httpapi/web` |

> **Scope:** current milestone — auth, chat (agent), conversations, RAG search,
> Postgres, Redis, and the UI. Document **upload/ingestion** and the
> observability stack (Loki/Grafana) are planned next.

## Quick start (Docker)

```bash
cp .env.example .env
# edit .env: set GEMINI_API_KEY and JWT_SECRET_KEY
docker compose up --build
```

Then open <http://localhost:8000> and register a user.

## API

| Method | Path | Auth | Body / Notes |
|---|---|---|---|
| GET | `/` | – | Web UI |
| GET | `/healthz` | – | Liveness: the process answers |
| GET | `/readyz` | – | Readiness: 503 if Postgres is down; 200 `degraded` if Redis or Qdrant is |
| POST | `/auth/register` | – | `{username, password}`; 409 if the name is taken (case-insensitive) |
| POST | `/auth/login` | – | `{username, password}` → `{access_token}` |
| POST | `/chat` | Bearer | `{message, conversation_id?}`; 404 for someone else's conversation, 504 after `CHAT_TIMEOUT` |
| GET | `/conversations` | Bearer | `?skip=&limit=` |
| POST | `/conversations` | Bearer | `{title}` |
| GET | `/conversations/{id}` | Bearer | with messages |
| DELETE | `/conversations/{id}` | Bearer | |

## Local development

Requires **Go 1.27+** (the `go` directive in `go.mod`).

```bash
go mod tidy
make run     # or: go run ./cmd/server
make test
make lint
```

Store integration tests run when `TEST_DATABASE_URL` points at a throwaway
Postgres (they insert rows). The live Gemini check of the knowledge base tool
costs a few model calls and runs only on request; run it after updating MAF-Go
or genai:

```bash
GEMINI_LIVE_TEST=1 GEMINI_API_KEY=... go test -run TestLive ./internal/agent/
```

## CI

GitHub Actions ([.github/workflows](.github/workflows)):

- **CI** runs on every pull request, on pushes to `main` and weekly:
  - `go mod tidy -diff` and golangci-lint (gofmt, goimports, vet and the linters in `.golangci.yml`);
  - `go test -race` with a Postgres service, so the store integration tests run (under CI they fail instead of skipping without a database);
  - govulncheck;
  - a Docker build, checking that the image starts.
- **Live Gemini check** runs the knowledge base tool against the real API when
  `go.mod`, `go.sum` or `internal/gemini` change, and on demand. It needs the
  repository secret `GEMINI_API_KEY`; the variable `LLM_MODEL_NAME` overrides
  the model.

## Configuration

See [.env.example](.env.example). Required: `GEMINI_API_KEY`, `JWT_SECRET_KEY`,
and a database (`DATABASE_URL` or the `POSTGRES_*` parts). `CHAT_TIMEOUT`
(default `45s`) bounds one `/chat` request.


## License
MIT License

Copyright (c) 2026 N. Pershai