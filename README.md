# VeriPR

**Sandboxed multi-agent pull request reviewer and unit-test verifier written in Go + Vue 3.**

Unlike diff-only LLM reviewers that guess from partial context and flood PRs with false positives, VeriPR inspects repository callers with jailed read-only tools, generates reproduction unit tests (`*_test.go` only), executes `go test -race` inside an isolated sandbox, and reports **only sandbox-verified defects**.

![VeriPR Live Demo](docs/demo.gif)

---

## Architecture

1. **Baseline Check**: Runs `go test ./...` inside the sandbox to establish repository health.
2. **ReviewAgent (Read-Only)**: Inspects the PR diff using jailed read-only tools (`read_file`, `search_code`) and outputs structured JSON findings at the actual crash site.
3. **VerifierAgent (Sandboxed Write & Test)**: Writes a minimal reproduction test (`*_test.go` only — production files are protected by path-jail guards), runs `go test -race` inside `LocalRunner` or a network-isolated `DockerRunner` (`--network=none`, memory/CPU/PID limits), and confirms whether a real runtime panic or data race occurs.
4. **Noise Filtering & Observability**: Drops unverified candidates, cleans up generated test files between findings, and streams live step-by-step LLM/tool traces over Server-Sent Events (SSE) to the Vue 3 dashboard.

---

## Evaluation Benchmark (Baseline vs VeriPR)

Evaluated across `eval/cases/` (3 buggy Go PRs covering cross-file nil dereference, concurrent map write data race, and divide-by-zero + 2 clean negative-sample PRs with proper nil guards and mutex synchronization):

| System | Cases | Recall (Bug Detection) | Precision | Clean-PR FPR | Avg Latency | Total Tokens |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **Baseline (Diff-Only Prompt)** | 5 (3 buggy / 2 clean) | 66.7% (2/3) | 40.0% | 100.0% | 2.34s | 3,899 |
| **VeriPR (Tools + Sandbox)** | 5 (3 buggy / 2 clean) | **100.0% (3/3)** | **100.0%** | **0.0%** | 5.15s | 47,276 |

### Key Engineering Iterations (v1 -> v2)
- **Resilient JSON extraction**: Handled LLM responses that prepend prose before fenced ` ```json ` blocks.
- **Per-finding sandbox isolation**: Automatically cleans up newly created `*_test.go` files after each finding so one reproduction test never contaminates subsequent findings.
- **Anti-self-proving verification rules**: Prevented `VerifierAgent` from fabricating hypothetical callers or asserting subjective API preferences, requiring real runtime panics, `-race` warnings, or objective defects on existing repository paths.

---

## Quick Start

### 1. Run unit and end-to-end tests (no API key or Docker required)

```bash
go test -v -race ./...
```

### 2. Run CLI against a local Go repository

```bash
export LLM_API_KEY="your-api-key"
export LLM_BASE_URL="https://api.openai.com/v1" # or DeepSeek / OpenRouter endpoint
export LLM_MODEL="gpt-4o-mini"

go run ./cmd/veripr -repo /path/to/go-repo -diff /path/to/pr.diff -sandbox local
```

### 3. Run HTTP Server (REST API + SSE Live Traces + GitHub Webhook)

With a real LLM:
```bash
export LLM_API_KEY="your-api-key"
export GITHUB_WEBHOOK_SECRET="optional-webhook-secret"
export GITHUB_TOKEN="optional-github-token-for-pr-comments"

go run ./cmd/server -addr :8080 -sandbox local
```

Or run in scripted demo mode (no API key required):
```bash
go run ./cmd/server -demo -addr :8080 -sandbox local
```

Trigger a local review and stream live agent traces via SSE:
```bash
curl -X POST http://localhost:8080/api/reviews \
  -H "Content-Type: application/json" \
  -d '{"repo_path": "../veripr-sample"}'

curl -N http://localhost:8080/api/reviews/<job-id>/stream
```

### 4. Run Vue 3 Trace Dashboard

With the Go HTTP server running on `:8080`:
```bash
cd web
npm install
npm run dev
```

Open `http://localhost:5173` to trigger reviews, watch live SSE agent traces, and inspect sandbox-verified findings.

### 5. Run Eval Benchmark

```bash
go run ./cmd/eval -cases eval/cases -mode both -sandbox local -out eval/report.md
```

Switch `-sandbox docker` once Docker is installed to execute tests in an ephemeral `--network=none` container with CPU/memory/PID limits.
