package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/florianorpeliere/grimoire/internal/evalset"
)

// skipReasons says why the questions of a category are not run through the
// search. Every question with an expected chunk id is run; these categories
// have none.
var skipReasons = map[evalset.Category]string{
	evalset.Refusal:  "they cite no chunk (cite: -), so there is nothing to find",
	evalset.Campaign: "reserved until step 4, notes have no chunk id yet",
}

// setScored returns the questions of the eval set that are run through the
// search: those with at least one expected chunk id, in file order.
func setScored(qs []evalset.Question) []evalset.Question {
	var scored []evalset.Question
	for _, q := range qs {
		if len(q.Expected) > 0 {
			scored = append(scored, q)
		}
	}
	return scored
}

// setProbes returns the questions as the runner searches them: every
// expected id of every citation group, in file order, so that first-result
// and recall count an id of any group, as for the smoke set.
func setProbes(qs []evalset.Question) []probe {
	ps := make([]probe, len(qs))
	for i, q := range qs {
		ps[i] = probe{Num: q.Num, Text: q.Text, Expected: q.IDs()}
	}
	return ps
}

// setTally is the tally of one category, plus the questions whose top
// results cover every citation group.
type setTally struct {
	tally
	Covered int
}

// setTallies returns, for one configuration, a tally per category, in
// report order: rules and interaction always, any other category only when
// it has scored questions.
func setTallies(scored []evalset.Question, outs []outcome) []setTally {
	var ts []setTally
	for _, c := range evalset.Categories {
		t := setTally{tally: count(string(c), outs, func(i int) bool { return scored[i].Category == c })}
		if t.N == 0 && c != evalset.Rules && c != evalset.Interaction {
			continue
		}
		for i, q := range scored {
			if q.Category == c && q.Covered(outs[i].Top) {
				t.Covered++
			}
		}
		ts = append(ts, t)
	}
	return ts
}

// writeSetReport prints the report of the eval set: the summary per
// configuration and category, the rank of every expected id per
// configuration, and the misses per configuration. all is the whole file,
// scored the questions run, whose outcomes are in results.
func writeSetReport(w io.Writer, h header, all, scored []evalset.Question, results []result) error {
	var b strings.Builder
	perCat := evalset.Count(all)
	var counts []string
	for _, c := range evalset.Categories {
		counts = append(counts, fmt.Sprintf("%s %d", c, perCat[c]))
	}
	fmt.Fprintf(&b, "Retrieval on the eval set %s: %d questions (%s)\n", h.File, len(all), strings.Join(counts, ", "))
	fmt.Fprintf(&b, "Run through the search: %d. Skipped:\n", len(scored))
	skippedCount := evalset.Count(skippedQuestions(all))
	for _, c := range evalset.Categories {
		if reason, ok := skipReasons[c]; ok {
			fmt.Fprintf(&b, "  %s %d: %s\n", c, skippedCount[c], reason)
		}
	}
	fmt.Fprintf(&b, "Top %d results per question. A question is a hit if an expected id of any citation group is in the top %d.\n", h.Top, h.Top)
	if len(scored) == 0 {
		b.WriteString("Nothing to run: no question cites a chunk, so nothing was searched or embedded.\n")
	}
	if h.Model != "" {
		fmt.Fprintf(&b, "Embedding model: %s\n", h.Model)
	}
	writeConfigs(&b, results)

	recall := fmt.Sprintf("recall@%d", h.Top)
	all8 := fmt.Sprintf("all-groups@%d", h.Top)
	fmt.Fprintf(&b, "\nSummary (first-result: the first result is an expected id of any group; %s: a hit in the top %d;\n", recall, h.Top)
	fmt.Fprintf(&b, "%s: an id of every citation group in the top %d)\n", all8, h.Top)
	// A skipped row keeps one empty cell per column, so that the columns stay
	// aligned; the table is written apart to trim the trailing spaces.
	var table strings.Builder
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "configuration\tcategory\tfirst-result\t%s\t%s\n", recall, all8)
	for _, r := range results {
		if r.Skipped != nil {
			fmt.Fprintf(tw, "%s\t(skipped)\t\t\t\n", r.Config.Name)
			continue
		}
		for _, t := range setTallies(scored, r.Outcomes) {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Config.Name, t.Label,
				share(t.First, t.N), share(t.Hit, t.N), share(t.Covered, t.N))
		}
	}
	tw.Flush()
	for l := range strings.Lines(table.String()) {
		b.WriteString(strings.TrimRight(l, " \n") + "\n")
	}

	fmt.Fprintf(&b, "\nRank of each expected id in the top %d, per question and configuration (group: the cite line)\n", h.Top)
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	cols := []string{"#", "category", "group", "expected id"}
	for _, r := range results {
		cols = append(cols, r.Config.Name)
	}
	fmt.Fprintln(tw, strings.Join(cols, "\t"))
	for i, q := range scored {
		j := 0 // index of the id in the probe, all groups together
		for g, ids := range q.Expected {
			for k, id := range ids {
				row := []string{"", "", "", id}
				if k == 0 {
					row[2] = fmt.Sprint(g + 1)
				}
				if j == 0 {
					row[0], row[1] = fmt.Sprint(q.Num), string(q.Category)
				}
				for _, r := range results {
					row = append(row, rankText(r, i, j))
				}
				fmt.Fprintln(tw, strings.Join(row, "\t"))
				j++
			}
		}
	}
	tw.Flush()

	writeMisses(&b, h.Top, results, func(i int) missed {
		q := scored[i]
		return missed{Num: q.Num, Label: string(q.Category), Text: q.Text, Expected: groupsText(q.Expected)}
	})
	_, err := io.WriteString(w, b.String())
	return err
}

// skippedQuestions returns the questions not run through the search.
func skippedQuestions(qs []evalset.Question) []evalset.Question {
	var out []evalset.Question
	for _, q := range qs {
		if len(q.Expected) == 0 {
			out = append(out, q)
		}
	}
	return out
}

// groupsText shows citation groups: "a or b" for one group, "(a or b) and c"
// for several.
func groupsText(groups [][]string) string {
	if len(groups) == 1 {
		return strings.Join(groups[0], " or ")
	}
	parts := make([]string, len(groups))
	for i, g := range groups {
		parts[i] = strings.Join(g, " or ")
		if len(g) > 1 {
			parts[i] = "(" + parts[i] + ")"
		}
	}
	return strings.Join(parts, " and ")
}
