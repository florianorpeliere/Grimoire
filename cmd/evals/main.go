// Command evals runs the evaluation sets. The retrieval subcommand runs the
// retrieval smoke set (evals/retrieval-smoke.txt) through the SRD search and
// reports, per configuration and group, how often an expected chunk comes
// first and how often one is in the top results. It measures only: a low
// score never makes it fail. With the flag -eval-set, it runs the eval set
// (evals/eval-set.txt) instead and reports per category. The check
// subcommand validates the eval set: well-formed records and expected chunk
// ids that are stored chunks. It never calls a text-generation API: the only
// remote calls are to the database at DATABASE_URL and, for retrieval only,
// the Ollama embedding server at OLLAMA_HOST.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/florianorpeliere/grimoire/internal/db"
	"github.com/florianorpeliere/grimoire/internal/embed"
	"github.com/florianorpeliere/grimoire/internal/embed/ollama"
	"github.com/florianorpeliere/grimoire/internal/evalset"
	"github.com/florianorpeliere/grimoire/internal/search"
)

// defaultSmokeFile is the retrieval smoke set, relative to the repository root.
const defaultSmokeFile = "evals/retrieval-smoke.txt"

// top is the number of results scored per question: the ask command's
// default limit.
const top = search.DefaultLimit

var usage = fmt.Sprintf(`usage: evals retrieval [file]
       evals retrieval -eval-set [file]
       evals check [file]

retrieval: runs every question of the retrieval smoke set (default
%[1]s; format in evals/README.md) through the SRD search in
the database at DATABASE_URL, and prints, per configuration and group,
first-result and recall@%[2]d, the rank of each expected chunk id, and the
misses. Configurations:
  hybrid             hybrid search with the ask command's defaults
  keyword            keyword search only (needs no Ollama)
  vector             vector search only, prefix as the ask command's default
  hybrid-prefix-...  hybrid search with the prefix flipped, other defaults kept
Questions are embedded by the Ollama server at OLLAMA_HOST.

Exit status: 0 when every configuration ran, whatever the scores; 1 on error:
an expected id that is not a stored chunk, an unreachable database, or
Ollama unset, unreachable or failing (the keyword results are printed
first); 2 on a usage error.

retrieval -eval-set: the same run on the eval set (default %[3]s),
for its questions that cite chunks (rules, interaction); refusal and
campaign questions are reported as skipped. It prints, per configuration
and category, first-result and recall@%[2]d (an expected id of any citation
group), and for interaction all-groups@%[2]d (an id of every group in the
top %[2]d). Same exit status.

check: parses the eval set (default %[3]s; format in evals/README.md),
reports every malformed record with its line number, checks every expected
chunk id against the chunks stored in the database at DATABASE_URL, then
prints the number of questions per category next to the plan. A count below
plan is not an error. It needs no Ollama and calls no text-generation API.

Exit status: 0 when the file is valid, whatever the counts; 1 on a malformed
record, an unknown chunk id or an unreachable database; 2 on a usage error.
`, defaultSmokeFile, top, evalset.DefaultFile)

// errUsage marks command-line mistakes, reported with exit code 2.
var errUsage = errors.New("invalid usage")

// newEmbedder returns the embedding provider configured by the environment.
type newEmbedder func(getenv func(string) string) (embed.Embedder, error)

func ollamaFromEnv(getenv func(string) string) (embed.Embedder, error) {
	return ollama.FromEnv(getenv)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, ollamaFromEnv)
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(os.Stdout, usage)
	case errors.Is(err, errUsage):
		fmt.Fprintln(os.Stderr, "evals:", err)
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "evals:", err)
		os.Exit(1)
	}
}

// Subcommands. cmdRetrievalSet is not typed as such: it is retrieval with
// the flag flagEvalSet.
const (
	cmdRetrieval    = "retrieval"
	cmdRetrievalSet = "retrieval " + flagEvalSet
	cmdCheck        = "check"
)

// flagEvalSet makes retrieval run the eval set instead of the smoke set.
const flagEvalSet = "-eval-set"

