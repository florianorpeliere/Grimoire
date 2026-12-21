package answer

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/llmtest"
)

func i64(n int64) *int64     { return &n }
func f64(x float64) *float64 { return &x }

// The search took 12 ms before generate is called.
const searchTime = 12 * time.Millisecond

func runGenerate(t *testing.T, fake *llmtest.Fake, onText func(string) error) (Report, error) {
	t.Helper()
	g := Generation{Generator: fake, Model: DefaultModel}
	return generate(context.Background(), g, "Q?", passages, time.Now().Add(-searchTime), searchTime, onText)
}

// The prompt sent holds every passage with its id, path and text, in order,
// and the question; the deltas reach onText as they arrive, in order.
func TestGenerateRequestAndStreaming(t *testing.T) {
	fake := &llmtest.Fake{Deltas: []string{"It deals ", "8d6 [spells", ".fireball]."}}
	var got []string
	if _, err := runGenerate(t, fake, func(d string) error { got = append(got, d); return nil }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, fake.Deltas) {
		t.Errorf("onText got %q, want %q", got, fake.Deltas)
	}
	reqs := fake.Requests()
	if want := Request(DefaultModel, "Q?", passages); len(reqs) != 1 || !reflect.DeepEqual(reqs[0], want) {
		t.Errorf("requests = %#v, want one: %#v", reqs, want)
	}
}

func TestGenerate(t *testing.T) {
	tests := []struct {
		name string
		fake *llmtest.Fake
		want map[string]any // JSON fields checked; the times are checked apart
	}{
		{
			name: "cited, invalid citation, cost known",
			fake: &llmtest.Fake{
				Deltas: []string{"8d6 [spells.fireball]", " and [spells.haste]."},
				Result: llm.Result{StopReason: "end_turn", CostUSD: f64(0.0123),
					Usage: &llm.Usage{InputTokens: 900, CacheCreationInputTokens: 10, CacheReadInputTokens: 100, OutputTokens: i64(42)}},
			},
			want: map[string]any{
				"question": "Q?", "backend": "fake", "model": DefaultModel, "prompt_version": Version(),
				"retrieved_ids": []any{"spells.fireball", "rules-glossary.grappled"},
				"answer":        "8d6 [spells.fireball] and [spells.haste].",
				"cited_ids":     []any{"spells.fireball", "spells.haste"}, "invalid_cited_ids": []any{"spells.haste"},
				"refused": false, "partial": false, "stop_reason": "end_turn", "search_ms": 12.0,
				"usage": map[string]any{"input_tokens": 900.0, "cache_creation_input_tokens": 10.0,
					"cache_read_input_tokens": 100.0, "output_tokens": 42.0},
				"cost_usd": 0.0123, "cost_status": "measured",
			},
		},
		{
			name: "refusal, usage and cost unknown",
			fake: &llmtest.Fake{BackendName: "other", Deltas: []string{"The SRD does not say: no."}},
			want: map[string]any{
				"backend": "other", "answer": "The SRD does not say: no.",
				"cited_ids": []any{}, "invalid_cited_ids": []any{},
				"refused": true, "partial": false, "stop_reason": "", "usage": nil, "cost_usd": nil,
				"cost_status": "unknown",
			},
		},
		{
			name: "usage known, cost not measured",
			fake: &llmtest.Fake{BackendName: "claude-cli", Deltas: []string{"8d6 [spells.fireball]."},
				Result: llm.Result{CostNotMeasured: true, CostUSD: f64(1), Usage: &llm.Usage{InputTokens: 7, OutputTokens: i64(3)}}},
			want: map[string]any{
				"backend": "claude-cli", "cost_usd": nil, "cost_status": "not_measured",
				"usage": map[string]any{"input_tokens": 7.0, "cache_creation_input_tokens": 0.0,
					"cache_read_input_tokens": 0.0, "output_tokens": 3.0},
			},
		},
		{
			name: "partial, output count unknown, model reported",
			fake: &llmtest.Fake{Deltas: []string{"8d6 [spells.fireball]; the SRD does not say the rest."},
				Result: llm.Result{Model: "claude-sonnet-5-5-20261201", Usage: &llm.Usage{InputTokens: 5}}},
			want: map[string]any{
				"refused": false, "partial": true, "model": "claude-sonnet-5-5-20261201",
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
			r, err := runGenerate(t, tt.fake, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			for k, w := range tt.want {
				if v, ok := got[k]; !ok || !reflect.DeepEqual(v, w) {
					t.Errorf("%s = %#v, want %#v", k, v, w)
				}
			}
			// Every field is always present, so the eval harness can rely on them.
			for f := range reflect.TypeFor[Report]().Fields() {
				if tag := f.Tag.Get("json"); tag != "-" {
					if _, ok := got[tag]; !ok {
						t.Errorf("field %s missing", tag)
					}
				}
			}
			if r.TotalMS < r.SearchMS {
				t.Errorf("total_ms %v < search_ms %v", r.TotalMS, r.SearchMS)
			}
			if r.FirstTokenMS != nil && (*r.FirstTokenMS < r.SearchMS || *r.FirstTokenMS > r.TotalMS) {
				t.Errorf("time_to_first_token_ms %v, want between search_ms %v and total_ms %v", *r.FirstTokenMS, r.SearchMS, r.TotalMS)
			}
			if !reflect.DeepEqual(r.Passages, passages) {
				t.Errorf("Passages = %+v, want the passages sent", r.Passages)
			}
		})
	}
}

// A failed generation wraps ErrGenerate and keeps what is known of the call.
func TestGenerateError(t *testing.T) {
	cut := errors.New("stream cut")
	fake := &llmtest.Fake{Deltas: []string{"It deals"}, Err: cut, Result: llm.Result{Usage: &llm.Usage{InputTokens: 1000}, CostNotMeasured: true}}
	r, err := runGenerate(t, fake, nil)
	if !errors.Is(err, ErrGenerate) || !errors.Is(err, cut) {
		t.Fatalf("err = %v, want ErrGenerate wrapping %v", err, cut)
	}
	if r.Backend != "fake" || r.Model != DefaultModel || r.Answer != "It deals" || r.Usage == nil || r.Usage.InputTokens != 1000 {
		t.Errorf("report = %+v, want backend, model, partial answer and usage", r)
	}
	if r.CostStatus != CostNotMeasured {
		t.Errorf("cost_status = %q, want %q", r.CostStatus, CostNotMeasured)
	}
	if r.Refused || r.Partial || len(r.CitedIDs) != 0 {
		t.Errorf("report = %+v, want the answer left unchecked", r)
	}
}

func TestReportPath(t *testing.T) {
	r := Report{Passages: passages}
	tests := []struct {
		id     string
		want   string
		wantOK bool
	}{
		{id: "spells.fireball", want: "Spells > Fireball", wantOK: true},
		{id: "spells.haste"},
	}
	for _, tt := range tests {
		if got, ok := r.Path(tt.id); got != tt.want || ok != tt.wantOK {
			t.Errorf("Path(%q) = %q, %v; want %q, %v", tt.id, got, ok, tt.want, tt.wantOK)
		}
	}
}
