package answer

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/florianorpeliere/grimoire/internal/llm"
)

var passages = []Passage{
	{ID: "spells.fireball", Path: "Spells > Fireball", Text: "A bright streak flashes."},
	{ID: "rules-glossary.grappled", Path: "Rules Glossary > Grappled", Text: "Speed 0."},
}

func TestRequest(t *testing.T) {
	tests := []struct {
		name     string
		passages []Passage
		want     string // the whole user message
	}{
		{
			name:     "passages in order, then the question",
			passages: passages,
			want: "<passages>\n" +
				"<passage id=\"spells.fireball\" path=\"Spells > Fireball\">\nA bright streak flashes.\n</passage>\n" +
				"<passage id=\"rules-glossary.grappled\" path=\"Rules Glossary > Grappled\">\nSpeed 0.\n</passage>\n" +
				"</passages>\n\nQuestion: How far does it go?",
		},
		{
			name: "no passage",
			want: "<passages>\n</passages>\n\nQuestion: How far does it go?",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Request("m", "How far does it go?", tt.passages)
			want := llm.Request{Model: "m", System: System, MaxTokens: MaxTokens,
				Messages: []llm.Message{{Role: llm.RoleUser, Text: tt.want}}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %#v\nwant %#v", got, want)
			}
		})
	}
}

// The system prompt states the rules the answer checks rely on.
func TestSystem(t *testing.T) {
	want := []string{
		"Answer only from the passages",
		"Cite the id of every passage you use, in square brackets",
		"Put one id in each pair of brackets",
		"Use square brackets for citations only",
		`start your answer with the exact words "The SRD does not say"`,
		"answer that part with its citations, then write the exact words \"The SRD does not say\"",
		"short excerpts",
	}
	for _, w := range want {
		if !strings.Contains(System, w) {
			t.Errorf("System does not contain %q", w)
		}
	}
}

func TestVersion(t *testing.T) {
	v := Version()
	if !regexp.MustCompile(`^sha256:[0-9a-f]{12}$`).MatchString(v) {
		t.Errorf("Version() = %q, want sha256: and 12 hex digits", v)
	}
	if v != Version() {
		t.Error("Version is not stable")
	}
}

func TestCitations(t *testing.T) {
	tests := []struct {
		name   string
		answer string
		want   []string
	}{
		{name: "none", answer: "It deals fire damage.", want: nil},
		{name: "one", answer: "It deals 8d6 [spells.fireball].", want: []string{"spells.fireball"}},
		{name: "adjacent, in order", answer: "x [b.b][a.a] y", want: []string{"b.b", "a.a"}},
		{name: "repeated once", answer: "[a.a] then [b.b] then [a.a]", want: []string{"a.a", "b.b"}},
		{name: "several in one pair", answer: "x [a.a, b.b; c.c]", want: []string{"a.a", "b.b", "c.c"}},
		{name: "spaces trimmed", answer: "x [ a.a ]", want: []string{"a.a"}},
		{name: "not an id is kept", answer: "x [1] and [Spells > Fireball]", want: []string{"1", "Spells > Fireball"}},
		{name: "empty brackets ignored", answer: "x [] [ , ]", want: nil},
		{name: "unclosed then closed", answer: "x [a.a [b.b]", want: []string{"b.b"}},
		{name: "unclosed at the end", answer: "x [a.a] and [b.b", want: []string{"a.a"}},
		{name: "stray closing bracket", answer: "x ] [a.a]", want: []string{"a.a"}},
		{name: "spans lines", answer: "first [a.a]\nsecond [b.b]", want: []string{"a.a", "b.b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Citations(tt.answer); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Citations(%q) = %q, want %q", tt.answer, got, tt.want)
			}
		})
	}
}

func TestAnalyze(t *testing.T) {
	retrieved := []string{"spells.fireball", "rules-glossary.grappled"}
	tests := []struct {
		name   string
		answer string
		want   Check
	}{
		{
			name:   "valid citations",
			answer: "8d6 Fire damage [spells.fireball]; a grappled creature has Speed 0 [rules-glossary.grappled].",
			want:   Check{Cited: []string{"spells.fireball", "rules-glossary.grappled"}},
		},
		{
			name:   "invalid citation flagged, valid kept",
			answer: "8d6 [spells.fireball], see [spells.lightning-bolt].",
			want:   Check{Cited: []string{"spells.fireball", "spells.lightning-bolt"}, Invalid: []string{"spells.lightning-bolt"}},
		},
		{
			name:   "malformed citation is invalid",
			answer: "See [Spells > Fireball].",
			want:   Check{Cited: []string{"Spells > Fireball"}, Invalid: []string{"Spells > Fireball"}},
		},
		{
			name:   "refusal",
			answer: "The SRD does not say: flanking is not in the passages.",
			want:   Check{Refused: true},
		},
		{
			name:   "refusal after spaces and emphasis",
			answer: "\n **The SRD does not say**: no flanking rule.",
			want:   Check{Refused: true},
		},
		{
			name:   "refusal, other case",
			answer: "the srd does not say: no flanking rule.",
			want:   Check{Refused: true},
		},
		{
			name:   "refusal with a citation",
			answer: "The SRD does not say: the Grappled condition [rules-glossary.grappled] says nothing about it.",
			want:   Check{Cited: []string{"rules-glossary.grappled"}, Refused: true},
		},
		{
			name:   "partial",
			answer: "It deals 8d6 Fire damage [spells.fireball]. The SRD does not say: whether it ignites a flask.",
			want:   Check{Cited: []string{"spells.fireball"}, Partial: true},
		},
		{
			name:   "partial, lower case mid-sentence",
			answer: "It deals 8d6 [spells.fireball], but the SRD does not say how far it echoes.",
			want:   Check{Cited: []string{"spells.fireball"}, Partial: true},
		},
		{
			name:   "neither",
			answer: "The SRD says 8d6 [spells.fireball].",
			want:   Check{Cited: []string{"spells.fireball"}},
		},
		{name: "empty answer", answer: "", want: Check{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Analyze(tt.answer, retrieved); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Analyze(%q) = %+v, want %+v", tt.answer, got, tt.want)
			}
		})
	}
}
