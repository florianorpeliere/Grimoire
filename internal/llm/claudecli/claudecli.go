// Package claudecli is an llm.Generator that runs the Claude Code CLI
// installed on the developer's machine (claude -p), for local development
// only. The CLI uses the developer's own CLI configuration (its login, or
// whatever authentication the developer has set up for it): this package
// reads, copies and sets no credential. It only withholds ANTHROPIC_API_KEY
// from the CLI, so that the CLI never bills the Grimoire API key, and
// MAX_THINKING_TOKENS, so that thinking stays off (see --settings below).
//
// Answers may echo details of the developer's CLI environment, since the CLI
// adds sections of its own to the context (see below). Read them before
// pasting them into an issue or PR; eval tooling must never persist them.
//
// Its answers, latency and cost do not represent the Claude API: the CLI adds
// sections of its own to the system prompt (see below) and has its own
// overhead. The cost is never measured (llm.Result.CostNotMeasured), and the
// eval harness must not use this backend.
//
// Each call starts one process, directly (no shell), in a new empty temporary
// directory, with these flags (checked with Claude Code 2.1.325):
//
//	-p                                  non-interactive: one prompt, then exit
//	--output-format stream-json         one JSON object per line
//	--verbose                           required by stream-json with -p
//	--include-partial-messages          stream the text deltas as they arrive
//	--model <model>                     the requested model
//	--system-prompt <prompt>            replaces the CLI's default system prompt
//	--tools ""                          no built-in tool
//	--strict-mcp-config                 no MCP server (none is given)
//	--setting-sources ""                no user, project or local settings
//	--settings {"alwaysThinkingEnabled":false}
//	                                    no extended thinking, like the API backend
//	--safe-mode                         no CLAUDE.md, memory, hooks, skills,
//	                                    installed plugins or custom agents
//	--disable-slash-commands            no skills or commands
//	--no-session-persistence            the session is not saved to disk
//
// The user message goes to stdin, so it is never quoted or parsed as a flag.
// With no tools there is a single turn. --system-prompt replaces the default
// prompt, but the CLI still adds a short identity line and context sections
// of its own (environment and account context). The only flag found that
// might remove them, --bare, authenticates with an API key only, so it is not
// used; answers may therefore differ from the API backend. The output cap goes to the CLI through CLAUDE_CODE_MAX_OUTPUT_TOKENS.
package claudecli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/florianorpeliere/grimoire/internal/llm"
)

const (
	// Backend names this implementation in llm.Result.
	Backend = "claude-cli"
	// Program is the CLI looked up in PATH.
	Program = "claude"
	// DefaultMaxTokens caps the output when the request does not, like the
	// API backend.
	DefaultMaxTokens = 4096
	// envAPIKey is removed from the environment of the CLI, which would
	// otherwise prefer it to the developer's own configuration.
	envAPIKey = "ANTHROPIC_API_KEY"
	// envThinking is removed from the environment of the CLI, so that it
	// cannot turn thinking back on against --settings.
	envThinking = "MAX_THINKING_TOKENS"
	// envMaxTokens is how the CLI takes an output cap.
	envMaxTokens = "CLAUDE_CODE_MAX_OUTPUT_TOKENS"
	// waitDelay bounds the wait for the process once its context is done.
	waitDelay = 5 * time.Second
	// stderrTail is how much of the CLI's stderr an error quotes.
	stderrTail = 1000
)

var (
	// ErrNoCLI is returned when the claude program cannot be found.
	ErrNoCLI = errors.New("claude CLI not found in PATH: install Claude Code and log in, or pick another backend")
	// ErrIncompleteStream is returned when the output ends without its final
	// result line.
	ErrIncompleteStream = errors.New("claudecli: output ended before the result line")
	// ErrMalformedOutput is returned for an output line that is not a JSON
	// object of the stream-json format.
	ErrMalformedOutput = errors.New("claudecli: malformed stream-json output")
	// ErrNoMessages is returned for a request without messages.
	ErrNoMessages = errors.New("claudecli: request has no messages")
	// ErrCLI is returned when the CLI reports an error or exits with a
	// non-zero status.
	ErrCLI = errors.New("claude CLI")
)

