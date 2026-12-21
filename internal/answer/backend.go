package answer

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claude"
	"github.com/florianorpeliere/grimoire/internal/llm/claudecli"
)

const (
	// EnvBackend names the generation backend when the caller does not.
	EnvBackend = "GRIMOIRE_BACKEND"
	// DefaultBackend is the backend used when neither the caller nor
	// GRIMOIRE_BACKEND names one.
	DefaultBackend = claude.Backend
	// DefaultModel is the model used when GRIMOIRE_MODEL is unset: Florian's
	// choice for development runs (2026-12-18), open until the first
	// measurement on the eval set.
	DefaultModel = "claude-sonnet-5-5"
)

// ErrUnknownBackend is returned for a backend name that is not in Backends.
var ErrUnknownBackend = errors.New("unknown backend")

// NewGenerator returns a generation backend configured by the environment.
// It fails, before any call, when the configuration is incomplete.
type NewGenerator func(getenv func(string) string) (llm.Generator, error)

// Backends maps backend names to their constructors.
type Backends map[string]NewGenerator

// DefaultBackends are the generation backends a caller can name. A new
// backend is one more entry. claudecli.Backend, the local Claude Code CLI, is
// for local development only and is never the default.
var DefaultBackends = Backends{
	claude.Backend: func(getenv func(string) string) (llm.Generator, error) {
		c, err := claude.FromEnv(getenv)
		if err != nil {
			return nil, err
		}
		return c, nil
	},
	claudecli.Backend: func(func(string) string) (llm.Generator, error) {
		c, err := claudecli.New()
		if err != nil {
			return nil, err
		}
		return c, nil
	},
}

// Names lists the backend names, sorted.
func (bs Backends) Names() []string {
	names := make([]string, 0, len(bs))
	for n := range bs {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Generation is the backend and model of answer runs, ready to call.
type Generation struct {
	llm.Generator
	Model string
}

// NewGeneration picks the backend (name, else GRIMOIRE_BACKEND, else
// DefaultBackend) among bs and the model (GRIMOIRE_MODEL, else DefaultModel),
// and builds the backend. An incomplete configuration, such as a missing API
// key, fails here, before any search or call. An unknown name is
// ErrUnknownBackend; when it comes from GRIMOIRE_BACKEND, the error says so.
func NewGeneration(name string, getenv func(string) string, bs Backends) (Generation, error) {
	fromEnv := false
	if name == "" {
		name, fromEnv = strings.TrimSpace(getenv(EnvBackend)), true
	}
	if name == "" {
		name = DefaultBackend
	}
	newGen, ok := bs[name]
	if !ok {
		err := fmt.Errorf("%w %q (want one of: %s)", ErrUnknownBackend, name, strings.Join(bs.Names(), ", "))
		if fromEnv {
			return Generation{}, fmt.Errorf("%s: %w", EnvBackend, err)
		}
		return Generation{}, err
	}
	model, err := llm.ModelFromEnv("", getenv)
	if errors.Is(err, llm.ErrNoModel) {
		model = DefaultModel
	}
	g, err := newGen(getenv)
	if err != nil {
		return Generation{}, fmt.Errorf("backend %s: %w", name, err)
	}
	return Generation{Generator: g, Model: model}, nil
}
