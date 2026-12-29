package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

// LocalRunner executes `go test` directly in the workspace directory with a strict timeout.
// Intended for local development and tests when Docker is not installed.
type LocalRunner struct {
	WorkDir string
	Timeout time.Duration
}

// NewLocalRunner creates a LocalRunner with a default 30-second timeout.
func NewLocalRunner(workDir string) *LocalRunner {
	return &LocalRunner{
		WorkDir: workDir,
		Timeout: 30 * time.Second,
	}
}

func (r *LocalRunner) RunGoTest(ctx context.Context, pkgPattern string, race bool) (*ExecResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()

	args := []string{"test", "-v"}
	if race {
		args = append(args, "-race")
	}
	args = append(args, pkgPattern)

	cmd := exec.CommandContext(runCtx, "go", args...)
	cmd.Dir = r.WorkDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return nil, err
		}
	}

	return &ExecResult{
		ExitCode: exitCode,
		Stdout:   truncateTail(stdout.String(), 4000),
		Stderr:   truncateTail(stderr.String(), 2000),
	}, nil
}

func truncateTail(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return "...(truncated)...\n" + s[len(s)-maxBytes:]
}