// CLI runs the Claude Code CLI.
type CLI struct {
	path string
	// command builds the process for args; tests replace it with a fake.
	command func(ctx context.Context, path string, args ...string) *exec.Cmd
}

var _ llm.Generator = (*CLI)(nil)

// New returns a CLI that runs the claude program found in PATH. It fails with
// ErrNoCLI when there is none. It reads no environment variable: the CLI
// uses the developer's own configuration.
func New() (*CLI, error) {
	path, err := exec.LookPath(Program)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrNoCLI, err)
	}
	return &CLI{path: path, command: exec.CommandContext}, nil
}

// Name returns Backend.
func (c *CLI) Name() string { return Backend }

// cliArgs are the command-line arguments of one call with model and system.
// The system prompt flag is always passed, even when the prompt is empty
// (Grimoire always sends one).
func cliArgs(model, system string) []string {
	return []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--model", model,
		"--system-prompt", system,
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", `{"alwaysThinkingEnabled":false}`,
		"--safe-mode",
		"--disable-slash-commands",
		"--no-session-persistence",
	}
}

// environ returns env without ANTHROPIC_API_KEY, MAX_THINKING_TOKENS or an
// output cap, with the output cap set to maxTokens.
func environ(env []string, maxTokens int) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == envAPIKey || k == envThinking || k == envMaxTokens {
			continue
		}
		out = append(out, kv)
	}
	return append(out, envMaxTokens+"="+strconv.Itoa(maxTokens))
}

// prompt checks req and returns the user message and the output cap.
func prompt(req llm.Request) (string, int, error) {
	if strings.TrimSpace(req.Model) == "" {
		return "", 0, llm.ErrNoModel
	}
	if len(req.Messages) == 0 {
		return "", 0, ErrNoMessages
	}
	if len(req.Messages) > 1 || req.Messages[0].Role != llm.RoleUser {
		return "", 0, errors.New("claudecli: only a single user message is supported")
	}
	if req.MaxTokens < 0 {
		return "", 0, fmt.Errorf("claudecli: MaxTokens is %d, want 0 or more", req.MaxTokens)
	}
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	return req.Messages[0].Text, maxTokens, nil
}

// Generate runs the CLI once for req and streams its text deltas to onText.
// The cost is always marked not measured. Cancelling ctx stops the process.
func (c *CLI) Generate(ctx context.Context, req llm.Request, onText func(string) error) (llm.Result, error) {
	res := llm.Result{Backend: Backend, Model: strings.TrimSpace(req.Model), CostNotMeasured: true}
	text, maxTokens, err := prompt(req)
	if err != nil {
		return res, err
	}
	dir, err := os.MkdirTemp("", "grimoire-claude-cli-")
	if err != nil {
		return res, fmt.Errorf("claudecli: create the working directory: %w", err)
	}
	defer os.RemoveAll(dir)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := c.command(runCtx, c.path, cliArgs(res.Model, req.System)...)
	cmd.Dir = dir
	cmd.Env = environ(os.Environ(), maxTokens)
	cmd.Stdin = strings.NewReader(text)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = waitDelay
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return res, fmt.Errorf("claudecli: %w", err)
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return res, fmt.Errorf("%w (%v)", ErrNoCLI, err)
		}
		return res, fmt.Errorf("claudecli: start: %w", err)
	}
	p := parser{res: &res, start: start, onText: onText}
	readErr := p.read(stdout)
	if readErr != nil {
		// Kill the process: its output is no longer read. Wait then closes
		// the pipe, and WaitDelay bounds the wait.
		cancel()
	}
	waitErr := cmd.Wait()

	switch {
	case readErr != nil:
		return res, readErr
	case ctx.Err() != nil:
		return res, ctx.Err()
	case p.final != nil && p.final.failed():
		return res, fmt.Errorf("%w: %s", ErrCLI, p.final.message())
	case waitErr != nil:
		return res, fmt.Errorf("%w: %v%s", ErrCLI, waitErr, tail(stderr.String()))
	case p.final == nil:
		return res, ErrIncompleteStream
	}
	return res, nil
}

