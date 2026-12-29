package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"

	"github.com/veripr/veripr/internal/agent"
	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

func main() {
	var (
		repoPath    = flag.String("repo", ".", "Path to the target Go repository")
		diffFile    = flag.String("diff", "", "Path to a unified diff file (defaults to `git diff HEAD~1` in repo)")
		sandboxMode = flag.String("sandbox", "local", "Sandbox mode: local or docker")
		dockerImage = flag.String("image", "golang:1.22", "Docker image used when -sandbox=docker")
		model       = flag.String("model", envOrDefault("LLM_MODEL", "gpt-4o-mini"), "LLM model name")
		baseURL     = flag.String("base-url", envOrDefault("LLM_BASE_URL", "https://api.openai.com/v1"), "OpenAI-compatible API base URL")
		maxTokens   = flag.Int("max-tokens", 200000, "Cumulative token budget per agent run")
		verbose     = flag.Bool("verbose", true, "Print live agent step traces to stderr")
	)
	flag.Parse()

	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		log.Fatal("LLM_API_KEY environment variable is required")
	}

	diffText, err := loadDiff(*repoPath, *diffFile)
	if err != nil {
		log.Fatalf("load diff: %v", err)
	}

	var runner sandbox.Runner
	switch *sandboxMode {
	case "local":
		runner = sandbox.NewLocalRunner(*repoPath)
	case "docker":
		runner = sandbox.NewDockerRunner(*repoPath, *dockerImage)
	default:
		log.Fatalf("unsupported sandbox mode: %s (expected local or docker)", *sandboxMode)
	}

	ws, err := sandbox.NewWorkspace(*repoPath, runner)
	if err != nil {
		log.Fatalf("init workspace: %v", err)
	}

	opts := agent.PipelineOptions{
		MaxTokensPerAgent: *maxTokens,
	}
	if *verbose {
		opts.OnTrace = func(ev agent.TraceEvent) {
			log.Printf("[%s step=%d %s] %s (tokens=%d, dur=%s)",
				ev.AgentName, ev.Step, ev.Kind, ev.Detail, ev.Tokens, ev.Duration.Round(1e6))
		}
	}

	client := llm.NewOpenAIClient(*baseURL, apiKey, *model)
	pipeline := agent.NewPipeline(client, ws, opts)

	report, err := pipeline.Run(context.Background(), diffText)
	if err != nil {
		log.Fatalf("pipeline failed: %v", err)
	}

	out, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(out))
}

func loadDiff(repoPath, diffFile string) (string, error) {
	if diffFile != "" {
		raw, err := os.ReadFile(diffFile)
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}

	cmd := exec.Command("git", "diff", "HEAD~1")
	cmd.Dir = repoPath
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git diff failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
