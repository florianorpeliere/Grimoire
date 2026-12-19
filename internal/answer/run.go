package answer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/florianorpeliere/grimoire/internal/embed"
	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/search"
)

// ErrGenerate wraps the errors of the generation step. A Report returned
// with it holds what is known of the call (backend, model, usage, cost), so
// the call can still be accounted for.
var ErrGenerate = errors.New("generate the answer")

// Report is the outcome of one answer run. Its JSON form is what the ask
// command prints with -answer -json and what the eval harness reads: do not
// rename the fields.
//
// Times are measured from the start of the search, which is what the game
// master waits for: SearchMS is the search alone, FirstTokenMS runs to the
// first text of the answer, TotalMS to its end.
type Report struct {
	Question        string   `json:"question"`
	Backend         string   `json:"backend"`
	Model           string   `json:"model"` // as reported by the backend
	PromptVersion   string   `json:"prompt_version"`
	RetrievedIDs    []string `json:"retrieved_ids"`
	Answer          string   `json:"answer"`
	CitedIDs        []string `json:"cited_ids"`
	InvalidCitedIDs []string `json:"invalid_cited_ids"`
	Refused         bool     `json:"refused"`
	Partial         bool     `json:"partial"`
	StopReason      string   `json:"stop_reason"`
	SearchMS        float64  `json:"search_ms"`
	// FirstTokenMS is nil when no text came.
	FirstTokenMS *float64 `json:"time_to_first_token_ms"`
	TotalMS      float64  `json:"total_ms"`
	// Usage is nil when the backend does not report it.
	Usage *Usage `json:"usage"`
	// CostUSD is nil when the cost is unknown or not measured.
	CostUSD *float64 `json:"cost_usd"`
	// CostStatus says what CostUSD is: CostMeasured, CostUnknown or
	// CostNotMeasured.
	CostStatus string `json:"cost_status"`

	// Passages are the passages sent, best first.
	Passages []Passage `json:"-"`
}

// The values of Report.CostStatus.
const (
	// CostMeasured: CostUSD is the cost of the call.
	CostMeasured = "measured"
	// CostUnknown: the backend measures cost, but not for this call (a model
	// without a price, a count missing, a retried attempt). CostUSD is nil.
	CostUnknown = "unknown"
	// CostNotMeasured: the backend never measures cost (the local Claude Code
	// CLI). CostUSD is nil.
	CostNotMeasured = "not_measured"
)

// costStatus returns the CostStatus of res.
func costStatus(res llm.Result) string {
	switch {
	case res.CostNotMeasured:
		return CostNotMeasured
	case res.CostUSD == nil:
		return CostUnknown
	}
	return CostMeasured
}

// Usage is the token usage of the call.
type Usage struct {
	InputTokens              int64 `json:"input_tokens"` // neither written to nor read from the cache
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	// OutputTokens is nil when unknown.
	OutputTokens *int64 `json:"output_tokens"`
}

// TotalInputTokens is the full input: uncached, cache writes and cache reads.
func (u Usage) TotalInputTokens() int64 {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

// Path returns the citation path of the passage sent with id, and whether
// one was sent.
func (r Report) Path(id string) (string, bool) {
	for _, p := range r.Passages {
		if p.ID == id {
			return p.Path, true
		}
	}
	return "", false
}

// Answer searches the SRD chunks for question with the default hybrid
// search (search.DefaultLimit passages, search.DefaultPrefix), then answers
// it from the passages found through g. onText, which may be nil, gets each
// text delta as it arrives, in order.
//
// A search error is returned as is, with an empty Report. A generation error
// wraps ErrGenerate and comes with the Report known so far; the answer is
// not checked then.
func Answer(ctx context.Context, conn *sql.DB, e embed.Embedder, g Generation, question string, onText func(string) error) (Report, error) {
	start := time.Now()
	hits, err := search.Hybrid(ctx, conn, e, question, search.Options{Prefix: search.DefaultPrefix})
	if err != nil {
		return Report{}, err
	}
	passages := make([]Passage, len(hits))
	for i, h := range hits {
		passages[i] = Passage{ID: h.ID, Path: h.Path, Text: h.Text}
	}
	return generate(ctx, g, question, passages, start, time.Since(start), onText)
}

// generate is the step of Answer after the search, which started at start
// and took searchTime.
func generate(ctx context.Context, g Generation, question string, passages []Passage, start time.Time, searchTime time.Duration, onText func(string) error) (Report, error) {
	r := Report{Question: question, PromptVersion: Version(), Passages: passages, SearchMS: ms(searchTime)}
	r.RetrievedIDs = make([]string, len(passages))
	for i, p := range passages {
		r.RetrievedIDs[i] = p.ID
	}
	var text strings.Builder
	res, err := g.Generate(ctx, Request(g.Model, question, passages), func(delta string) error {
		if r.FirstTokenMS == nil && delta != "" {
			t := ms(time.Since(start))
			r.FirstTokenMS = &t
		}
		text.WriteString(delta)
		if onText == nil {
			return nil
		}
		return onText(delta)
	})
	r.TotalMS = ms(time.Since(start))
	r.Answer = text.String()
	r.Backend, r.Model, r.StopReason, r.CostUSD = res.Backend, res.Model, res.StopReason, res.CostUSD
	r.CostStatus = costStatus(res)
	if res.CostNotMeasured {
		r.CostUSD = nil
	}
	if r.Backend == "" {
		r.Backend = g.Name()
	}
	if r.Model == "" {
		r.Model = g.Model
	}
	if u := res.Usage; u != nil {
		r.Usage = &Usage{InputTokens: u.InputTokens, CacheCreationInputTokens: u.CacheCreationInputTokens,
			CacheReadInputTokens: u.CacheReadInputTokens, OutputTokens: u.OutputTokens}
	}
	r.CitedIDs, r.InvalidCitedIDs = []string{}, []string{}
	if err != nil {
		return r, fmt.Errorf("%w: %w", ErrGenerate, err)
	}
	c := Analyze(r.Answer, r.RetrievedIDs)
	r.CitedIDs = append(r.CitedIDs, c.Cited...)
	r.InvalidCitedIDs = append(r.InvalidCitedIDs, c.Invalid...)
	r.Refused, r.Partial = c.Refused, c.Partial
	return r, nil
}

// ms rounds d to a tenth of a millisecond.
func ms(d time.Duration) float64 {
	return math.Round(float64(d.Microseconds())/100) / 10
}
