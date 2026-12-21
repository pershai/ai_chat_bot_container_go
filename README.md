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
- **Documents** — each user uploads PDF, TXT or Markdown files to their own
  knowledge base: text is extracted (PDF through PDFium compiled to
  WebAssembly, no cgo), split into chunks, embedded and stored in Qdrant.
  Answers cite the file and the PDF page.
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
| Document upload | [go-pdfium](https://github.com/klippa-app/go-pdfium) on [wazero](https://github.com/tetratelabs/wazero), chunking, batch embeddings, Qdrant writes | `internal/ingest` |
| Guards | native heuristics | `internal/guard` |
| HTTP | `net/http` (Go 1.22 routing) | `internal/httpapi` |
| Persistence | pgx (auto-migrated on start) | `internal/store` |
| Cache | go-redis | `internal/cache` |
| Web UI | embedded HTML/JS (`go:embed`) | `internal/httpapi/web` |

> **Scope:** current milestone — auth, chat (agent), conversations, document
> upload, RAG search, Postgres, Redis, and the UI. The observability stack
> (Loki/Grafana) is planned next.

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
| POST | `/documents` | Bearer | `multipart/form-data`, one part `file` → 201 with the document |
| GET | `/documents` | Bearer | the caller's documents, newest first |
| DELETE | `/documents/{id}` | Bearer | 204; removes the chunks from Qdrant, then the row |

### Documents

- **Formats:** `.pdf`, `.txt`, `.md` (UTF-8). Scanned PDFs without a text layer
  are rejected: there is no OCR.
- **Limits:** 10 MB per file, 250 chunks per file (`DOCUMENT_MAX_CHUNKS`,
  see Configuration), 5000 chunks per user,
  one upload at a time per user and 4 across the service (more get 429 with
  `Retry-After`). An upload has 3 minutes.
- **Chunks:** 1000 characters with 200 overlap, split per PDF page, so a
  chunk knows its page. Each chunk is a Qdrant point with
  `metadata.user_id` and `metadata.document_id`; search filters by user.
- **Same file twice** (same SHA-256 for the same user): 409 with the
  existing document in `document`.
- **Errors:** 415 unsupported type; 422 empty, not UTF-8, no text, unreadable
  PDF, too many chunks or over the quota; 413 over 10 MB; 502 when Gemini or
  Qdrant fails; 504 when the 3 minutes run out.
- **Failures leave nothing behind:** a failed upload is marked `failed` and its
  chunks and row are removed; a sweeper retries that every minute and also
  fails uploads abandoned by a restart.
- **Legacy documents** uploaded by the previous (Python) version are listed
  with `legacy: true` and stay searchable, but their chunks carry no document
  id, so `DELETE` answers 409.
- The response cache key includes the user's document version, so an upload
  or delete is seen by the next answer.

## Local development

Requires **Go 1.27+** (the `go` directive in `go.mod`).

```bash
go mod tidy
make run     # or: go run ./cmd/server
make test
make lint
```

Store integration tests run when `TEST_DATABASE_URL` points at a throwaway
Postgres (they insert rows); the Qdrant tests of `internal/ingest` run when
`QDRANT_TEST_URL` points at a Qdrant (each creates and drops its own
collection). The first PDF test starts PDFium: a few seconds, about 45 s under
`-race`. The live Gemini check of the knowledge base tool
costs a few model calls and runs only on request; run it after updating MAF-Go
or genai:

```bash
GEMINI_LIVE_TEST=1 GEMINI_API_KEY=... go test -run TestLive ./internal/agent/
```

## CI

GitHub Actions ([.github/workflows](.github/workflows)):

- **CI** runs on every pull request, on pushes to `main` and weekly:
  - `go mod tidy -diff` and golangci-lint (gofmt, goimports, vet and the linters in `.golangci.yml`);
  - `go test -race` with Postgres and Qdrant services, so the integration tests run (under CI they fail instead of skipping without them);
  - govulncheck;
  - a Docker build, checking that the image starts.
- **Live Gemini check** runs the knowledge base tool against the real API when
  `go.mod`, `go.sum` or `internal/gemini` change, and on demand. It needs the
  repository secret `GEMINI_API_KEY`; the variable `LLM_MODEL_NAME` overrides
  the model.

## Configuration

See [.env.example](.env.example). Required: `GEMINI_API_KEY`, `JWT_SECRET_KEY`,
and a database (`DATABASE_URL` or the `POSTGRES_*` parts). `CHAT_TIMEOUT`
(default `45s`) bounds one `/chat` request. `DOCUMENT_MAX_CHUNKS` (default
`250`, at most `5000`) limits the chunks of one uploaded document: on the
Gemini Free Tier embeddings are limited to 100 texts per minute, so a larger
document cannot finish within the 3-minute upload limit; raise it on a paid
key. The value in effect is logged at startup (`max_chunks_per_document`).


## License
MIT License

Copyright (c) 2026 N. Pershai

### Third-party components

The binary includes, among its Go dependencies:

- [go-pdfium](https://github.com/klippa-app/go-pdfium) — MIT;
- PDFium, bundled by go-pdfium as WebAssembly — Apache License 2.0;
- [wazero](https://github.com/tetratelabs/wazero) — Apache License 2.0;
- [go-commons-pool](https://github.com/jolestar/go-commons-pool) — Apache License 2.0.