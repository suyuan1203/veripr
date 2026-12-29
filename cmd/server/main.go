package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	gh "github.com/veripr/veripr/internal/github"
	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/server"
)

func main() {
	var (
		addr        = flag.String("addr", ":8080", "HTTP listen address")
		sandboxMode = flag.String("sandbox", "local", "Sandbox mode: local or docker")
		dockerImage = flag.String("image", "golang:1.22", "Docker image used when -sandbox=docker")
		model       = flag.String("model", envOrDefault("LLM_MODEL", "gpt-4o-mini"), "LLM model name")
		baseURL     = flag.String("base-url", envOrDefault("LLM_BASE_URL", "https://api.openai.com/v1"), "OpenAI-compatible API base URL")
		maxTokens   = flag.Int("max-tokens", 200000, "Cumulative token budget per agent run")
	)
	flag.Parse()

	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		log.Fatal("LLM_API_KEY environment variable is required")
	}

	srv := server.New(server.Config{
		LLMClient:         llm.NewOpenAIClient(*baseURL, apiKey, *model),
		GitHubClient:      gh.NewClient(os.Getenv("GITHUB_TOKEN")),
		WebhookSecret:     os.Getenv("GITHUB_WEBHOOK_SECRET"),
		SandboxMode:       *sandboxMode,
		DockerImage:       *dockerImage,
		MaxTokensPerAgent: *maxTokens,
	})

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("veripr server listening on %s (sandbox=%s, model=%s)", *addr, *sandboxMode, *model)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	log.Println("shutting down veripr server...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("shutdown error: %v", err)
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
