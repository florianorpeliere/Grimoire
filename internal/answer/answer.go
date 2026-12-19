// Package answer answers a rules question from the SRD passages retrieved for
// it. Answer runs the whole pipeline: the default hybrid search, the
// generation request, the streamed answer, and the checks of what comes back
// (which passage ids it cites, which of those were not retrieved, whether it
// refuses). It returns a Report, whose JSON form the ask command prints and
// the eval harness reads. NewGeneration picks the backend and the model.
//
// The prompt lives in this package only (prompt.go). Every change to it is
// replayed against the eval set before merge (CLAUDE.md); Version changes
// with it, so runs made with different prompts can be told apart.
package answer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/florianorpeliere/grimoire/internal/llm"
)

// Passage is one retrieved SRD chunk, as sent to the model.
type Passage struct {
	ID   string // chunk id, e.g. "spells.fireball"
	Path string // citation path, e.g. "Spells > Fireball"
	Text string
}

// Version identifies the prompt: "sha256:" and the first 12 hex digits of
// the SHA-256 of the system prompt, the message formats and MaxTokens. It
// changes whenever any of them does.
func Version() string {
	h := sha256.New()
	for _, part := range []string{System, passageFormat, messageFormat, strconv.Itoa(MaxTokens)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))[:12]
}

// Request builds the generation request for question and its passages, in
// the order given (best first), with the output capped at MaxTokens.
func Request(model, question string, passages []Passage) llm.Request {
	var b strings.Builder
	for _, p := range passages {
		fmt.Fprintf(&b, passageFormat, p.ID, p.Path, p.Text)
	}
	return llm.Request{
		Model:     model,
		System:    System,
		MaxTokens: MaxTokens,
		Messages: []llm.Message{{
			Role: llm.RoleUser,
			Text: fmt.Sprintf(messageFormat, b.String(), question),
		}},
	}
}

// Check is what the answer says about its sources.
type Check struct {
	// Cited lists the ids the answer cites, in order of first citation,
	// each once.
	Cited []string
	// Invalid lists the cited ids that are not among the retrieved
	// passages, in the same order. A citation that is not a well-formed id
	// is invalid too: nothing written in brackets is dropped.
	Invalid []string
	// Refused is true when the answer starts with RefusalSentence.
	Refused bool
	// Partial is true when the answer does not start with RefusalSentence
	// but contains it later: it answers part of the question and says what
	// the SRD does not cover.
	Partial bool
}

// Analyze checks answer against the ids of the retrieved passages.
//
// A citation is any text between square brackets, split on commas and
// semicolons: the prompt reserves brackets for citations, one id per pair.
// Refusal matching ignores case, and leading spaces and Markdown emphasis
// (* and _) before the sentence.
func Analyze(answer string, retrieved []string) Check {
	c := Check{Cited: Citations(answer)}
	for _, id := range c.Cited {
		if !slices.Contains(retrieved, id) {
			c.Invalid = append(c.Invalid, id)
		}
	}
	lower := strings.ToLower(answer)
	sentence := strings.ToLower(RefusalSentence)
	c.Refused = strings.HasPrefix(strings.TrimLeft(lower, " \t\r\n*_"), sentence)
	c.Partial = !c.Refused && strings.Contains(lower, sentence)
	return c
}

// Citations returns the ids cited in answer, in order of first citation,
// each once. See Analyze for the form of a citation.
func Citations(answer string) []string {
	var ids []string
	for rest := answer; ; {
		open := strings.IndexByte(rest, '[')
		if open < 0 {
			return ids
		}
		rest = rest[open+1:]
		end := strings.IndexAny(rest, "[]")
		if end < 0 {
			return ids
		}
		if rest[end] == '[' { // "[a [b]": the first bracket is not closed
			continue
		}
		for _, id := range strings.FieldsFunc(rest[:end], func(r rune) bool { return r == ',' || r == ';' }) {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		rest = rest[end+1:]
	}
}
