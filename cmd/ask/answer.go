package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/florianorpeliere/grimoire/internal/answer"
	"github.com/florianorpeliere/grimoire/internal/embed"
)

// answerQuestion runs answer.Answer and prints its outcome. In text mode the
// answer streams to stdout as it arrives, then come the citations; the run
// summary (backend, model, prompt, tokens, cost, times) goes to stderr. With
// -json it prints one answer.Report to stdout. When the generation fails,
// the summary still goes to stderr, so the call can be accounted for.
func answerQuestion(ctx context.Context, conn *sql.DB, e embed.Embedder, g answer.Generation, question string, asJSON bool, stdout, stderr io.Writer) error {
	header := fmt.Sprintf("Backend: %s, model %s, prompt %s\n", g.Name(), g.Model, answer.Version())
	var onText func(string) error
	if !asJSON {
		fmt.Fprint(stderr, header)
		onText = func(delta string) error {
			_, err := io.WriteString(stdout, delta)
			return err
		}
	}
	r, err := answer.Answer(ctx, conn, e, g, question, onText)
	switch {
	case errors.Is(err, answer.ErrGenerate):
		if asJSON {
			fmt.Fprint(stderr, header)
		} else if r.Answer != "" {
			fmt.Fprintln(stdout)
		}
		fmt.Fprint(stderr, summary(r, g.Model))
		return err
	case err != nil:
		return explain(ctx, err)
	case asJSON:
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	if err := writeCitations(stdout, r); err != nil {
		return err
	}
	_, err = io.WriteString(stderr, summary(r, g.Model))
	return err
}

// writeCitations prints, after the streamed answer, the cited ids with their
// paths, the invalid ones flagged, and whether the answer refuses.
func writeCitations(w io.Writer, r answer.Report) error {
	var b strings.Builder
	if !strings.HasSuffix(r.Answer, "\n") {
		b.WriteString("\n")
	}
	if len(r.CitedIDs) == 0 {
		b.WriteString("\nCited: none\n")
	} else {
		fmt.Fprintf(&b, "\nCited: %d", len(r.CitedIDs))
		if len(r.InvalidCitedIDs) > 0 {
			fmt.Fprintf(&b, " (%d invalid)", len(r.InvalidCitedIDs))
		}
		b.WriteString("\n")
	}
	for _, id := range r.CitedIDs {
		if path, ok := r.Path(id); ok {
			fmt.Fprintf(&b, "  [%s] %s\n", id, path)
		} else {
			fmt.Fprintf(&b, "  [%s] INVALID: not among the retrieved passages\n", id)
		}
	}
	switch {
	case r.Refused:
		fmt.Fprintf(&b, "Refused: yes (%q)\n", answer.RefusalSentence)
	case r.Partial:
		fmt.Fprintf(&b, "Refused: partly (%q for part of the question)\n", answer.RefusalSentence)
	default:
		b.WriteString("Refused: no\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// summary ends the run summary on stderr, after the header line that names
// the backend, the requested model and the prompt version: tokens, cost and
// times. Unknown values are written "unknown"; a cost the backend does not
// measure, "not measured".
func summary(r answer.Report, requested string) string {
	var b strings.Builder
	if r.Model != "" && r.Model != requested {
		fmt.Fprintf(&b, "Model reported: %s\n", r.Model)
	}
	b.WriteString("Tokens: ")
	if u := r.Usage; u == nil {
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
	switch {
	case r.CostStatus == answer.CostNotMeasured:
		b.WriteString("not measured (local development backend)")
	case r.CostUSD == nil:
		b.WriteString("unknown")
	default:
		fmt.Fprintf(&b, "$%.4f", *r.CostUSD)
	}
	b.WriteString("\nTime: first token ")
	if r.FirstTokenMS == nil {
		b.WriteString("none")
	} else {
		fmt.Fprintf(&b, "%.0f ms", *r.FirstTokenMS)
	}
	fmt.Fprintf(&b, ", total %.0f ms (search %.0f ms)\n", r.TotalMS, r.SearchMS)
	if r.StopReason != "" && r.StopReason != "end_turn" {
		fmt.Fprintf(&b, "Stop reason: %s\n", r.StopReason)
	}
	return b.String()
}
