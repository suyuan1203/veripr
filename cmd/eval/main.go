package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/veripr/veripr/internal/eval"
	"github.com/veripr/veripr/internal/llm"
)

func main() {
	var (
		casesDir    = flag.String("cases", "eval/cases", "Directory containing eval case subdirectories")
		mode        = flag.String("mode", "both", "Systems to evaluate: both, baseline, or veripr")
		sandboxMode = flag.String("sandbox", "local", "Sandbox mode for VeriPR: local or docker")
		dockerImage = flag.String("image", "golang:1.22", "Docker image used when -sandbox=docker")
		model       = flag.String("model", envOrDefault("LLM_MODEL", "gpt-4o-mini"), "LLM model name")
		baseURL     = flag.String("base-url", envOrDefault("LLM_BASE_URL", "https://api.openai.com/v1"), "OpenAI-compatible API base URL")
		maxTokens   = flag.Int("max-tokens", 200000, "Cumulative token budget per agent run")
		outFile     = flag.String("out", "eval/report.md", "Path to write the Markdown report (empty to skip writing file)")
	)
	flag.Parse()

	apiKey := os.Getenv("LLM_API_KEY")
	if apiKey == "" {
		log.Fatal("LLM_API_KEY environment variable is required")
	}

	cases, err := eval.LoadCases(*casesDir)
	if err != nil {
		log.Fatalf("load eval cases: %v", err)
	}
	if len(cases) == 0 {
		log.Fatalf("no eval cases found in %s", *casesDir)
	}

	client := llm.NewOpenAIClient(*baseURL, apiKey, *model)
	var summaries []eval.Summary

	if *mode == "both" || *mode == "baseline" {
		log.Printf("running Baseline across %d cases...", len(cases))
		var results []eval.CaseResult
		for _, c := range cases {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			res := eval.RunBaseline(ctx, client, c)
			cancel()
			log.Printf("  [baseline] %s -> TP=%d FP=%d FN=%d (%.2fs, tokens=%d)",
				res.CaseName, res.TruePositives, res.FalsePositives, res.FalseNegatives,
				float64(res.DurationMs)/1000.0, res.TotalTokens)
			results = append(results, res)
		}
		summaries = append(summaries, eval.Summarize("Baseline (Diff-Only Prompt)", results))
	}

	if *mode == "both" || *mode == "veripr" {
		log.Printf("running VeriPR across %d cases (sandbox=%s)...", len(cases), *sandboxMode)
		var results []eval.CaseResult
		for _, c := range cases {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			res := eval.RunVeriPR(ctx, client, c, *sandboxMode, *dockerImage, *maxTokens)
			cancel()
			log.Printf("  [veripr]   %s -> TP=%d FP=%d FN=%d (%.2fs, tokens=%d)",
				res.CaseName, res.TruePositives, res.FalsePositives, res.FalseNegatives,
				float64(res.DurationMs)/1000.0, res.TotalTokens)
			results = append(results, res)
		}
		summaries = append(summaries, eval.Summarize("VeriPR (Tools + Sandbox)", results))
	}

	md := eval.FormatMarkdown(summaries)
	fmt.Println(md)

	if *outFile != "" {
		if err := os.WriteFile(*outFile, []byte(md), 0o644); err != nil {
			log.Fatalf("write report %s: %v", *outFile, err)
		}
		log.Printf("saved evaluation report to %s", *outFile)
	}
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
