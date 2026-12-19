package answer

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/florianorpeliere/grimoire/internal/llm"
	"github.com/florianorpeliere/grimoire/internal/llm/claude"
	"github.com/florianorpeliere/grimoire/internal/llm/claudecli"
	"github.com/florianorpeliere/grimoire/internal/llm/llmtest"
)

func TestNewGeneration(t *testing.T) {
	fake := &llmtest.Fake{}
	fakes := Backends{
		DefaultBackend: func(func(string) string) (llm.Generator, error) { return fake, nil },
		"other":        func(func(string) string) (llm.Generator, error) { return fake, nil },
	}
	tests := []struct {
		name        string
		backend     string
		env         map[string]string
		real        bool   // use DefaultBackends instead of fakes
		path        string // PATH, when set
		wantBackend string
		wantModel   string
		wantErr     error
		wantMsg     string
	}{
		{name: "default backend is the Claude API, default model", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key"},
			wantBackend: claude.Backend, wantModel: "claude-sonnet-5-5"},
		{name: "model from the environment", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key", llm.EnvModel: "claude-haiku-5-5"},
			wantBackend: claude.Backend, wantModel: "claude-haiku-5-5"},
		{name: "blank model takes the default", real: true,
			env:         map[string]string{claude.EnvAPIKey: "test-key", llm.EnvModel: "  "},
			wantBackend: claude.Backend, wantModel: DefaultModel},
		{name: "backend from the environment", env: map[string]string{EnvBackend: "other"},
			wantBackend: llmtest.DefaultName, wantModel: DefaultModel},
		{name: "name wins over the environment", backend: DefaultBackend, env: map[string]string{EnvBackend: "nope"},
			wantBackend: llmtest.DefaultName, wantModel: DefaultModel},
		{name: "no API key", real: true, env: map[string]string{}, wantErr: claude.ErrNoAPIKey,
			wantMsg: "backend claude-api: ANTHROPIC_API_KEY is not set"},
		{name: "blank API key", real: true, env: map[string]string{claude.EnvAPIKey: " "}, wantErr: claude.ErrNoAPIKey},
		{name: "unknown backend name", backend: "nope", wantErr: ErrUnknownBackend,
			wantMsg: `unknown backend "nope" (want one of: claude-api, other)`},
		{name: "CLI backend by name, no API key needed", backend: claudecli.Backend, real: true, path: "fake-claude",
			env: map[string]string{llm.EnvModel: "claude-haiku-5-5"}, wantBackend: claudecli.Backend, wantModel: "claude-haiku-5-5"},
		{name: "CLI backend from the environment, default model", real: true, path: "fake-claude",
			env: map[string]string{EnvBackend: claudecli.Backend}, wantBackend: claudecli.Backend, wantModel: DefaultModel},
		{name: "CLI backend, CLI missing", backend: claudecli.Backend, real: true, path: "empty", wantErr: claudecli.ErrNoCLI,
			wantMsg: "backend claude-cli: claude CLI not found in PATH"},
		{name: "unknown backend in the environment", env: map[string]string{EnvBackend: "nope"}, wantErr: ErrUnknownBackend,
			wantMsg: `GRIMOIRE_BACKEND: unknown backend "nope"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			switch tt.path {
			case "fake-claude": // a PATH with an executable named claude, never run
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, claudecli.Program), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", dir)
			case "empty":
				t.Setenv("PATH", t.TempDir())
			}
			bs := fakes
			if tt.real {
				bs = DefaultBackends
			}
			g, err := NewGeneration(tt.backend, func(k string) string { return tt.env[k] }, bs)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantMsg) {
					t.Errorf("err = %q, want it to contain %q", err, tt.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g.Name() != tt.wantBackend || g.Model != tt.wantModel {
				t.Errorf("backend %s, model %s; want %s, %s", g.Name(), g.Model, tt.wantBackend, tt.wantModel)
			}
		})
	}
}

func TestBackendNames(t *testing.T) {
	bs := Backends{"b": nil, "a": nil, "c": nil}
	if got := bs.Names(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Errorf("Names() = %q, want sorted", got)
	}
	if got := DefaultBackends.Names(); !slices.Equal(got, []string{claude.Backend, claudecli.Backend}) {
		t.Errorf("DefaultBackends = %q, want %s and %s", got, claude.Backend, claudecli.Backend)
	}
	if DefaultBackend != claude.Backend {
		t.Errorf("DefaultBackend = %s, want %s: the CLI backend is never the default", DefaultBackend, claude.Backend)
	}
}
