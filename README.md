# VeriPR (Minimal Runnable MVP)

Sandboxed multi-agent pull request reviewer and unit-test verifier written in Go.

## Architecture

1. **Baseline Check**: Runs `go test ./...` inside the sandbox to establish repository health.
2. **ReviewAgent (Read-Only)**: Inspects the PR diff using jailed read-only tools (`read_file`, `search_code`) and outputs structured JSON findings.
3. **VerifierAgent (Sandboxed Write & Test)**: Writes a reproduction unit test (`*_test.go` only — production files are protected) and runs `go test -race` inside a `LocalRunner` or network-isolated `DockerRunner`.
4. **Noise Filtering**: Drops unverified findings and outputs only sandbox-confirmed bugs along with execution traces and token usage.

## Quick Start

### 1. Run unit and end-to-end tests (no API key or Docker required)

```bash
go test -v ./...
```

### 2. Run CLI against a local Go repository

```bash
export LLM_API_KEY="your-api-key"
export LLM_BASE_URL="https://api.openai.com/v1" # or DeepSeek / OpenRouter endpoint
export LLM_MODEL="gpt-4o-mini"

go run ./cmd/veripr -repo /path/to/go-repo -diff /path/to/pr.diff -sandbox local
```

### 3. Run HTTP Server (REST API + SSE Live Traces + GitHub Webhook)

```bash
export LLM_API_KEY="your-api-key"
export GITHUB_WEBHOOK_SECRET="optional-webhook-secret"
export GITHUB_TOKEN="optional-github-token-for-pr-comments"

go run ./cmd/server -addr :8080 -sandbox local
```

Trigger a local review and stream live agent traces via SSE:

```bash
curl -X POST http://localhost:8080/api/reviews \
  -H "Content-Type: application/json" \
  -d '{"repo_path": "../veripr-sample"}'

curl -N http://localhost:8080/api/reviews/<job-id>/stream
```

### 4. Run Eval Benchmark (Baseline vs VeriPR)

Compare a single-shot diff-only prompt against VeriPR across the starter dataset (`eval/cases/`, 3 buggy PRs + 2 clean negative samples) and generate a Markdown report:

```bash
export LLM_API_KEY="your-api-key"
export LLM_BASE_URL="https://api.openai.com/v1"
export LLM_MODEL="gpt-4o-mini"

go run ./cmd/eval -cases eval/cases -mode both -sandbox local -out eval/report.md
```

### 5. Run Vue 3 Trace Dashboard

Start the Go HTTP server (`go run ./cmd/server -addr :8080 -sandbox local`), then in another terminal:

```bash
cd web
npm install
npm run dev
```

Open `http://localhost:5173` to trigger reviews, watch live SSE agent traces, and inspect sandbox-verified findings.

Switch `-sandbox docker` once Docker is installed to execute tests in an ephemeral `--network=none` container with CPU/memory/PID limits.
