package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/florianorpeliere/grimoire/internal/answer"
	"github.com/florianorpeliere/grimoire/internal/embed/embedtest"
	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claude"
	"github.com/florianorpeliere/grimoire/internal/llm/claudecli"
)

// searchDeps are the deps of a run without -answer: creating a generation
// backend fails the test.
func searchDeps(t *testing.T, getenv func(string) string, stdout io.Writer, e newEmbedder) deps {
	t.Helper()
	return deps{getenv: getenv, stdout: stdout, stderr: io.Discard, newEmbedder: e,
		backends: answer.Backends{answer.DefaultBackend: func(func(string) string) (llm.Generator, error) {
			t.Error("a generation backend was created, want none without -answer")
			return nil, errors.New("no backend")
		}}}
}

// fakeBackends returns backends whose default is fake, and counts how many
// times a backend is created.
func fakeBackends(fake llm.Generator, calls *int) answer.Backends {
	return answer.Backends{
		answer.DefaultBackend: func(func(string) string) (llm.Generator, error) { *calls++; return fake, nil },
	}
}

func TestParseArgsAnswer(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    config
		wantMsg string // substring of a usage error
	}{
		{name: "answer", args: []string{"-answer", "Fireball"},
			want: config{question: "Fireball", limit: 8, prefix: true, method: methodHybrid, answer: true}},
		{name: "answer, json, backend", args: []string{"-answer", "-json", "-backend", "other", "Fireball"},
			want: config{question: "Fireball", limit: 8, prefix: true, method: methodHybrid, answer: true, json: true, backend: "other"}},
		{name: "limit with answer", args: []string{"-answer", "-limit", "3", "Fireball"}, wantMsg: "-limit is not allowed with -answer"},
		{name: "default limit with answer", args: []string{"-answer", "-limit", "8", "Fireball"}, wantMsg: "-limit is not allowed with -answer"},
		{name: "method with answer", args: []string{"-answer", "-method", "hybrid", "Fireball"}, wantMsg: "-method is not allowed with -answer"},
		{name: "no-prefix with answer", args: []string{"-answer", "-no-prefix", "Fireball"}, wantMsg: "-no-prefix is not allowed with -answer"},
		{name: "backend without answer", args: []string{"-backend", "claude-api", "Fireball"}, wantMsg: "-backend needs -answer"},
		{name: "empty backend", args: []string{"-answer", "-backend", " ", "Fireball"}, wantMsg: "-backend is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseArgs(tt.args)
			if tt.wantMsg != "" {
				if !errors.Is(err, errUsage) || !strings.Contains(err.Error(), tt.wantMsg) {
					t.Fatalf("err = %v, want a usage error containing %q", err, tt.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// The answer mode checks its backend before anything is searched or
// embedded: these runs never reach the (unreachable) database.
func TestRunAnswerErrors(t *testing.T) {
	const unreachableDB = "postgres://127.0.0.1:1/grimoire_test?sslmode=disable"
	tests := []struct {
		name      string
		args      []string
		env       map[string]string
		wantErr   error
		wantUsage bool
		wantMsg   string
		emptyPath bool // run with an empty PATH
	}{
		{name: "no API key", args: []string{"-answer", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: claude.ErrNoAPIKey},
		{name: "no API key, json", args: []string{"-answer", "-json", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: claude.ErrNoAPIKey},
		{name: "unknown backend flag is a usage error", args: []string{"-answer", "-backend", "nope", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: answer.ErrUnknownBackend, wantUsage: true},
		{name: "unknown backend in the environment is not", args: []string{"-answer", "Fireball"},
			env:     map[string]string{"DATABASE_URL": unreachableDB, answer.EnvBackend: "nope"},
			wantErr: answer.ErrUnknownBackend, wantMsg: "GRIMOIRE_BACKEND: "},
		{name: "CLI backend without the CLI in PATH", args: []string{"-answer", "-backend", claudecli.Backend, "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, emptyPath: true, wantErr: claudecli.ErrNoCLI,
			wantMsg: "backend claude-cli: claude CLI not found in PATH"},
		{name: "key set: reaches the database, calls nothing", args: []string{"-answer", "Fireball"},
			env:     map[string]string{"DATABASE_URL": unreachableDB, claude.EnvAPIKey: "test-key"},
			wantMsg: "cannot reach the database at DATABASE_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.emptyPath {
				t.Setenv("PATH", t.TempDir())
			}
			e := &embedtest.Fake{ModelName: "fake-model", Dim: 4}
			calls := 0
			var out, errOut bytes.Buffer
			err := run(context.Background(), tt.args, deps{getenv: func(k string) string { return tt.env[k] },
				stdout: &out, stderr: &errOut, newEmbedder: countingEmbedder(e, &calls), backends: answer.DefaultBackends})
			if err == nil {
				t.Fatal("err = nil, want an error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			if errors.Is(err, errUsage) != tt.wantUsage {
				t.Errorf("usage error = %v, want %v", errors.Is(err, errUsage), tt.wantUsage)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("err = %q, want it to contain %q", err, tt.wantMsg)
			}
			if tt.wantErr != nil && calls > 0 {
				t.Errorf("the embedder was created %d times, want none before the backend check", calls)
			}
			if out.Len() > 0 || errOut.Len() > 0 {
				t.Errorf("printed %q and %q, want nothing", out.String(), errOut.String())
			}
		})
	}
}

func i64(n int64) *int64     { return &n }
func f64(x float64) *float64 { return &x }

// sampleAnswer is a report as answer.Answer returns it.
func sampleAnswer(text string, cited, invalid []string) answer.Report {
	return answer.Report{
		Answer: text, CitedIDs: cited, InvalidCitedIDs: invalid,
		Passages: []answer.Passage{
			{ID: "spells.fireball", Path: "Spells > Fireball"},
			{ID: "rules-glossary.grappled", Path: "Rules Glossary > Grappled"},
		},
	}
}

func TestWriteCitations(t *testing.T) {
	partial := sampleAnswer("8d6 [spells.fireball]. The SRD does not say the rest.", []string{"spells.fireball"}, nil)
	partial.Partial = true
	refused := sampleAnswer("The SRD does not say: no flanking rule.", nil, nil)
	refused.Refused = true
	tests := []struct {
		name string
		r    answer.Report
		want string
	}{
		{name: "cited", r: sampleAnswer("8d6 [spells.fireball].", []string{"spells.fireball"}, nil),
			want: "\n\nCited: 1\n  [spells.fireball] Spells > Fireball\nRefused: no\n"},
		{name: "invalid flagged, answer ends with a newline",
			r: sampleAnswer("Speed 0 [rules-glossary.grappled][spells.haste]\n",
				[]string{"rules-glossary.grappled", "spells.haste"}, []string{"spells.haste"}),
			want: "\nCited: 2 (1 invalid)\n  [rules-glossary.grappled] Rules Glossary > Grappled\n" +
				"  [spells.haste] INVALID: not among the retrieved passages\nRefused: no\n"},
		{name: "refusal", r: refused, want: "\n\nCited: none\nRefused: yes (\"The SRD does not say\")\n"},
		{name: "partial", r: partial,
			want: "\n\nCited: 1\n  [spells.fireball] Spells > Fireball\nRefused: partly (\"The SRD does not say\" for part of the question)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b bytes.Buffer
			if err := writeCitations(&b, tt.r); err != nil {
				t.Fatal(err)
			}
			if b.String() != tt.want {
				t.Errorf("got  %q\nwant %q", b.String(), tt.want)
			}
		})
	}
}

func TestSummary(t *testing.T) {
	first := 230.4
	tests := []struct {
		name    string
		r       answer.Report
		want    []string
		notWant []string
	}{
		{
			name: "everything known",
			r: answer.Report{Model: "m", StopReason: "end_turn", SearchMS: 12.2, FirstTokenMS: &first, TotalMS: 1500.6,
				Usage:   &answer.Usage{InputTokens: 900, CacheReadInputTokens: 100, OutputTokens: i64(42)},
				CostUSD: f64(0.00231)},
			want: []string{"Tokens: 1000 input (900 uncached, 0 cache write, 100 cache read), 42 output\n",
				"Cost: $0.0023\n", "Time: first token 230 ms, total 1501 ms (search 12 ms)\n"},
			notWant: []string{"Stop reason", "Model reported", "unknown"},
		},
		{
			name: "unknowns, truncated, other model reported",
			r:    answer.Report{Model: "m-20261201", StopReason: "max_tokens", Usage: &answer.Usage{InputTokens: 5}},
			want: []string{"Model reported: m-20261201\n", "Tokens: 5 input (5 uncached, 0 cache write, 0 cache read), output unknown\n",
				"Cost: unknown\n", "Time: first token none, ", "Stop reason: max_tokens\n"},
		},
		{
			name: "no usage",
			r:    answer.Report{Model: "m"},
			want: []string{"Tokens: unknown\n", "Cost: unknown\n"},
		},
		{
			name: "usage known, cost not measured",
			r: answer.Report{Model: "m", CostStatus: answer.CostNotMeasured,
				Usage: &answer.Usage{InputTokens: 3, CacheCreationInputTokens: 700, OutputTokens: i64(40)}},
			want:    []string{"Tokens: 703 input (3 uncached, 700 cache write, 0 cache read), 40 output\n", "Cost: not measured (local development backend)\n"},
			notWant: []string{"unknown", "$"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := summary(tt.r, "m")
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("summary does not contain %q:\n%s", w, got)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(got, w) {
					t.Errorf("summary contains %q:\n%s", w, got)
				}
			}
		})
	}
}

// The usage documents every field of the answer JSON.
func TestUsageAnswer(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[answer.Report](), reflect.TypeFor[answer.Usage]()} {
		for f := range typ.Fields() {
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			if !regexp.MustCompile(`(?m)^ +` + tag + ` `).MatchString(usage) {
				t.Errorf("usage does not document the JSON field %q", tag)
			}
		}
	}
	for _, w := range []string{"-answer", "-backend b", "claude-api", "GRIMOIRE_BACKEND", "claude-sonnet-5-5",
		"GRIMOIRE_MODEL", "ANTHROPIC_API_KEY", `"The SRD does not say"`, "[spells.fireball]",
		"cost in USD: a number, or null when unknown", "tokens used: an object, or null when unknown",
		"claude-cli", `"not_measured"`, "only ANTHROPIC_API_KEY is\n  withheld", "eval tooling must never persist them"} {
		if !strings.Contains(usage, w) {
			t.Errorf("usage does not contain %q", w)
		}
	}
}
