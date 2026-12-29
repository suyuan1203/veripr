package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/veripr/veripr/internal/agent"
	gh "github.com/veripr/veripr/internal/github"
	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

// Config holds runtime dependencies and settings for the HTTP server.
type Config struct {
	LLMClient         llm.Client
	GitHubClient      *gh.Client
	WebhookSecret     string
	SandboxMode       string // "local" or "docker"
	DockerImage       string
	MaxTokensPerAgent int
}

// Server exposes REST, SSE, and GitHub webhook endpoints for VeriPR.
type Server struct {
	cfg   Config
	store *Store
	mux   *http.ServeMux
}

// New creates a configured HTTP Server.
func New(cfg Config) *Server {
	if cfg.SandboxMode == "" {
		cfg.SandboxMode = "local"
	}
	if cfg.DockerImage == "" {
		cfg.DockerImage = "golang:1.22"
	}
	if cfg.MaxTokensPerAgent <= 0 {
		cfg.MaxTokensPerAgent = 200000
	}

	s := &Server{
		cfg:   cfg,
		store: NewStore(),
		mux:   http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Permissive CORS headers for local frontend dashboard development.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("POST /api/reviews", s.handleCreateReview)
	s.mux.HandleFunc("GET /api/reviews", s.handleListReviews)
	s.mux.HandleFunc("GET /api/reviews/{id}", s.handleGetReview)
	s.mux.HandleFunc("GET /api/reviews/{id}/stream", s.handleStreamReview)
	s.mux.HandleFunc("POST /webhook/github", s.handleGitHubWebhook)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"sandbox": s.cfg.SandboxMode,
	})
}

type createReviewRequest struct {
	RepoPath string `json:"repo_path"`
	Diff     string `json:"diff,omitempty"`
}

func (s *Server) handleCreateReview(w http.ResponseWriter, r *http.Request) {
	var req createReviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if strings.TrimSpace(req.RepoPath) == "" {
		writeError(w, http.StatusBadRequest, "repo_path is required")
		return
	}

	job := s.store.Create("local", req.RepoPath, 0, "")
	go s.runLocalJob(job.ID, req.RepoPath, req.Diff)

	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleListReviews(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"reviews": s.store.List(),
	})
}

