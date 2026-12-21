package claudecli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claudecli"
)

// The fake CLI is this test binary running TestFakeCLI. These variables
// script it; the tests set them, and the fake inherits them.
const (
	envFake    = "GRIMOIRE_FAKE_CLI"         // "1" in the fake process
	envFixture = "GRIMOIRE_FAKE_CLI_FIXTURE" // file replayed to stdout
	envRaw     = "GRIMOIRE_FAKE_CLI_RAW"     // text written to stdout after the fixture
	envRecord  = "GRIMOIRE_FAKE_CLI_RECORD"  // file the fake writes what it received to
	envHang    = "GRIMOIRE_FAKE_CLI_HANG"    // "1": wait a minute before exiting
	envExit    = "GRIMOIRE_FAKE_CLI_EXIT"    // exit status
	envStderr  = "GRIMOIRE_FAKE_CLI_STDERR"  // text written to stderr
)

// received is what the fake CLI got from Generate.
type received struct {
	Args        []string
	Stdin       string
	Dir         string
	DirFiles    int
	HasAPIKey   bool
	HasThinking bool
	MaxTokens   string
}

// TestFakeCLI is the fake claude program. It does nothing in a normal test
// run.
func TestFakeCLI(t *testing.T) {
	if os.Getenv(envFake) != "1" {
		return
	}
	args := os.Args
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[i+1:]
	}
	stdin, _ := io.ReadAll(os.Stdin)
	dir, _ := os.Getwd()
	entries, _ := os.ReadDir(dir)
	_, hasKey := os.LookupEnv("ANTHROPIC_API_KEY")
	_, hasThinking := os.LookupEnv("MAX_THINKING_TOKENS")
	if path := os.Getenv(envRecord); path != "" {
		b, _ := json.Marshal(received{Args: args, Stdin: string(stdin), Dir: dir, DirFiles: len(entries),
			HasAPIKey: hasKey, HasThinking: hasThinking, MaxTokens: os.Getenv("CLAUDE_CODE_MAX_OUTPUT_TOKENS")})
		_ = os.WriteFile(path, b, 0o600)
	}
	if path := os.Getenv(envFixture); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(3)
		}
		os.Stdout.Write(b)
	}
	os.Stdout.WriteString(os.Getenv(envRaw))
	os.Stderr.WriteString(os.Getenv(envStderr))
	if os.Getenv(envHang) == "1" {
		time.Sleep(time.Minute)
	}
	code := 0
	fmt.Sscan(os.Getenv(envExit), &code)
	os.Exit(code)
}

