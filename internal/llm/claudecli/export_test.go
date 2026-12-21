package claudecli

import (
	"context"
	"os/exec"
)

// NewFake returns a CLI whose process is the test binary at path, running
// only the test named run, with the CLI's arguments after "--".
func NewFake(path, run string) *CLI {
	return &CLI{path: path, command: func(ctx context.Context, path string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, path, append([]string{"-test.run=^" + run + "$", "--"}, args...)...)
	}}
}

// NewAt returns a CLI that runs the program at path.
func NewAt(path string) *CLI {
	return &CLI{path: path, command: exec.CommandContext}
}

// NoProcess returns a CLI that calls fail if it is about to start a process,
// which never is the real CLI.
func NoProcess(fail func()) *CLI {
	return &CLI{path: Program, command: func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		fail()
		return exec.CommandContext(ctx, "/nonexistent/grimoire-test-program")
	}}
}

// CLIArgs exposes cliArgs.
var CLIArgs = cliArgs