func (s *Server) handleGetReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.store.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "review job not found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleStreamReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	job, ok := s.store.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "review job not found")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Subscribe before replaying existing state to avoid missing events.
	ch, unsubscribe := s.store.Subscribe(id)
	defer unsubscribe()

	// Replay already-recorded traces.
	for i := range job.Traces {
		ev := job.Traces[i]
		sendSSE(w, flusher, StreamEvent{Type: "trace", Trace: &ev})
	}
	if job.Status == StatusCompleted || job.Status == StatusFailed {
		sendSSE(w, flusher, StreamEvent{Type: "done", Job: job})
		return
	}

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev := <-ch:
			sendSSE(w, flusher, ev)
			if ev.Type == "done" {
				return
			}
		}
	}
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	payload, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read webhook body failed")
		return
	}

	sig := r.Header.Get("X-Hub-Signature-256")
	if !gh.VerifySignature(s.cfg.WebhookSecret, payload, sig) {
		writeError(w, http.StatusUnauthorized, "invalid webhook signature")
		return
	}

	eventType := r.Header.Get("X-GitHub-Event")
	if eventType == "ping" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "pong"})
		return
	}
	if eventType != "pull_request" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "event": eventType})
		return
	}

	var prEvent gh.PullRequestEvent
	if err := json.Unmarshal(payload, &prEvent); err != nil {
		writeError(w, http.StatusBadRequest, "invalid pull_request payload")
		return
	}

	switch prEvent.Action {
	case "opened", "synchronize", "reopened":
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored", "action": prEvent.Action})
		return
	}

	job := s.store.Create("github", prEvent.Repository.FullName, prEvent.Number, prEvent.PullRequest.Head.SHA)
	go s.runGitHubJob(job.ID, prEvent)

	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) runLocalJob(jobID, repoPath, diffText string) {
	s.store.MarkRunning(jobID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if strings.TrimSpace(diffText) == "" {
		cmd := exec.CommandContext(ctx, "git", "diff", "HEAD~1")
		cmd.Dir = repoPath
		out, err := cmd.CombinedOutput()
		if err != nil {
			s.store.Fail(jobID, fmt.Sprintf("git diff HEAD~1 failed: %v (%s)", err, strings.TrimSpace(string(out))), nil)
			return
		}
		diffText = string(out)
	}

	report, err := s.executePipeline(ctx, jobID, repoPath, diffText)
	if err != nil {
		s.store.Fail(jobID, err.Error(), report)
		return
	}
	s.store.Complete(jobID, report)
}

func (s *Server) runGitHubJob(jobID string, ev gh.PullRequestEvent) {
	s.store.MarkRunning(jobID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if s.cfg.GitHubClient == nil {
		s.store.Fail(jobID, "github client is not configured", nil)
		return
	}

	diffText, err := s.cfg.GitHubClient.FetchPRDiff(ctx, ev.Repository.FullName, ev.Number)
	if err != nil {
		s.store.Fail(jobID, fmt.Sprintf("fetch PR diff: %v", err), nil)
		return
	}

	tmpDir, err := os.MkdirTemp("", "veripr-pr-*")
	if err != nil {
		s.store.Fail(jobID, fmt.Sprintf("create temp dir: %v", err), nil)
		return
	}
	defer os.RemoveAll(tmpDir)

	if err := clonePRBranch(ctx, ev.Repository.CloneURL, ev.PullRequest.Head.Ref, tmpDir); err != nil {
		s.store.Fail(jobID, fmt.Sprintf("clone repo: %v", err), nil)
		return
	}

	report, err := s.executePipeline(ctx, jobID, tmpDir, diffText)
	if err != nil {
		s.store.Fail(jobID, err.Error(), report)
		return
	}

	// Best-effort PR summary comment when GITHUB_TOKEN is configured.
	if err := s.cfg.GitHubClient.PostIssueComment(ctx, ev.Repository.FullName, ev.Number, formatMarkdownComment(report)); err != nil {
		log.Printf("job %s: skipped posting GitHub PR comment: %v", jobID, err)
	}

	s.store.Complete(jobID, report)
}

func (s *Server) executePipeline(ctx context.Context, jobID, repoPath, diffText string) (*agent.Report, error) {
	var runner sandbox.Runner
	switch s.cfg.SandboxMode {
	case "docker":
		runner = sandbox.NewDockerRunner(repoPath, s.cfg.DockerImage)
	default:
		runner = sandbox.NewLocalRunner(repoPath)
	}

	ws, err := sandbox.NewWorkspace(repoPath, runner)
	if err != nil {
		return nil, fmt.Errorf("init workspace: %w", err)
	}

	opts := agent.PipelineOptions{
		MaxTokensPerAgent: s.cfg.MaxTokensPerAgent,
		OnTrace: func(ev agent.TraceEvent) {
			s.store.AppendTrace(jobID, ev)
		},
	}

	pipeline := agent.NewPipeline(s.cfg.LLMClient, ws, opts)
	return pipeline.Run(ctx, diffText)
}

func clonePRBranch(ctx context.Context, cloneURL, branch, destDir string) error {
	args := []string{"clone", "--depth=1"}
	if branch != "" {
		args = append(args, "--branch", branch)
	}
	args = append(args, cloneURL, destDir)

	cmd := exec.CommandContext(ctx, "git", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func formatMarkdownComment(r *agent.Report) string {
	var b strings.Builder
	b.WriteString("## VeriPR Sandboxed Review Summary\n\n")
	if len(r.VerifiedFindings) == 0 {
		b.WriteString("No sandbox-verified defects found.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Found **%d sandbox-verified defect(s)** (filtered %d unverified candidate(s), total tokens: %d).\n\n",
		len(r.VerifiedFindings), r.FilteredCount, r.TotalTokens)

	for i, f := range r.VerifiedFindings {
		fmt.Fprintf(&b, "### %d. `[%s]` %s:%d (%s)\n", i+1, strings.ToUpper(f.Severity), f.File, f.Line, f.Category)
		fmt.Fprintf(&b, "- **Reason**: %s\n", f.Reason)
		if f.TestFile != "" {
			fmt.Fprintf(&b, "- **Reproduction Test**: `%s`\n", f.TestFile)
		}
		fmt.Fprintf(&b, "- **Sandbox Evidence**: %s\n\n", f.Evidence)
	}
	return b.String()
}

func sendSSE(w http.ResponseWriter, flusher http.Flusher, ev StreamEvent) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, string(data))
	flusher.Flush()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
