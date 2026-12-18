package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/florianorpeliere/grimoire/internal/answer"
	"github.com/florianorpeliere/grimoire/internal/embed/embedtest"
	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claude"
	"github.com/florianorpeliere/grimoire/internal/llm/llmtest"
)

// searchDeps are the deps of a run without -answer: creating a generation
// backend fails the test.
func searchDeps(t *testing.T, getenv func(string) string, stdout io.Writer, e newEmbedder) deps {
	t.Helper()
	return deps{getenv: getenv, stdout: stdout, stderr: io.Discard, newEmbedder: e,
		backends: map[string]newGenerator{defaultBackend: func(func(string) string) (llm.Generator, error) {
			t.Error("a generation backend was created, want none without -answer")
			return nil, errors.New("no backend")
		}}}
}

// fakeBackends returns backends whose default is fake, and counts how many
// times a backend is created.
func fakeBackends(fake llm.Generator, calls *int) map[string]newGenerator {
	return map[string]newGenerator{
		defaultBackend: func(func(string) string) (llm.Generator, error) { *calls++; return fake, nil },
		"other":        func(func(string) string) (llm.Generator, error) { *calls++; return fake, nil },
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

func TestNewGeneration(t *testing.T) {
	fake := &llmtest.Fake{}
	tests := []struct {
		name        string
		flag        string
		env         map[string]string
		real        bool // use the real backends instead of fakes
		wantBackend string
		wantModel   string
		wantErr     error
		wantMsg     string
	}{
		{name: "default backend is the Claude API, default model", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key"},
			wantBackend: claude.Backend, wantModel: "claude-sonnet-5-5"},
		{name: "model from the environment", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key", llm.EnvModel: "claude-haiku-5-5"},
			wantBackend: claude.Backend, wantModel: "claude-haiku-5-5"},
		{name: "blank model takes the default", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key", llm.EnvModel: "  "},
			wantBackend: claude.Backend, wantModel: defaultModel},
		{name: "backend from the environment", env: map[string]string{envBackend: "other"},
			wantBackend: llmtest.DefaultName, wantModel: defaultModel},
		{name: "flag wins over the environment", flag: defaultBackend, env: map[string]string{envBackend: "nope"},
			wantBackend: llmtest.DefaultName, wantModel: defaultModel},
		{name: "no API key", real: true, env: map[string]string{}, wantErr: claude.ErrNoAPIKey,
			wantMsg: "backend claude-api: ANTHROPIC_API_KEY is not set"},
		{name: "blank API key", real: true, env: map[string]string{claude.EnvAPIKey: " "}, wantErr: claude.ErrNoAPIKey},
		{name: "unknown backend flag", flag: "nope", wantErr: errUsage, wantMsg: `unknown backend "nope" (want one of: claude-api, other)`},
		{name: "unknown backend in the environment", env: map[string]string{envBackend: "nope"},
			wantMsg: `GRIMOIRE_BACKEND: unknown backend "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			bs := fakeBackends(fake, &calls)
			if tt.real {
				bs = backends
			}
			g, err := newGeneration(tt.flag, func(k string) string { return tt.env[k] }, bs)
			if tt.wantErr != nil || tt.wantMsg != "" {
				if err == nil {
					t.Fatal("err = nil, want an error")
				}
				if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantMsg) {
					t.Errorf("err = %q, want it to contain %q", err, tt.wantMsg)
				}
				if errors.Is(err, errUsage) != errors.Is(tt.wantErr, errUsage) {
					t.Errorf("usage error = %v, want %v", errors.Is(err, errUsage), errors.Is(tt.wantErr, errUsage))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g.Name() != tt.wantBackend || g.model != tt.wantModel {
				t.Errorf("backend %s, model %s; want %s, %s", g.Name(), g.model, tt.wantBackend, tt.wantModel)
			}
		})
	}
}

// The answer mode checks its backend before anything is searched or
// embedded: these runs never reach the (unreachable) database.
func TestRunAnswerErrors(t *testing.T) {
	const unreachableDB = "postgres://127.0.0.1:1/grimoire_test?sslmode=disable"
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		wantErr error
		wantMsg string
	}{
		{name: "no API key", args: []string{"-answer", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: claude.ErrNoAPIKey},
		{name: "no API key, json", args: []string{"-answer", "-json", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: claude.ErrNoAPIKey},
		{name: "unknown backend", args: []string{"-answer", "-backend", "nope", "Fireball"},
			env: map[string]string{"DATABASE_URL": unreachableDB}, wantErr: errUsage},
		{name: "key set: reaches the database, calls nothing", args: []string{"-answer", "Fireball"},
			env:     map[string]string{"DATABASE_URL": unreachableDB, claude.EnvAPIKey: "test-key"},
			wantMsg: "cannot reach the database at DATABASE_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &embedtest.Fake{ModelName: "fake-model", Dim: 4}
			calls := 0
			var out, errOut bytes.Buffer
			err := run(context.Background(), tt.args, deps{getenv: func(k string) string { return tt.env[k] },
				stdout: &out, stderr: &errOut, newEmbedder: countingEmbedder(e, &calls), backends: backends})
			if err == nil {
				t.Fatal("err = nil, want an error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("err = %q, want it to contain %q", err, tt.wantMsg)
			}
			if tt.wantMsg == "" && calls > 0 {
				t.Errorf("the embedder was created %d times, want none before the backend check", calls)
			}
			if out.Len() > 0 || errOut.Len() > 0 {
				t.Errorf("printed %q and %q, want nothing", out.String(), errOut.String())
			}
		})
	}
}

// answerHits are the retrieved passages of the generate tests.
var answerHits = []result{
	{Rank: 1, ID: "spells.fireball", Path: "Spells > Fireball", Text: "8d6 Fire damage."},
	{Rank: 2, ID: "rules-glossary.grappled", Path: "Rules Glossary > Grappled", Text: "Speed 0."},
}

func i64(n int64) *int64     { return &n }
func f64(x float64) *float64 { return &x }
func answerReportFor(q string) report {
	return report{Question: q, Results: answerHits, latency: 12 * time.Millisecond}
}

// recorder is a writer that records every write, to check streaming.
type recorder struct{ writes []string }

func (r *recorder) Write(p []byte) (int, error) {
	r.writes = append(r.writes, string(p))
	return len(p), nil
}

func TestGenerateText(t *testing.T) {
	usage := &llm.Usage{InputTokens: 900, CacheReadInputTokens: 100, OutputTokens: i64(42)}
	tests := []struct {
		name    string
		fake    *llmtest.Fake
		want    []string // substrings of stdout, after the streamed deltas
		wantErr []string // substrings of stderr
		notErr  []string
	}{
		{
			name: "cited answer",
			fake: &llmtest.Fake{
				Deltas: []string{"It deals 8d6 ", "Fire damage [spells", ".fireball]."},
				Result: llm.Result{StopReason: "end_turn", Usage: usage, CostUSD: f64(0.00231)},
			},
			want: []string{"It deals 8d6 Fire damage [spells.fireball].\n\nCited: 1\n  [spells.fireball] Spells > Fireball\nRefused: no\n"},
			wantErr: []string{
				"Backend: fake, model claude-sonnet-5-5, prompt " + answer.Version() + "\n",
				"Tokens: 1000 input (900 uncached, 0 cache write, 100 cache read), 42 output\n",
				"Cost: $0.0023\n", "Time: first token ", "ms, total ", "(search 12 ms)\n",
			},
			notErr: []string{"Stop reason", "Model reported"},
		},
		{
			name: "invalid citation flagged",
			fake: &llmtest.Fake{Deltas: []string{"Speed 0 [rules-glossary.grappled][spells.haste]\n"}},
			want: []string{"Speed 0 [rules-glossary.grappled][spells.haste]\n\nCited: 2 (1 invalid)\n" +
				"  [rules-glossary.grappled] Rules Glossary > Grappled\n" +
				"  [spells.haste] INVALID: not among the retrieved passages\n"},
			wantErr: []string{"Tokens: unknown\n", "Cost: unknown\n"},
		},
		{
			name:    "refusal",
			fake:    &llmtest.Fake{Deltas: []string{"The SRD does not say: no flanking rule."}},
			want:    []string{"\n\nCited: none\nRefused: yes (\"The SRD does not say\")\n"},
			wantErr: []string{"Tokens: unknown"},
		},
		{
			name: "partial, truncated, other model reported",
			fake: &llmtest.Fake{Deltas: []string{"8d6 [spells.fireball]. The SRD does not say: the rest."},
				Result: llm.Result{Model: "claude-sonnet-5-5-20261201", StopReason: "max_tokens",
					Usage: &llm.Usage{InputTokens: 5}}},
			want:    []string{"Refused: partly (\"The SRD does not say\" for part of the question)\n"},
			wantErr: []string{"Model reported: claude-sonnet-5-5-20261201\n", "Tokens: 5 input (5 uncached, 0 cache write, 0 cache read), output unknown\n", "Stop reason: max_tokens\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := &recorder{}
			var errOut bytes.Buffer
			g := generator{Generator: tt.fake, model: defaultModel}
			if err := generate(context.Background(), g, answerReportFor("Q?"), time.Now().Add(-12*time.Millisecond), false, out, &errOut); err != nil {
				t.Fatal(err)
			}
			// The deltas are written as they arrive, in order, before anything else.
			if n := len(tt.fake.Deltas); len(out.writes) < n || !reflect.DeepEqual(out.writes[:n], tt.fake.Deltas) {
				t.Errorf("writes = %q, want the deltas %q first", out.writes, tt.fake.Deltas)
			}
			stdout := strings.Join(out.writes, "")
			for _, w := range tt.want {
				if !strings.Contains(stdout, w) {
					t.Errorf("stdout does not contain %q:\n%s", w, stdout)
				}
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(errOut.String(), w) {
					t.Errorf("stderr does not contain %q:\n%s", w, errOut.String())
				}
			}
			for _, w := range tt.notErr {
				if strings.Contains(errOut.String(), w) {
					t.Errorf("stderr contains %q:\n%s", w, errOut.String())
				}
			}
			if strings.Contains(stdout, "Backend:") || strings.Contains(stdout, "Cost:") {
				t.Errorf("the run summary is on stdout:\n%s", stdout)
			}
		})
	}
}

// The prompt sent holds every retrieved passage with its id, path and text,
// in rank order, and the question.
func TestGeneratePrompt(t *testing.T) {
	fake := &llmtest.Fake{Deltas: []string{"x"}}
	g := generator{Generator: fake, model: "m"}
	if err := generate(context.Background(), g, answerReportFor("How hot?"), time.Now(), true, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	want := answer.Request("m", "How hot?", []answer.Passage{
		{ID: "spells.fireball", Path: "Spells > Fireball", Text: "8d6 Fire damage."},
		{ID: "rules-glossary.grappled", Path: "Rules Glossary > Grappled", Text: "Speed 0."},
	})
	if !reflect.DeepEqual(reqs[0], want) {
		t.Errorf("request = %#v\nwant %#v", reqs[0], want)
	}
	text := reqs[0].Messages[0].Text
	first := strings.Index(text, `<passage id="spells.fireball" path="Spells > Fireball">`+"\n8d6 Fire damage.")
	second := strings.Index(text, `<passage id="rules-glossary.grappled" path="Rules Glossary > Grappled">`+"\nSpeed 0.")
	if first < 0 || second < first || !strings.HasSuffix(text, "Question: How hot?") {
		t.Errorf("user message lacks the passages in order or the question:\n%s", text)
	}
}

func TestGenerateJSON(t *testing.T) {
	tests := []struct {
		name string
		fake *llmtest.Fake
		want map[string]any // fields checked; the times are checked apart
	}{
		{
			name: "cited, invalid citation, cost known",
			fake: &llmtest.Fake{
				Deltas: []string{"8d6 [spells.fireball]", " and [spells.haste]."},
				Result: llm.Result{StopReason: "end_turn", CostUSD: f64(0.0123),
					Usage: &llm.Usage{InputTokens: 900, CacheCreationInputTokens: 10, CacheReadInputTokens: 100, OutputTokens: i64(42)}},
			},
			want: map[string]any{
				"question": "Q?", "backend": "fake", "model": defaultModel, "prompt_version": answer.Version(),
				"retrieved_ids": []any{"spells.fireball", "rules-glossary.grappled"},
				"answer":        "8d6 [spells.fireball] and [spells.haste].",
				"cited_ids":     []any{"spells.fireball", "spells.haste"}, "invalid_cited_ids": []any{"spells.haste"},
				"refused": false, "partial": false, "stop_reason": "end_turn", "search_ms": 12.0,
				"usage": map[string]any{"input_tokens": 900.0, "cache_creation_input_tokens": 10.0,
					"cache_read_input_tokens": 100.0, "output_tokens": 42.0},
				"cost_usd": 0.0123,
			},
		},
		{
			name: "refusal, usage and cost unknown",
			fake: &llmtest.Fake{BackendName: "claude-cli", Deltas: []string{"The SRD does not say: no."}},
			want: map[string]any{
				"backend": "claude-cli", "answer": "The SRD does not say: no.",
				"cited_ids": []any{}, "invalid_cited_ids": []any{},
				"refused": true, "partial": false, "stop_reason": "", "usage": nil, "cost_usd": nil,
			},
		},
		{
			name: "partial, output count unknown",
			fake: &llmtest.Fake{Deltas: []string{"8d6 [spells.fireball]; the SRD does not say the rest."},
				Result: llm.Result{Usage: &llm.Usage{InputTokens: 5}}},
			want: map[string]any{
				"refused": false, "partial": true,
				"usage": map[string]any{"input_tokens": 5.0, "cache_creation_input_tokens": 0.0,
					"cache_read_input_tokens": 0.0, "output_tokens": nil},
			},
		},
		{
			name: "no text",
			fake: &llmtest.Fake{},
			want: map[string]any{"answer": "", "cited_ids": []any{}, "time_to_first_token_ms": nil},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			g := generator{Generator: tt.fake, model: defaultModel}
			if err := generate(context.Background(), g, answerReportFor("Q?"), time.Now(), true, &out, &errOut); err != nil {
				t.Fatal(err)
			}
			if errOut.Len() > 0 {
				t.Errorf("stderr = %q, want nothing with -json", errOut.String())
			}
			var got map[string]any
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("invalid JSON: %v\n%s", err, out.String())
			}
			for k, w := range tt.want {
				if v, ok := got[k]; !ok || !reflect.DeepEqual(v, w) {
					t.Errorf("%s = %#v, want %#v", k, v, w)
				}
			}
			// Every field is always present, so the eval harness can rely on them.
			for f := range reflect.TypeFor[answerReport]().Fields() {
				if _, ok := got[f.Tag.Get("json")]; !ok {
					t.Errorf("field %s missing", f.Tag.Get("json"))
				}
			}
			total, _ := got["total_ms"].(float64)
			if first, ok := got["time_to_first_token_ms"].(float64); ok && (first < 0 || first > total) {
				t.Errorf("time_to_first_token_ms %v, want between 0 and total_ms %v", first, total)
			}
		})
	}
}

// A failed generation still reports what it used, on stderr, and the text
// already streamed stays on stdout; with -json nothing goes to stdout.
func TestGenerateError(t *testing.T) {
	cut := errors.New("stream cut")
	tests := []struct {
		name       string
		json       bool
		wantStdout string
	}{
		{name: "text", wantStdout: "It deals\n"},
		{name: "json", json: true, wantStdout: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &llmtest.Fake{Deltas: []string{"It deals"}, Err: cut,
				Result: llm.Result{Usage: &llm.Usage{InputTokens: 1000}}}
			var out, errOut bytes.Buffer
			err := generate(context.Background(), generator{Generator: fake, model: "m"}, answerReportFor("Q?"), time.Now(), tt.json, &out, &errOut)
			if !errors.Is(err, cut) || !strings.HasPrefix(err.Error(), "generate the answer: ") {
				t.Errorf("err = %v, want it to wrap %v", err, cut)
			}
			if out.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", out.String(), tt.wantStdout)
			}
			for _, w := range []string{"Backend: fake, model m, prompt ", "Tokens: 1000 input", "output unknown", "Cost: unknown"} {
				if !strings.Contains(errOut.String(), w) {
					t.Errorf("stderr does not contain %q:\n%s", w, errOut.String())
				}
			}
			if strings.Count(errOut.String(), "Backend:") != 1 {
				t.Errorf("stderr names the backend %d times, want once:\n%s", strings.Count(errOut.String(), "Backend:"), errOut.String())
			}
		})
	}
}

// The usage documents every field of the answer JSON.
func TestUsageAnswer(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[answerReport](), reflect.TypeFor[usageJSON]()} {
		for f := range typ.Fields() {
			tag := f.Tag.Get("json")
			if !regexp.MustCompile(`(?m)^ +` + tag + ` `).MatchString(usage) {
				t.Errorf("usage does not document the JSON field %q", tag)
			}
		}
	}
	for _, w := range []string{"-answer", "-backend b", "claude-api", "GRIMOIRE_BACKEND", "claude-sonnet-5-5",
		"GRIMOIRE_MODEL", "ANTHROPIC_API_KEY", `"The SRD does not say"`, "[spells.fireball]"} {
		if !strings.Contains(usage, w) {
			t.Errorf("usage does not contain %q", w)
		}
	}
}
