package llm

import (
	"context"
	"fmt"
	"sync"
)

// ScriptedClient replays a predefined sequence of responses.
// Useful for offline demos and deterministic unit tests.
type ScriptedClient struct {
	mu        sync.Mutex
	responses []ChatResponse
	index     int
}

// NewScriptedClient creates a mock LLM client that returns responses in order.
func NewScriptedClient(responses ...ChatResponse) *ScriptedClient {
	return &ScriptedClient{responses: responses}
}

func (s *ScriptedClient) Chat(_ context.Context, _ ChatRequest) (*ChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.index >= len(s.responses) {
		return nil, fmt.Errorf("scripted client exhausted after %d calls", s.index)
	}
	resp := s.responses[s.index]
	s.index++
	return &resp, nil
}