// fake sets up the fake CLI for one test and returns it with the path of
// its record.
func fake(t *testing.T, env map[string]string) (*claudecli.CLI, string) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "received.json")
	t.Setenv(envFake, "1")
	t.Setenv(envRecord, record)
	for _, k := range []string{envFixture, envRaw, envHang, envExit, envStderr} {
		t.Setenv(k, env[k])
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return claudecli.NewFake(exe, "TestFakeCLI"), record
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func request(maxTokens int) llm.Request {
	return llm.Request{Model: "claude-sonnet-5-5", System: "Answer briefly.", MaxTokens: maxTokens,
		Messages: []llm.Message{{Role: llm.RoleUser, Text: "--model opus; $(echo hi) \"quoted\"\nName the primary colors."}}}
}

func i64(n int64) *int64 { return &n }

func TestGenerate(t *testing.T) {
	answer := fixture(t, "answer.jsonl")
	b, err := os.ReadFile(answer)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(strings.TrimSpace(string(b)), "\n")
	noResult := strings.Join(lines[:len(lines)-1], "")
	answerDeltas := []string{"The three", " traditional primary colors of", " paint are red, yellow", ", and blue (",
		"while", " in mod", "ern color", " theory for", " printing, they", "'re", " cyan, magenta,", " and yellow)."}

	tests := []struct {
		name       string
		env        map[string]string
		maxTokens  int
		wantDeltas []string
		wantStop   string
		wantModel  string // "" means claude-sonnet-5-5
		wantUsage  *llm.Usage
		wantErr    error
		wantMsg    string
	}{
		{name: "recorded answer", env: map[string]string{envFixture: answer},
			wantDeltas: answerDeltas, wantStop: "end_turn",
			wantUsage: &llm.Usage{InputTokens: 2, CacheCreationInputTokens: 691, CacheCreation1hInputTokens: 691, OutputTokens: i64(51)}},
		{name: "thinking is not streamed", env: map[string]string{envFixture: fixture(t, "thinking.jsonl")}, maxTokens: 40,
			wantDeltas: []string{"Red, yellow", " and blue."}, wantStop: "max_tokens",
			wantUsage: &llm.Usage{InputTokens: 3, CacheReadInputTokens: 700, OutputTokens: i64(40)}},
		{name: "error result and exit 1", env: map[string]string{envFixture: fixture(t, "model_error.jsonl"), envExit: "1"},
			wantUsage: &llm.Usage{OutputTokens: i64(0)}, wantModel: "not-a-real-model",
			wantErr: claudecli.ErrCLI, wantMsg: "issue with the selected model (not-a-real-model)"},
		{name: "error result and exit 0", env: map[string]string{envRaw: `{"type":"result","subtype":"error_during_execution","is_error":true}` + "\n"},
			wantErr: claudecli.ErrCLI, wantMsg: "the run failed (error_during_execution)"},
		{name: "non-zero exit after a full answer", env: map[string]string{envFixture: answer, envExit: "2", envStderr: "boom"},
			wantDeltas: answerDeltas, wantStop: "end_turn",
			wantUsage: &llm.Usage{InputTokens: 2, CacheCreationInputTokens: 691, CacheCreation1hInputTokens: 691, OutputTokens: i64(51)},
			wantErr:   claudecli.ErrCLI, wantMsg: "exit status 2: boom"},
		{name: "non-zero exit without output", env: map[string]string{envExit: "2", envStderr: "unknown option\n"},
			wantErr: claudecli.ErrCLI, wantMsg: "exit status 2: unknown option"},
		{name: "no result line", env: map[string]string{envRaw: noResult},
			wantDeltas: answerDeltas, wantStop: "end_turn", wantErr: claudecli.ErrIncompleteStream},
		{name: "no output", env: map[string]string{}, wantErr: claudecli.ErrIncompleteStream},
		{name: "line that is not JSON", env: map[string]string{envRaw: lines[0] + "Error: something\n"},
			wantErr: claudecli.ErrMalformedOutput, wantMsg: `line 2: "Error: something"`},
		{name: "JSON without a type", env: map[string]string{envRaw: "{}\n"},
			wantErr: claudecli.ErrMalformedOutput, wantMsg: "line 1"},
		{name: "stream_event without event", env: map[string]string{envRaw: `{"type":"stream_event"}` + "\n"},
			wantErr: claudecli.ErrMalformedOutput, wantMsg: "line 1: stream_event without event"},
		{name: "malformed line after some text", env: map[string]string{envRaw: lines[0] + lines[2] + lines[4] + "[1,2]\n" + lines[5]},
			wantDeltas: answerDeltas[:1], wantErr: claudecli.ErrMalformedOutput, wantMsg: "line 4"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ANTHROPIC_API_KEY", "test-key-not-a-real-secret")
			t.Setenv("MAX_THINKING_TOKENS", "1024")
			cli, record := fake(t, tt.env)
			var deltas []string
			req := request(tt.maxTokens)
			res, err := cli.Generate(context.Background(), req, func(d string) error {
				deltas = append(deltas, d)
				return nil
			})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.wantMsg) {
					t.Fatalf("err = %v, want %v containing %q", err, tt.wantErr, tt.wantMsg)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(deltas, tt.wantDeltas) {
				t.Errorf("deltas = %q, want %q", deltas, tt.wantDeltas)
			}
			if res.Backend != claudecli.Backend || !res.CostNotMeasured || res.CostUSD != nil {
				t.Errorf("backend %q, cost not measured %v, cost %v; want %q, true, nil", res.Backend, res.CostNotMeasured, res.CostUSD, claudecli.Backend)
			}
			if res.StopReason != tt.wantStop {
				t.Errorf("stop reason %q, want %q", res.StopReason, tt.wantStop)
			}
			wantModel := tt.wantModel
			if wantModel == "" {
				wantModel = "claude-sonnet-5-5"
			}
			if res.Model != wantModel {
				t.Errorf("model %q, want %q", res.Model, wantModel)
			}
			if (len(tt.wantDeltas) > 0) != (res.TimeToFirstText > 0) {
				t.Errorf("time to first text %v with %d deltas", res.TimeToFirstText, len(tt.wantDeltas))
			}
			if got, want := fmtUsage(res.Usage), fmtUsage(tt.wantUsage); got != want {
				t.Errorf("usage %s, want %s", got, want)
			}

			var got received
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatalf("the fake CLI did not run: %v", err)
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if want := claudecli.CLIArgs(req.Model, req.System); !slices.Equal(got.Args, want) {
				t.Errorf("args = %q, want %q", got.Args, want)
			}
			if got.Stdin != req.Messages[0].Text {
				t.Errorf("stdin = %q, want the user message", got.Stdin)
			}
			if got.HasAPIKey {
				t.Error("ANTHROPIC_API_KEY was passed to the CLI")
			}
			if got.HasThinking {
				t.Error("MAX_THINKING_TOKENS was passed to the CLI")
			}
			wantMax := fmt.Sprint(claudecli.DefaultMaxTokens)
			if tt.maxTokens > 0 {
				wantMax = fmt.Sprint(tt.maxTokens)
			}
			if got.MaxTokens != wantMax {
				t.Errorf("output cap %q, want %q", got.MaxTokens, wantMax)
			}
			wd, _ := os.Getwd()
			if got.DirFiles != 0 || got.Dir == wd {
				t.Errorf("ran in %q with %d files, want a new empty directory", got.Dir, got.DirFiles)
			}
			if _, err := os.Stat(got.Dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("working directory not removed: %v", err)
			}
		})
	}
}

