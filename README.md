# Grimoire

A game-master assistant for tabletop RPGs compatible with 5e. It answers rules questions with
citations from the SRD 5.2.1, and campaign questions from the GM's session notes.

Work in progress. Everything runs locally with native services: no Docker, no hosted service.

## Requirements

- Go 1.27
- PostgreSQL 17 with the [pgvector](https://github.com/pgvector/pgvector) extension
- [Ollama](https://ollama.com) with the embedding model `qwen3-embedding:0.6b`

## Local setup (macOS, Homebrew)

The project default port for PostgreSQL is **5433**, so it does not clash with another
PostgreSQL instance on the default port 5432. If you have no other instance, you can keep 5432
and adapt `DATABASE_URL`.

1. Install PostgreSQL 17 and pgvector:

   ```sh
   brew install postgresql@17 pgvector
   ```

   The Homebrew binaries of `postgresql@17` are not on your `PATH` by default; they live in
   `$(brew --prefix postgresql@17)/bin`. Use that `psql` and `createdb` below, so you do not talk
   to another PostgreSQL installation by mistake.

2. Run the server on port 5433: set `port = 5433` in its `postgresql.conf` (in the data directory,
   `$(brew --prefix)/var/postgresql@17` by default), then start it:

   ```sh
   brew services start postgresql@17
   ```

3. Create the two databases, `grimoire` for development and `grimoire_test` for the tests:

   ```sh
   PG="$(brew --prefix postgresql@17)/bin"
   "$PG/createdb" -p 5433 grimoire
   "$PG/createdb" -p 5433 grimoire_test
   ```

   The first migration runs `CREATE EXTENSION IF NOT EXISTS vector`, so the role you connect
   with must be allowed to create extensions (the Homebrew default role is a superuser).

4. Configure the environment. `.env.example` lists the variables, with placeholders:

   ```sh
   cp .env.example .env    # replace USER, then:
   set -a; . ./.env; set +a
   ```

   The connection string is read from `DATABASE_URL` only; there is no default. It must state
   the host, the port and the database name explicitly, otherwise the commands refuse it: the
   PostgreSQL driver would fill the missing parts from `PG*` variables or from its defaults
   (port 5432) and could connect to another instance. In the examples below, replace `USER`
   with your PostgreSQL role.

   The Ollama server is read from `OLLAMA_HOST` only, with no default: an `http://` or
   `https://` URL with a host, e.g. `http://localhost:11434`. Pull the embedding model once with
   `ollama pull qwen3-embedding:0.6b`; nothing in the project pulls it.

   The tests never read `DATABASE_URL`: integration tests read `TEST_DATABASE_URL`, which
   `.env.example` leaves commented out, so loading `.env` does not turn them on. To enable
   them, uncomment it in `.env` or set it for one run (see [Build and test](#build-and-test)).
   It follows the same rules and must point at `grimoire_test`.

## End to end, from a clean checkout

After the [local setup](#local-setup-macos-homebrew) above, the shortest path to a question:

```sh
brew services start postgresql@17      # PostgreSQL on port 5433
ollama serve                           # in another terminal, unless the Ollama app is running
set -a; . ./.env; set +a               # DATABASE_URL and OLLAMA_HOST
make migrate                           # create the schema
scripts/srd-download.sh                # SRD Markdown into data/srd/
make srd                               # store the SRD chunks and embed them with Ollama
go run ./cmd/ask "Fireball"            # print the SRD passages found
```

Each step is detailed below: [Migrations](#migrations), [SRD ingestion](#srd-ingestion),
[Ask a rules question](#ask-a-rules-question).

## Migrations

Migrations live in `internal/db/migrations` and are applied with [goose](https://github.com/pressly/goose),
embedded in the `ingest` command. They are never applied automatically: run them explicitly,
once per database.

```sh
DATABASE_URL="postgres://USER@localhost:5433/grimoire?sslmode=disable" make migrate
DATABASE_URL="postgres://USER@localhost:5433/grimoire_test?sslmode=disable" make migrate
```

Running it again when the database is up to date applies nothing and exits 0.

## SRD ingestion

Get the SRD Markdown with `scripts/srd-download.sh` (see [docs/srd-source.md](docs/srd-source.md)),
apply the migrations, then:

```sh
make srd-dry-run   # chunk report only, no database
make srd           # store the chunks in the database at DATABASE_URL
```

`make srd` upserts the chunks into the `srd_chunks` table by id and deletes the stored chunks
that are no longer in the file, so running it again on the same file changes nothing. It prints
how many chunks were inserted, updated, unchanged and deleted, and the number of rows stored.
A run that would delete more than 5% of the stored chunks (a truncated or wrong file) changes
nothing and fails; if the deletions are intended, run
`go run ./cmd/ingest srd -allow-large-delete [file]`.
The table has a full-text index over each chunk's title, short citation path and text, used by
the keyword search in `internal/search`.

`make srd` then embeds the chunks with the Ollama server at `OLLAMA_HOST` (model
`qwen3-embedding:0.6b`, 1024 dimensions, batches of 32). The text embedded for a chunk is its
short citation path, a blank line, then its text. Each row stores its embedding (`vector(1024)`,
no ANN index: search scans them all), the model name and the dimension. Only the chunks without
an embedding from the current model are embedded: a chunk whose path and text are unchanged
keeps its embedding, so a second run embeds nothing. It prints how many chunks were embedded and
kept, how long it took, and the rows per embedding model. When there is nothing to embed, the
provider is not contacted.

- Long input is never truncated: every call asks for an 8,192-token context (the model supports
  32,768; Ollama's default is 4,096) and sets `truncate` to false, so Ollama refuses an input
  that is too long instead of cutting it. Such chunks are listed with their estimated size and
  the run fails after embedding the others.
- Transient errors (network, HTTP 429 or 5xx) are retried 3 times, after 1, 2 and 4 seconds.
  A persistent error makes the command exit non-zero with Ollama's message; the chunks embedded
  before it are kept.
- A provider dimension other than the column's makes the command fail before embedding anything.
- Mixed models: batches are committed one at a time, so a run interrupted during a change of model
  leaves rows from both models until a run succeeds. Their vectors are not comparable, so **a
  vector search must only use the rows whose `embedding_model` is the configured model**. The run
  fails if, at its end, a row has no embedding from the current model (for example because its
  text changed during the run); run it again.
- `embedding_model` stores the Ollama tag (`qwen3-embedding:0.6b`), not the model digest:
  re-pulling a different model under the same tag is not detected.

## Ask a rules question

`cmd/ask` runs the hybrid search (keyword and vector, merged by reciprocal rank fusion) over
the SRD chunks in the database at `DATABASE_URL` and prints the passages found, best first.
Without `-answer` it generates no answer and calls no text-generation API: it is for judging
retrieval.

```sh
go run ./cmd/ask "Fireball"
go run ./cmd/ask -json -limit 5 "can I hit someone who walks away from me"
go run ./cmd/ask -h      # all flags, and the JSON fields
```

- Each passage shows its rank, chunk id, citation path, kind, the method(s) that found it
  (`keyword`, `vector` or `both`), its rank in each method's list ("not found" when that method
  did not find it, "not searched" when that method did not run), and an excerpt (the JSON output
  has the full text). The search latency is printed too, as a measurement.
- The question is embedded by the Ollama server at `OLLAMA_HOST` with the Qwen3 query
  instruction (prefix on) by default; `-no-prefix` embeds it as it is. The default is
  `search.DefaultPrefix`, shared with the retrieval checks; `search.Options` keeps `Prefix: false`
  as its zero value, so callers set it explicitly.
- `-limit n` sets the number of passages (default 8). Hybrid returns at most 40 passages
  (2 × 20 candidates: each method contributes at most 20 chunks), whatever the limit; the output
  says so when the limit is higher.
- `-method keyword` or `-method vector` runs one method only, for debugging; `keyword` needs no
  Ollama.
- `-json` prints one JSON object, documented in `go run ./cmd/ask -h`, for the eval tooling.
  Keep its fields stable. It states the methods that ran (`searched`), the requested and
  effective limits, and the fusion constant `k` and `candidates` used.
- It exits 1 with a message when the question is longer than 1,000 bytes, the database or
  Ollama is unreachable, the migrations were not applied, no SRD chunk was ingested, or no chunk
  has an embedding from the configured model; 2 for a usage error (such as an empty question).
  Errors go to stderr as plain text, also with `-json`: check the exit status.

### Answer mode

`-answer` runs the same hybrid search with its defaults (8 passages; `-limit`, `-method` and
`-no-prefix` are refused), sends the question and the passages (id, citation path, text) to a
generation backend, and streams the answer to stdout. **With the default backend, each run calls
the paid Claude API.**

```sh
export ANTHROPIC_API_KEY=...          # never commit it
go run ./cmd/ask -answer "How much damage does Fireball deal?"
go run ./cmd/ask -answer -json "Can I take two reactions in a round?"
```

- The pipeline (backend and model choice, search, generation, checks, the JSON report and its
  timings) is in `internal/answer`, so the eval harness runs the same code.
- The prompt is in `internal/answer/prompt.go`, the only place it lives. It tells the model to
  answer only from the passages, cite each passage it uses as `[chunk-id]`, and start with
  "The SRD does not say" when the passages do not answer (or write it after the covered part of
  a partly covered question). Its version, a hash of the prompt, is printed with every run;
  every change to it is replayed against the eval set before merge.
- After the answer come the cited ids with their citation paths. A cited id that is not among
  the passages sent is flagged `INVALID`, never dropped. A refusal, or a partly covered answer,
  is reported as such.
- The backend, model, prompt version, tokens, cost and times go to stderr (or into the JSON
  object with `-json`; its fields are documented in `go run ./cmd/ask -h` and read by the eval
  harness, so keep them stable). An unknown cost or usage is printed as "unknown" (`null` in
  JSON).
- Backend: `-backend`, else `GRIMOIRE_BACKEND`, else `claude-api` (the only one for now). Model:
  `GRIMOIRE_MODEL`, else `claude-sonnet-5-5` (the development default until the first
  measurement). With `claude-api`, a missing `ANTHROPIC_API_KEY` exits 1 before any search.

## Retrieval smoke set

`make eval-retrieval` runs the 39 questions of `evals/retrieval-smoke.txt` through the hybrid,
keyword-only and vector-only searches (and hybrid with the prefix off), with `DATABASE_URL` and
`OLLAMA_HOST` set, and prints first-result and recall@8 per group, the rank of each expected
chunk and the misses. It measures only: a low score never fails it. `make eval-retrieval-set`
runs the same measurement on the eval set, per category. See
[evals/README.md](evals/README.md) for the file formats and the reports.

## Build and test

```sh
make build   # binaries in bin/
make vet
make test
```

Integration tests need PostgreSQL. They read their connection string from `TEST_DATABASE_URL`
only, never from `DATABASE_URL`, which is for the application. They run only against the
`grimoire_test` database, and they reset its schema. They never start a service.

- `TEST_DATABASE_URL` unset: the integration tests are skipped with a message. This is the only
  case that skips, so `make test` with only a development `DATABASE_URL` loaded runs the unit
  tests and touches no database.
- `TEST_DATABASE_URL` set: anything that prevents the integration tests from running fails them,
  with a message naming the case: empty, incomplete or malformed URL, unreachable server,
  missing database, failed authentication, or a database other than `grimoire_test`.

```sh
TEST_DATABASE_URL="postgres://USER@localhost:5433/grimoire_test?sslmode=disable" make test
```

Tests that call the real Ollama server read `OLLAMA_HOST`, and are skipped with a message when
it is unset, the server is unreachable or the model is not pulled. The other tests use a fake
embedding provider.

```sh
OLLAMA_HOST="http://localhost:11434" make test
```

Use `go test -v ./...` to see which tests were skipped and why.

## Layout

```
cmd/ingest/        database migrations, SRD chunking dry run, storage and embedding
cmd/ask/           ask a rules question: print the SRD passages found, or (-answer) a cited answer
cmd/evals/         eval runner: retrieval smoke set (see evals/README.md)
internal/db/       connection and embedded migrations
internal/srd/      SRD Markdown split into chunks (see docs/srd-chunking.md), their storage and embeddings
internal/embed/    embedding provider interface; ollama/ is the Ollama provider, embedtest/ a fake
internal/search/   hybrid search over the SRD chunks: keyword (full-text), vector, and their fusion
internal/answer/   answer pipeline: backend choice, prompt, citation and refusal checks, report
internal/dbtest/   helpers for integration tests
evals/             eval questions: retrieval-smoke.txt
```
