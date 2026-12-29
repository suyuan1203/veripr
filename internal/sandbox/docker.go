package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// DockerRunner executes `go test` inside an ephemeral, network-isolated Docker container.
type DockerRunner struct {
	WorkDir string
	Image   string
	Timeout time.Duration
}

// NewDockerRunner creates a DockerRunner with safe default resource caps.
func NewDockerRunner(workDir, image string) *DockerRunner {
	if image == "" {
		image = "golang:1.22"
	}
	return &DockerRunner{
		WorkDir: workDir,
		Image:   image,
		Timeout: 60 * time.Second,
	}
}

func (r *DockerRunner) RunGoTest(ctx context.Context, pkgPattern string, race bool) (*ExecResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()

	args := []string{
		"run", "--rm",
		"--network=none",
		"--memory=512m",
		"--cpus=1",
		"--pids-limit=128",
		"-v", fmt.Sprintf("%s:/workspace", r.WorkDir),
		"-w", "/workspace",
		r.Image,
		"go", "test", "-v",
	}
	if race {
		args = append(args, "-race")
	}
	args = append(args, pkgPattern)

	cmd := exec.CommandContext(runCtx, "docker", args...)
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
			return nil, fmt.Errorf("docker exec failed: %w", err)
		}
	}

	return &ExecResult{
		ExitCode: exitCode,
		Stdout:   truncateTail(stdout.String(), 4000),
		Stderr:   truncateTail(stderr.String(), 2000),
	}, nil
}
