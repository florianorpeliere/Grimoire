package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/florianorpeliere/grimoire/internal/answer"
	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claude"
)

const (
	// envBackend names the generation backend when -backend is not given.
	envBackend = "GRIMOIRE_BACKEND"
	// defaultBackend is the backend used when neither -backend nor
	// GRIMOIRE_BACKEND names one.
	defaultBackend = claude.Backend
	// defaultModel is the model used when GRIMOIRE_MODEL is unset: Florian's
	// choice for development runs (2026-12-18), open until the first
	// measurement on the eval set.
	defaultModel = "claude-sonnet-5-5"
)

// newGenerator returns a generation backend configured by the environment.
// It fails, before any call, when the configuration is incomplete.
type newGenerator func(getenv func(string) string) (llm.Generator, error)

// backends are the generation backends -backend can name. A new backend is
// one more entry.
var backends = map[string]newGenerator{
	claude.Backend: func(getenv func(string) string) (llm.Generator, error) {
		c, err := claude.FromEnv(getenv)
		if err != nil {
			return nil, err
		}
		return c, nil
	},
}

// backendNames lists the names of bs, sorted.
func backendNames(bs map[string]newGenerator) []string {
	names := make([]string, 0, len(bs))
	for n := range bs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// generator is the backend and model of an answer run, ready to call.
type generator struct {
	llm.Generator
	model string
}

// newGeneration picks the backend (flag, then GRIMOIRE_BACKEND, then the
// default) and the model (GRIMOIRE_MODEL, then the default), and builds the
// backend. A missing API key fails here, before any search.
func newGeneration(flagBackend string, getenv func(string) string, bs map[string]newGenerator) (generator, error) {
	name := flagBackend
	if name == "" {
		name = strings.TrimSpace(getenv(envBackend))
	}
	if name == "" {
		name = defaultBackend
	}
	newGen, ok := bs[name]
	if !ok {
		err := fmt.Errorf("unknown backend %q (want one of: %s)", name, strings.Join(backendNames(bs), ", "))
		if flagBackend != "" {
			return generator{}, fmt.Errorf("%w: %v", errUsage, err)
		}
		return generator{}, fmt.Errorf("%s: %w", envBackend, err)
	}
	model, err := llm.ModelFromEnv("", getenv)
	if errors.Is(err, llm.ErrNoModel) {
		model = defaultModel
	}
	g, err := newGen(getenv)
	if err != nil {
		return generator{}, fmt.Errorf("backend %s: %w", name, err)
	}
	return generator{Generator: g, model: model}, nil
}

// answerReport is the output of an answer run with -json. Its fields are
// documented in usage: keep both in step. The names are read by the eval
// harness: do not rename them.
type answerReport struct {
	Question        string     `json:"question"`
	Backend         string     `json:"backend"`
	Model           string     `json:"model"`
	PromptVersion   string     `json:"prompt_version"`
	RetrievedIDs    []string   `json:"retrieved_ids"`
	Answer          string     `json:"answer"`
	CitedIDs        []string   `json:"cited_ids"`
	InvalidCitedIDs []string   `json:"invalid_cited_ids"`
	Refused         bool       `json:"refused"`
	Partial         bool       `json:"partial"`
	StopReason      string     `json:"stop_reason"`
	SearchMS        float64    `json:"search_ms"`
	FirstTokenMS    *float64   `json:"time_to_first_token_ms"`
	TotalMS         float64    `json:"total_ms"`
	Usage           *usageJSON `json:"usage"`
	CostUSD         *float64   `json:"cost_usd"`
}

type usageJSON struct {
	InputTokens              int64  `json:"input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
}

// answerRun is one answer run in progress: what the search found, then what
// the generation returned.
type answerRun struct {
	question  string
	requested string // the model asked for
	hits      []result
	search    time.Duration // search time
	firstText time.Duration // from start to the first text; 0 if none
	total     time.Duration
	text      strings.Builder
	res       llm.Result
	check     answer.Check
}

// generate sends the question and the passages of r to g. In text mode it
// streams the answer to stdout as it arrives, then prints the citations; the
// run summary (backend, model, prompt, tokens, cost, times) goes to stderr.
// With -json it prints one answerReport to stdout. When the generation
// fails, the summary still goes to stderr, so the call can be accounted for.
func generate(ctx context.Context, g generator, r report, start time.Time, asJSON bool, stdout, stderr io.Writer) error {
	run := &answerRun{question: r.Question, requested: g.model, hits: r.Results, search: r.latency}
	passages := make([]answer.Passage, len(r.Results))
	for i, h := range r.Results {
		passages[i] = answer.Passage{ID: h.ID, Path: h.Path, Text: h.Text}
	}
	header := fmt.Sprintf("Backend: %s, model %s, prompt %s\n", g.Name(), g.model, answer.Version())
	if !asJSON {
		fmt.Fprint(stderr, header)
	}
	onText := func(delta string) error {
		if run.text.Len() == 0 {
			run.firstText = time.Since(start)
		}
		run.text.WriteString(delta)
		if asJSON {
			return nil
		}
		_, err := io.WriteString(stdout, delta)
		return err
	}
	res, err := g.Generate(ctx, answer.Request(g.model, r.Question, passages), onText)
	run.total = time.Since(start)
	run.res = res
	if run.res.Backend == "" {
		run.res.Backend = g.Name()
	}
	if run.res.Model == "" {
		run.res.Model = g.model
	}
	if err != nil {
		if !asJSON && run.text.Len() > 0 {
			fmt.Fprintln(stdout)
		}
		if asJSON {
			fmt.Fprint(stderr, header)
		}
		fmt.Fprint(stderr, run.summary())
		return fmt.Errorf("generate the answer: %w", err)
	}
	run.check = answer.Analyze(run.text.String(), run.retrievedIDs())
	if asJSON {
		return writeAnswerJSON(stdout, run)
	}
	if err := writeCitations(stdout, run); err != nil {
		return err
	}
	_, err = io.WriteString(stderr, run.summary())
	return err
}

func (a *answerRun) retrievedIDs() []string {
	ids := make([]string, len(a.hits))
	for i, h := range a.hits {
		ids[i] = h.ID
	}
	return ids
}

// writeCitations prints, after the streamed answer, the cited ids with their
// paths, the invalid ones flagged, and whether the answer refuses.
func writeCitations(w io.Writer, a *answerRun) error {
	var b strings.Builder
	if !strings.HasSuffix(a.text.String(), "\n") {
		b.WriteString("\n")
	}
	switch n := len(a.check.Cited); {
	case n == 0:
		b.WriteString("\nCited: none\n")
	default:
		fmt.Fprintf(&b, "\nCited: %d", n)
		if len(a.check.Invalid) > 0 {
			fmt.Fprintf(&b, " (%d invalid)", len(a.check.Invalid))
		}
		b.WriteString("\n")
	}
	for _, id := range a.check.Cited {
		i := slices.IndexFunc(a.hits, func(h result) bool { return h.ID == id })
		if i < 0 {
			fmt.Fprintf(&b, "  [%s] INVALID: not among the retrieved passages\n", id)
			continue
		}
		fmt.Fprintf(&b, "  [%s] %s\n", id, a.hits[i].Path)
	}
	switch {
	case a.check.Refused:
		fmt.Fprintf(&b, "Refused: yes (%q)\n", answer.RefusalSentence)
	case a.check.Partial:
		fmt.Fprintf(&b, "Refused: partly (%q for part of the question)\n", answer.RefusalSentence)
	default:
		b.WriteString("Refused: no\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// summary ends the run summary on stderr, after the header line that names
// the backend, model and prompt version: tokens, cost and times. Unknown
// values are written "unknown".
func (a *answerRun) summary() string {
	var b strings.Builder
	if a.res.Model != "" && a.res.Model != a.requested {
		fmt.Fprintf(&b, "Model reported: %s\n", a.res.Model)
	}
	b.WriteString("Tokens: ")
	if u := a.res.Usage; u == nil {
		b.WriteString("unknown")
	} else {
		fmt.Fprintf(&b, "%d input (%d uncached, %d cache write, %d cache read), ",
			u.TotalInputTokens(), u.InputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens)
		if u.OutputTokens == nil {
			b.WriteString("output unknown")
		} else {
			fmt.Fprintf(&b, "%d output", *u.OutputTokens)
		}
	}
	b.WriteString("\nCost: ")
	if a.res.CostUSD == nil {
		b.WriteString("unknown")
	} else {
		fmt.Fprintf(&b, "$%.4f", *a.res.CostUSD)
	}
	b.WriteString("\nTime: first token ")
	if a.text.Len() == 0 {
		b.WriteString("none")
	} else {
		fmt.Fprintf(&b, "%d ms", a.firstText.Milliseconds())
	}
	fmt.Fprintf(&b, ", total %d ms (search %d ms)\n", a.total.Milliseconds(), a.search.Milliseconds())
	if a.res.StopReason != "" && a.res.StopReason != "end_turn" {
		fmt.Fprintf(&b, "Stop reason: %s\n", a.res.StopReason)
	}
	return b.String()
}

// ms rounds d to a tenth of a millisecond.
func ms(d time.Duration) float64 {
	return math.Round(float64(d.Microseconds())/100) / 10
}

func writeAnswerJSON(w io.Writer, a *answerRun) error {
	r := answerReport{
		Question:        a.question,
		Backend:         a.res.Backend,
		Model:           a.res.Model,
		PromptVersion:   answer.Version(),
		RetrievedIDs:    a.retrievedIDs(),
		Answer:          a.text.String(),
		CitedIDs:        nonNil(a.check.Cited),
		InvalidCitedIDs: nonNil(a.check.Invalid),
		Refused:         a.check.Refused,
		Partial:         a.check.Partial,
		StopReason:      a.res.StopReason,
		SearchMS:        ms(a.search),
		TotalMS:         ms(a.total),
		CostUSD:         a.res.CostUSD,
	}
	if a.text.Len() > 0 {
		t := ms(a.firstText)
		r.FirstTokenMS = &t
	}
	if u := a.res.Usage; u != nil {
		r.Usage = &usageJSON{
			InputTokens:              u.InputTokens,
			CacheCreationInputTokens: u.CacheCreationInputTokens,
			CacheReadInputTokens:     u.CacheReadInputTokens,
			OutputTokens:             u.OutputTokens,
		}
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