// tail formats the end of the CLI's stderr for an error message.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if len(s) > stderrTail {
		s = "..." + s[len(s)-stderrTail:]
	}
	return ": " + s
}

// line is one line of the stream-json output, reduced to the fields read.
type line struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	// Model is set on the system init line.
	Model string `json:"model"`
	// Event is set on stream_event lines: an event of the Messages API stream.
	Event *struct {
		Type    string `json:"type"`
		Message struct {
			Model string `json:"model"`
		} `json:"message"`
		Delta struct {
			Type       string `json:"type"`
			Text       string `json:"text"`
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
	} `json:"event"`
	// The fields below are set on the result line.
	IsError    bool   `json:"is_error"`
	Result     string `json:"result"`
	StopReason string `json:"stop_reason"`
	Usage      *struct {
		InputTokens              int64  `json:"input_tokens"`
		CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
		OutputTokens             *int64 `json:"output_tokens"`
		CacheCreation            struct {
			Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
			Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
	} `json:"usage"`
}

// failed reports whether a result line reports an error.
func (l *line) failed() bool { return l.IsError || l.Subtype != "success" }

// message describes a failed result.
func (l *line) message() string {
	if m := strings.TrimSpace(l.Result); m != "" {
		return m
	}
	return "the run failed (" + l.Subtype + ")"
}

// parser reads the stream-json output into res.
type parser struct {
	res    *llm.Result
	start  time.Time
	onText func(string) error
	final  *line // the result line, once read
}

// read reads the output to its end. It stops at the first malformed line or
// callback error, and returns it.
func (p *parser) read(r io.Reader) error {
	br := bufio.NewReader(r)
	for n := 1; ; n++ {
		raw, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(raw)) > 0 {
			if perr := p.line(n, raw); perr != nil {
				return perr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claudecli: read the output: %w", err)
		}
	}
}

// line handles output line n.
func (p *parser) line(n int, raw []byte) error {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil || l.Type == "" {
		return fmt.Errorf("%w: line %d: %s", ErrMalformedOutput, n, excerpt(raw))
	}
	switch l.Type {
	case "system":
		if l.Subtype == "init" && l.Model != "" {
			p.res.Model = l.Model
		}
	case "stream_event":
		if l.Event == nil {
			return fmt.Errorf("%w: line %d: stream_event without event", ErrMalformedOutput, n)
		}
		switch l.Event.Type {
		case "message_start":
			if m := l.Event.Message.Model; m != "" {
				p.res.Model = m
			}
		case "content_block_delta":
			if l.Event.Delta.Type != "text_delta" || l.Event.Delta.Text == "" {
				return nil // thinking, signatures
			}
			if p.res.TimeToFirstText == 0 {
				p.res.TimeToFirstText = time.Since(p.start)
			}
			if err := p.onText(l.Event.Delta.Text); err != nil {
				return fmt.Errorf("text callback: %w", err)
			}
		case "message_delta":
			if sr := l.Event.Delta.StopReason; sr != "" {
				p.res.StopReason = sr
			}
		}
	case "result":
		p.final = &l
		if l.StopReason != "" && !l.failed() {
			p.res.StopReason = l.StopReason
		}
		if u := l.Usage; u != nil {
			p.res.Usage = &llm.Usage{
				InputTokens:                u.InputTokens,
				CacheCreationInputTokens:   u.CacheCreationInputTokens,
				CacheCreation5mInputTokens: u.CacheCreation.Ephemeral5m,
				CacheCreation1hInputTokens: u.CacheCreation.Ephemeral1h,
				CacheReadInputTokens:       u.CacheReadInputTokens,
				OutputTokens:               u.OutputTokens,
			}
		}
	}
	return nil
}

// excerpt is the start of a malformed line, for an error message.
func excerpt(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return strconv.Quote(s)
}
