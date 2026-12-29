package server

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"time"

	"github.com/veripr/veripr/internal/agent"
)

// JobStatus tracks the lifecycle of an asynchronous review job.
type JobStatus string

const (
	StatusQueued    JobStatus = "queued"
	StatusRunning   JobStatus = "running"
	StatusCompleted JobStatus = "completed"
	StatusFailed    JobStatus = "failed"
)

// ReviewJob represents a single PR review execution and its telemetry.
type ReviewJob struct {
	ID         string             `json:"id"`
	Status     JobStatus          `json:"status"`
	Source     string             `json:"source"` // "local" or "github"
	Repo       string             `json:"repo"`
	PRNumber   int                `json:"pr_number,omitempty"`
	HeadSHA    string             `json:"head_sha,omitempty"`
	CreatedAt  time.Time          `json:"created_at"`
	FinishedAt *time.Time         `json:"finished_at,omitempty"`
	Error      string             `json:"error,omitempty"`
	Report     *agent.Report      `json:"report,omitempty"`
	Traces     []agent.TraceEvent `json:"traces,omitempty"`
}

// StreamEvent is pushed to SSE subscribers for live review progress.
type StreamEvent struct {
	Type  string            `json:"type"` // "trace", "status", "done"
	Trace *agent.TraceEvent `json:"trace,omitempty"`
	Job   *ReviewJob        `json:"job,omitempty"`
}

// Store holds review jobs in memory and broadcasts live events to SSE subscribers.
type Store struct {
	mu          sync.RWMutex
	jobs        map[string]*ReviewJob
	subscribers map[string]map[chan StreamEvent]struct{}
}

func NewStore() *Store {
	return &Store{
		jobs:        make(map[string]*ReviewJob),
		subscribers: make(map[string]map[chan StreamEvent]struct{}),
	}
}

func (s *Store) Create(source, repo string, prNumber int, headSHA string) *ReviewJob {
	job := &ReviewJob{
		ID:        newID(),
		Status:    StatusQueued,
		Source:    source,
		Repo:      repo,
		PRNumber:  prNumber,
		HeadSHA:   headSHA,
		CreatedAt: time.Now().UTC(),
	}

	s.mu.Lock()
	s.jobs[job.ID] = job
	s.mu.Unlock()

	return cloneJob(job)
}

func (s *Store) Get(id string) (*ReviewJob, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	job, ok := s.jobs[id]
	if !ok {
		return nil, false
	}
	return cloneJob(job), true
}

func (s *Store) List() []*ReviewJob {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*ReviewJob, 0, len(s.jobs))
	for _, job := range s.jobs {
		out = append(out, cloneJob(job))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func (s *Store) MarkRunning(id string) {
	s.mu.Lock()
	job, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	job.Status = StatusRunning
	snap := cloneJob(job)
	s.mu.Unlock()

	s.broadcast(id, StreamEvent{Type: "status", Job: snap})
}

func (s *Store) AppendTrace(id string, ev agent.TraceEvent) {
	s.mu.Lock()
	job, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	job.Traces = append(job.Traces, ev)
	s.mu.Unlock()

	evCopy := ev
	s.broadcast(id, StreamEvent{Type: "trace", Trace: &evCopy})
}

func (s *Store) Complete(id string, report *agent.Report) {
	now := time.Now().UTC()
	s.mu.Lock()
	job, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	job.Status = StatusCompleted
	job.FinishedAt = &now
	job.Report = report
	if report != nil && len(report.Traces) > 0 {
		job.Traces = report.Traces
	}
	snap := cloneJob(job)
	s.mu.Unlock()

	s.broadcast(id, StreamEvent{Type: "done", Job: snap})
}

func (s *Store) Fail(id string, errMsg string, report *agent.Report) {
	now := time.Now().UTC()
	s.mu.Lock()
	job, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return
	}
	job.Status = StatusFailed
	job.FinishedAt = &now
	job.Error = errMsg
	job.Report = report
	snap := cloneJob(job)
	s.mu.Unlock()

	s.broadcast(id, StreamEvent{Type: "done", Job: snap})
}

// Subscribe registers a buffered channel to receive live events for a job.
func (s *Store) Subscribe(id string) (chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 32)
	s.mu.Lock()
	if s.subscribers[id] == nil {
		s.subscribers[id] = make(map[chan StreamEvent]struct{})
	}
	s.subscribers[id][ch] = struct{}{}
	s.mu.Unlock()

	unsubscribe := func() {
		s.mu.Lock()
		if subs, ok := s.subscribers[id]; ok {
			delete(subs, ch)
			if len(subs) == 0 {
				delete(s.subscribers, id)
			}
		}
		s.mu.Unlock()
	}
	return ch, unsubscribe
}

func (s *Store) broadcast(id string, ev StreamEvent) {
	s.mu.RLock()
	subs := s.subscribers[id]
	targets := make([]chan StreamEvent, 0, len(subs))
	for ch := range subs {
		targets = append(targets, ch)
	}
	s.mu.RUnlock()

	for _, ch := range targets {
		select {
		case ch <- ev:
		default:
			// Drop event for slow subscriber to avoid blocking agent execution.
		}
	}
}

func cloneJob(src *ReviewJob) *ReviewJob {
	cp := *src
	if src.Traces != nil {
		cp.Traces = append([]agent.TraceEvent(nil), src.Traces...)
	}
	return &cp
}

func newID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return time.Now().Format("20060102150405.000000")
	}
	return hex.EncodeToString(b)
}
