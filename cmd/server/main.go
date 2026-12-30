package main

import (
	"context"
	"encoding/json"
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
		demoMode    = flag.Bool("demo", false, "Run with a scripted demo LLM (no API key required) against ../veripr-sample")
	)
	flag.Parse()

	var llmClient llm.Client
	if *demoMode {
		llmClient = newDemoLLMClient()
		*model = "demo-scripted"
	} else {
		apiKey := os.Getenv("LLM_API_KEY")
		if apiKey == "" {
			log.Fatal("LLM_API_KEY environment variable is required (or pass -demo)")
		}
		llmClient = llm.NewOpenAIClient(*baseURL, apiKey, *model)
	}

	srv := server.New(server.Config{
		LLMClient:         llmClient,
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

type delayedClient struct {
	inner llm.Client
	delay time.Duration
}

func (d *delayedClient) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	select {
	case <-time.After(d.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return d.inner.Chat(ctx, req)
}

func newDemoLLMClient() llm.Client {
	nilTest, _ := json.Marshal(map[string]string{
		"path": "greeting_nil_repro_test.go",
		"content": `package sample

import "testing"

func TestFormatGreetingMissingUserPanics(t *testing.T) {
	store := NewStore()
	_, _ = FormatGreeting(store, "missing-id")
}
`,
	})
	raceTest, _ := json.Marshal(map[string]string{
		"path": "visit_race_repro_test.go",
		"content": `package sample

import "testing"

func TestTrackVisitsConcurrentRace(t *testing.T) {
	c := NewVisitCounter()
	ids := []string{"1", "2", "1", "2", "3", "4", "1", "2"}
	for i := 0; i < 50; i++ {
		TrackVisits(c, ids)
	}
}
`,
	})

	scripted := llm.NewScriptedClient(
		// ReviewAgent: inspect callers of GetUser and VisitCounter.Record
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1120},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_1",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "search_code",
						Arguments: `{"query":"GetUser"}`,
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1480},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_2",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "read_file",
						Arguments: `{"path":"handler.go","start_line":1,"end_line":40}`,
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1960},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `[
					{
						"file": "handler.go",
						"line": 14,
						"severity": "high",
						"category": "nil_pointer",
						"reason": "Store.GetUser now returns (nil, nil) on cache miss, while FormatGreeting dereferences u.Name without checking u == nil.",
						"verify_hint": "Call FormatGreeting(NewStore(), \"missing-id\") to trigger a nil pointer panic."
					},
					{
						"file": "user.go",
						"line": 48,
						"severity": "high",
						"category": "data_race",
						"reason": "VisitCounter.Record mutates c.counts without holding c.mu while TrackVisits invokes it concurrently from multiple goroutines.",
						"verify_hint": "Run TrackVisits with multiple user IDs under go test -race."
					}
				]`,
			},
		},
		// VerifierAgent #1: reproduce nil pointer panic in sandbox
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1640},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_3",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "write_test_file",
						Arguments: string(nilTest),
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1890},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_4",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "run_go_test",
						Arguments: `{"package":"./...","race":false}`,
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 2150},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `{
					"status": "VERIFIED_BUG",
					"test_file": "greeting_nil_repro_test.go",
					"evidence": "go test failed (exit_code=1) with unrecovered panic: runtime error: invalid memory address or nil pointer dereference at handler.go:14."
				}`,
			},
		},
		// VerifierAgent #2: reproduce data race in sandbox with -race
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 1720},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_5",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "write_test_file",
						Arguments: string(raceTest),
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 2040},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				ToolCalls: []llm.ToolCall{{
					ID:   "demo_6",
					Type: "function",
					Function: llm.FunctionCall{
						Name:      "run_go_test",
						Arguments: `{"package":"./...","race":true}`,
					},
				}},
			},
		},
		llm.ChatResponse{
			Usage: llm.Usage{TotalTokens: 2380},
			Message: llm.Message{
				Role: llm.RoleAssistant,
				Content: `{
					"status": "VERIFIED_BUG",
					"test_file": "visit_race_repro_test.go",
					"evidence": "go test -race failed (exit_code=1) with WARNING: DATA RACE and fatal error: concurrent map writes at user.go:48."
				}`,
			},
		},
	)

	return &delayedClient{inner: scripted, delay: 750 * time.Millisecond}
}