func fmtUsage(u *llm.Usage) string {
	if u == nil {
		return "nil"
	}
	out := "nil"
	if u.OutputTokens != nil {
		out = fmt.Sprint(*u.OutputTokens)
	}
	return fmt.Sprintf("{in %d, write %d (5m %d, 1h %d), read %d, out %s}", u.InputTokens, u.CacheCreationInputTokens,
		u.CacheCreation5mInputTokens, u.CacheCreation1hInputTokens, u.CacheReadInputTokens, out)
}

// The process is stopped when the caller stops reading: a callback error, a
// cancelled context or a malformed line. The fake would otherwise run for a
// minute, its stdout still open.
func TestGenerateStops(t *testing.T) {
	errStop := errors.New("stop")
	first := `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"Hi"}}}` + "\n"
	tests := []struct {
		name    string
		raw     string // output before the fake hangs
		onText  func(cancel context.CancelFunc) error
		wantErr error
	}{
		{name: "callback error", raw: first, onText: func(context.CancelFunc) error { return errStop }, wantErr: errStop},
		{name: "context cancelled", raw: first, onText: func(cancel context.CancelFunc) error { cancel(); return nil }, wantErr: context.Canceled},
		{name: "malformed line", raw: first + "not json\n", onText: func(context.CancelFunc) error { return nil }, wantErr: claudecli.ErrMalformedOutput},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli, _ := fake(t, map[string]string{envRaw: tt.raw, envHang: "1"})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			start := time.Now()
			calls := 0
			res, err := cli.Generate(ctx, request(0), func(string) error { calls++; return tt.onText(cancel) })
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if d := time.Since(start); d > 20*time.Second {
				t.Errorf("took %v: the process was not stopped", d)
			}
			if calls != 1 || !res.CostNotMeasured {
				t.Errorf("%d calls, cost not measured %v; want 1, true", calls, res.CostNotMeasured)
			}
		})
	}
}

