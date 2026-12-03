# Common commands. migrate, eval-retrieval, eval-retrieval-set and eval-check
# read DATABASE_URL (and the two eval-retrieval targets OLLAMA_HOST) from the
# environment; test reads TEST_DATABASE_URL only, and skips the integration
# tests when it is unset.

.PHONY: build vet test migrate srd-dry-run srd eval-retrieval eval-retrieval-set eval-check

build:
	go build -o bin/ ./...

vet:
	go vet ./...

test:
	go test -count=1 ./...

migrate:
	go run ./cmd/ingest migrate

srd-dry-run:
	go run ./cmd/ingest srd -dry-run

srd:
	go run ./cmd/ingest srd

eval-retrieval:
	go run ./cmd/evals retrieval

eval-retrieval-set:
	go run ./cmd/evals retrieval -eval-set

eval-check:
	go run ./cmd/evals check
