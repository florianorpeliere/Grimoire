package main

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/florianorpeliere/grimoire/internal/evalset"
)

// fakeSet has a rules question, two interaction questions with two citation
// groups each (the first with two alternatives) and a refusal.
var fakeSet = []evalset.Question{
	{Num: 1, Category: evalset.Rules, Text: "r1", Expected: [][]string{{"a"}}},
	{Num: 2, Category: evalset.Interaction, Text: "i2", Expected: [][]string{{"b", "c"}, {"d"}}},
	{Num: 3, Category: evalset.Refusal, Text: "x3"},
	{Num: 4, Category: evalset.Interaction, Text: "i4", Expected: [][]string{{"e"}, {"f"}}},
}

func TestSetScoredAndProbes(t *testing.T) {
	scored := setScored(fakeSet)
	var nums []int
	for _, q := range scored {
		nums = append(nums, q.Num)
	}
	if want := []int{1, 2, 4}; !reflect.DeepEqual(nums, want) {
		t.Fatalf("scored = %v, want %v (the refusal has no id)", nums, want)
	}
	want := []probe{
		{Num: 1, Text: "r1", Expected: []string{"a"}},
		{Num: 2, Text: "i2", Expected: []string{"b", "c", "d"}},
		{Num: 4, Text: "i4", Expected: []string{"e", "f"}},
	}
	if got := setProbes(scored); !reflect.DeepEqual(got, want) {
		t.Errorf("probes =\n%+v\nwant\n%+v", got, want)
	}
	if got := setScored(nil); len(got) != 0 {
		t.Errorf("setScored(nil) = %v, want none", got)
	}
}

func TestSetTallies(t *testing.T) {
	scored := setScored(fakeSet)
	tests := []struct {
		name string
		got  [][]string // search results per scored question
		want []setTally
	}{
		{
			name: "interaction: first, hit and every group",
			got:  [][]string{{"a"}, {"c", "x", "d"}, {"f", "x"}},
			want: []setTally{
				{tally: tally{Label: "rules", N: 1, First: 1, Hit: 1}, Covered: 1},
				{tally: tally{Label: "interaction", N: 2, First: 2, Hit: 2}, Covered: 1},
			},
		},
		{
			name: "an id of one group is a hit, not every group",
			got:  [][]string{{"x", "a"}, {"x", "b"}, {"x", "e"}},
			want: []setTally{
				{tally: tally{Label: "rules", N: 1, First: 0, Hit: 1}, Covered: 1},
				{tally: tally{Label: "interaction", N: 2, First: 0, Hit: 2}, Covered: 0},
			},
		},
		{
			name: "misses",
			got:  [][]string{nil, {"x"}, {"y"}},
			want: []setTally{
				{tally: tally{Label: "rules", N: 1}},
				{tally: tally{Label: "interaction", N: 2}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outs := make([]outcome, len(scored))
			for i, q := range setProbes(scored) {
				outs[i] = score(q.Expected, tt.got[i], 8)
			}
			if got := setTallies(scored, outs); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("setTallies =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}

	// Rules and interaction are always reported, even without questions.
	want := []setTally{{tally: tally{Label: "rules"}}, {tally: tally{Label: "interaction"}}}
	if got := setTallies(nil, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("setTallies without questions = %+v, want %+v", got, want)
	}
}

func TestGroupsText(t *testing.T) {
	tests := []struct {
		groups [][]string
		want   string
	}{
		{[][]string{{"a"}}, "a"},
		{[][]string{{"a", "b"}}, "a or b"},
		{[][]string{{"a"}, {"b"}}, "a and b"},
		{[][]string{{"a", "b"}, {"c"}}, "(a or b) and c"},
	}
	for _, tt := range tests {
		if got := groupsText(tt.groups); got != tt.want {
			t.Errorf("groupsText(%v) = %q, want %q", tt.groups, got, tt.want)
		}
	}
}

// collapsed returns the lines of s with their spaces collapsed: tabwriter
// aligns them.
func collapsed(s string) []string {
	var lines []string
	for l := range strings.SplitSeq(s, "\n") {
		lines = append(lines, strings.Join(strings.Fields(l), " "))
	}
	return lines
}

func TestWriteSetReport(t *testing.T) {
	ctx := context.Background()
	scored := setScored(fakeSet)
	cfgs := []config{
		{Name: "hybrid", Desc: "hybrid desc", Ollama: true,
			Search: answers(map[string][]string{"r1": {"a"}, "i2": {"c", "d"}, "i4": {"x", "e"}})},
		{Name: "keyword", Desc: "keyword desc",
			Search: answers(map[string][]string{"r1": {"z"}, "i2": {"d"}})},
	}
	results, err := runAll(ctx, setProbes(scored), cfgs, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	results = append(results, result{Config: config{Name: "vector", Desc: "vector desc"}, Skipped: errors.New("OLLAMA_HOST is not set")})

	tests := []struct {
		name    string
		all     []evalset.Question
		results []result
		want    []string
	}{
		{
			name:    "questions",
			all:     fakeSet,
			results: results,
			want: []string{
				"Retrieval on the eval set evals/x.txt: 4 questions (rules 1, interaction 2, refusal 1, campaign 0)",
				"Run through the search: 3. Skipped:",
				"refusal 1: they cite no chunk (cite: -), so there is nothing to find",
				"campaign 0: reserved until step 4, notes have no chunk id yet",
				"Embedding model: m",
				"hybrid hybrid desc",
				"vector vector desc [skipped]",
				"Skipped because: OLLAMA_HOST is not set",
				"configuration category first-result recall@8 all-groups@8",
				"hybrid rules 1/1 (100%) 1/1 (100%)",
				"hybrid interaction 1/2 (50%) 2/2 (100%) 1/2 (50%)",
				"keyword rules 0/1 (0%) 0/1 (0%)",
				"keyword interaction 1/2 (50%) 1/2 (50%) 0/2 (0%)",
				"vector (skipped)",
				"# category group expected id hybrid keyword vector",
				"1 rules 1 a 1 not found skipped",
				"2 interaction 1 b not found not found skipped",
				"c 1 not found skipped",
				"2 d 2 1 skipped",
				"4 interaction 1 e 2 not found skipped",
				"2 f not found not found skipped",
				"hybrid: 0",
				"keyword: 2",
				"1. [rules] r1",
				"expected a; first result z",
				"4. [interaction] i4",
				"expected e and f; first result no result",
				"vector: skipped",
			},
		},
		{
			name:    "no question",
			all:     nil,
			results: []result{{Config: config{Name: "keyword", Desc: "keyword desc"}, Outcomes: []outcome{}}},
			want: []string{
				"Retrieval on the eval set evals/x.txt: 0 questions (rules 0, interaction 0, refusal 0, campaign 0)",
				"Run through the search: 0. Skipped:",
				"refusal 0: they cite no chunk (cite: -), so there is nothing to find",
				"keyword rules 0/0 (-) 0/0 (-)",
				"keyword interaction 0/0 (-) 0/0 (-) 0/0 (-)",
				"keyword: 0",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeSetReport(&out, header{File: "evals/x.txt", Model: "m", Top: 8}, tt.all, setScored(tt.all), tt.results); err != nil {
				t.Fatal(err)
			}
			got := out.String()
			lines := collapsed(got)
			for _, want := range tt.want {
				found := false
				for _, l := range lines {
					if l == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("report has no line %q:\n%s", want, got)
				}
			}
			for l := range strings.SplitSeq(got, "\n") {
				if strings.TrimRight(l, " ") != l {
					t.Errorf("line %q ends with spaces", l)
				}
			}
		})
	}
}