func TestGenerateNoCLI(t *testing.T) {
	cli := claudecli.NewAt(filepath.Join(t.TempDir(), "claude"))
	res, err := cli.Generate(context.Background(), request(0), func(string) error { return nil })
	if !errors.Is(err, claudecli.ErrNoCLI) || !res.CostNotMeasured {
		t.Fatalf("err = %v, cost not measured %v; want ErrNoCLI, true", err, res.CostNotMeasured)
	}
}

func TestNewNoCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := claudecli.New(); !errors.Is(err, claudecli.ErrNoCLI) {
		t.Fatalf("err = %v, want ErrNoCLI", err)
	}
}

// Invalid requests fail before any process starts.
func TestGenerateInvalidRequest(t *testing.T) {
	user := llm.Message{Role: llm.RoleUser, Text: "q"}
	tests := []struct {
		name    string
		req     llm.Request
		wantErr error
		wantMsg string
	}{
		{name: "no model", req: llm.Request{Model: " ", Messages: []llm.Message{user}}, wantErr: llm.ErrNoModel},
		{name: "no messages", req: llm.Request{Model: "m"}, wantErr: claudecli.ErrNoMessages},
		{name: "two messages", req: llm.Request{Model: "m", Messages: []llm.Message{user, user}}, wantMsg: "single user message"},
		{name: "assistant message", req: llm.Request{Model: "m", Messages: []llm.Message{{Role: llm.RoleAssistant, Text: "a"}}}, wantMsg: "single user message"},
		{name: "negative cap", req: llm.Request{Model: "m", MaxTokens: -1, Messages: []llm.Message{user}}, wantMsg: "MaxTokens is -1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli := claudecli.NoProcess(func() { t.Fatal("a process was started") })
			res, err := cli.Generate(context.Background(), tt.req, func(string) error { return nil })
			if err == nil || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) || !strings.Contains(err.Error(), tt.wantMsg) {
				t.Fatalf("err = %v, want %v containing %q", err, tt.wantErr, tt.wantMsg)
			}
			if res.Backend != claudecli.Backend || !res.CostNotMeasured {
				t.Errorf("result %+v, want the backend named and the cost not measured", res)
			}
		})
	}
}

// EnvLiveTest turns on TestLiveCLI, which runs the real Claude Code CLI with
// the developer's own CLI configuration.
const EnvLiveTest = "GRIMOIRE_CLAUDE_CLI_LIVE_TEST"

// TestLiveCLI runs the installed CLI once. It runs only when
// GRIMOIRE_CLAUDE_CLI_LIVE_TEST=1; the model is GRIMOIRE_MODEL, else
// claude-sonnet-5-5.
func TestLiveCLI(t *testing.T) {
	if os.Getenv(EnvLiveTest) != "1" {
		t.Skip("skipped: runs the real Claude Code CLI with your own CLI configuration; set " + EnvLiveTest + "=1 to run it")
	}
	model, err := llm.ModelFromEnv("", os.Getenv)
	if err != nil {
		model = "claude-sonnet-5-5"
	}
	cli, err := claudecli.New()
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	res, err := cli.Generate(context.Background(), llm.Request{
		Model: model, System: "Reply with the single word you are asked for, nothing else.", MaxTokens: 64,
		Messages: []llm.Message{{Role: llm.RoleUser, Text: "Reply with the single word: ready"}},
	}, func(d string) error { got.WriteString(d); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Len() == 0 || !res.CostNotMeasured {
		t.Fatalf("text %q, cost not measured %v: want text, true", got.String(), res.CostNotMeasured)
	}
	t.Logf("text %q, model %s, stop %s, first text after %v, usage %s",
		got.String(), res.Model, res.StopReason, res.TimeToFirstText, fmtUsage(res.Usage))
}