// defaultFiles is the file of each subcommand when none is given.
var defaultFiles = map[string]string{
	cmdRetrieval: defaultSmokeFile, cmdRetrievalSet: evalset.DefaultFile, cmdCheck: evalset.DefaultFile}

// parseArgs returns the subcommand and the file named by the command line.
// retrieval followed by the flag flagEvalSet is returned as cmdRetrievalSet.
func parseArgs(args []string) (cmd, file string, err error) {
	if len(args) == 0 {
		return "", "", fmt.Errorf("%w: the subcommand is missing", errUsage)
	}
	cmd = args[0]
	switch cmd {
	case "-h", "-help", "--help", "help":
		return "", "", flag.ErrHelp
	case cmdRetrieval, cmdCheck:
	default:
		return "", "", fmt.Errorf("%w: unknown subcommand %q (want %s or %s)", errUsage, cmd, cmdRetrieval, cmdCheck)
	}
	rest := args[1:]
	if cmd == cmdRetrieval && len(rest) > 0 && (rest[0] == flagEvalSet || rest[0] == "-"+flagEvalSet) {
		cmd, rest = cmdRetrievalSet, rest[1:]
	}
	switch len(rest) {
	case 0:
		return cmd, defaultFiles[cmd], nil
	case 1:
		if strings.HasPrefix(rest[0], "-") {
			if rest[0] == "-h" || rest[0] == "-help" || rest[0] == "--help" {
				return "", "", flag.ErrHelp
			}
			return "", "", fmt.Errorf("%w: unknown flag %q", errUsage, rest[0])
		}
		return cmd, rest[0], nil
	default:
		return "", "", fmt.Errorf("%w: expected at most one file, got %d arguments", errUsage, len(rest))
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, newEmbedder newEmbedder) error {
	cmd, file, err := parseArgs(args)
	if err != nil {
		return err
	}
	switch cmd {
	case cmdCheck:
		return runCheck(ctx, file, getenv, stdout)
	case cmdRetrievalSet:
		qs, err := evalset.Read(file)
		if err != nil {
			return err
		}
		scored := setScored(qs)
		return runRetrieval(ctx, file, setProbes(scored), getenv, stdout, newEmbedder,
			func(w io.Writer, h header, results []result) error { return writeSetReport(w, h, qs, scored, results) })
	}
	qs, err := readSmoke(file)
	if err != nil {
		return err
	}
	return runRetrieval(ctx, file, smokeProbes(qs), getenv, stdout, newEmbedder,
		func(w io.Writer, h header, results []result) error { return writeReport(w, h, qs, results) })
}

// runRetrieval runs the questions of file, as probes, through every
// configuration and prints the report with write. Before any search, it
// fails if an expected id is not a stored chunk. Without Ollama, the keyword
// configuration still runs and is reported, then the run fails.
func runRetrieval(ctx context.Context, file string, ps []probe, getenv func(string) string, stdout io.Writer,
	newEmbedder newEmbedder, write func(io.Writer, header, []result) error) error {
	dbURL, err := db.URLFromEnv(getenv)
	if err != nil {
		return err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := db.Open(pingCtx, dbURL)
	if err != nil {
		return explainDB(err)
	}
	defer conn.Close()
	known, err := storedIDs(ctx, conn)
	if err != nil {
		return err
	}
	if unknown := unknownIDs(ps, known); len(unknown) > 0 {
		return fmt.Errorf("%s: %d expected chunk id(s) are not stored chunks (check them against ingest srd -dry-run): %s",
			file, len(unknown), strings.Join(unknown, ", "))
	}

	// Without Ollama (not configured, unreachable, or failing), keyword still
	// runs; the others are skipped and the run fails after printing the
	// report.
	e, ollamaErr := newEmbedder(getenv)
	if ollamaErr == nil {
		e = taggedEmbedder{e}
	}
	results, err := runAll(ctx, ps, configs(conn, e), top, ollamaErr)
	if err != nil {
		return err
	}
	h := header{File: file, Top: top}
	if ollamaReached(results) {
		h.Model = e.Model()
	}
	if err := write(stdout, h, results); err != nil {
		return err
	}
	if err := skipped(results); err != nil {
		return fmt.Errorf("only the configurations without Ollama ran: cannot use the Ollama server at %s: %w", ollama.EnvHost, err)
	}
	return nil
}

func readSmoke(file string) ([]question, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	qs, err := parseSmoke(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return qs, nil
}

// configs returns the configurations of the run, in report order. The
// hybrid defaults are the ask command's: search.DefaultPrefix, DefaultK,
// DefaultCandidates and a limit of top.
func configs(conn *sql.DB, e embed.Embedder) []config {
	hybrid := func(prefix bool) searchFunc {
		return func(ctx context.Context, q string) ([]string, error) {
			hits, err := search.Hybrid(ctx, conn, e, q, search.Options{
				K: search.DefaultK, Candidates: search.DefaultCandidates, Limit: top, Prefix: prefix})
			ids := make([]string, len(hits))
			for i, h := range hits {
				ids[i] = h.ID
			}
			return ids, err
		}
	}
	keyword := func(ctx context.Context, q string) ([]string, error) {
		rs, err := search.Keyword(ctx, conn, q, top)
		return resultIDs(rs), err
	}
	vector := func(ctx context.Context, q string) ([]string, error) {
		vecs, err := e.Embed(ctx, []string{search.QueryText(q, search.DefaultPrefix)})
		if err != nil {
			return nil, fmt.Errorf("embed the question: %w", err)
		}
		if len(vecs) != 1 {
			return nil, fmt.Errorf("embed the question: got %d vectors, want 1", len(vecs))
		}
		rs, err := search.Vector(ctx, conn, e.Model(), vecs[0], top)
		return resultIDs(rs), err
	}
	return []config{
		{Name: "hybrid", Ollama: true, Search: hybrid(search.DefaultPrefix),
			Desc: fmt.Sprintf("hybrid, ask defaults: prefix %s, k %d, candidates %d, limit %d",
				onOff(search.DefaultPrefix), search.DefaultK, search.DefaultCandidates, top)},
		{Name: "keyword", Search: keyword,
			Desc: fmt.Sprintf("keyword only (full-text), limit %d", top)},
		{Name: "vector", Ollama: true, Search: vector,
			Desc: fmt.Sprintf("vector only, prefix %s, limit %d", onOff(search.DefaultPrefix), top)},
		{Name: "hybrid-prefix-" + onOff(!search.DefaultPrefix), Ollama: true, Search: hybrid(!search.DefaultPrefix),
			Desc: fmt.Sprintf("hybrid, prefix %s, other options as hybrid", onOff(!search.DefaultPrefix))},
	}
}

func resultIDs(rs []search.Result) []string {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.ID
	}
	return ids
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// storedIDs returns the ids of the stored SRD chunks. It fails when the
// schema or the chunks are missing, so that they cannot pass for unknown ids.
func storedIDs(ctx context.Context, conn *sql.DB) (map[string]bool, error) {
	var exists bool
	if err := conn.QueryRowContext(ctx, "SELECT to_regclass('srd_chunks') IS NOT NULL").Scan(&exists); err != nil {
		return nil, fmt.Errorf("check the SRD chunks: %w", err)
	}
	if !exists {
		return nil, errors.New("the database has no srd_chunks table: apply the migrations first (ingest migrate)")
	}
	rows, err := conn.QueryContext(ctx, "SELECT id FROM srd_chunks")
	if err != nil {
		return nil, fmt.Errorf("read the SRD chunk ids: %w", err)
	}
	defer rows.Close()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read the SRD chunk ids: %w", err)
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the SRD chunk ids: %w", err)
	}
	if len(ids) == 0 {
		return nil, errors.New("no SRD chunk in the database: ingest the SRD first (ingest srd)")
	}
	return ids, nil
}

// explainDB adds a hint to a failed connection, as the ask command does.
func explainDB(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("the database server at %s refused the connection: %w", db.EnvURL, err)
	}
	return fmt.Errorf("cannot reach the database at %s (is PostgreSQL running?): %w", db.EnvURL, err)
}
