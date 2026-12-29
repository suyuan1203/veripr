package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

// Handler executes a single tool call given raw JSON arguments.
type Handler func(ctx context.Context, argsJSON string) (string, error)

// Registry maps tool names to their JSON Schema definitions and Go handlers.
type Registry struct {
	defs     []llm.ToolDefinition
	handlers map[string]Handler
}

// NewRegistry creates an empty tool registry.
func NewRegistry() *Registry {
	return &Registry{
		handlers: make(map[string]Handler),
	}
}

// Register adds a tool definition and its handler.
func (r *Registry) Register(name, description, schemaJSON string, h Handler) {
	r.defs = append(r.defs, llm.ToolDefinition{
		Type: "function",
		Function: llm.FunctionDefinition{
			Name:        name,
			Description: description,
			Parameters:  json.RawMessage(schemaJSON),
		},
	})
	r.handlers[name] = h
}

// Definitions returns all registered tool schemas for the LLM request.
func (r *Registry) Definitions() []llm.ToolDefinition {
	return r.defs
}

// Execute dispatches a tool call by name. Tool errors are returned as readable strings
// so the model can inspect the failure and self-correct.
func (r *Registry) Execute(ctx context.Context, name, argsJSON string) string {
	h, ok := r.handlers[name]
	if !ok {
		return fmt.Sprintf("error: unknown tool %q", name)
	}
	out, err := h(ctx, argsJSON)
	if err != nil {
		return fmt.Sprintf("error: %v", err)
	}
	return out
}

// NewReadOnlyRegistry registers only read-only code inspection tools for the ReviewAgent.
func NewReadOnlyRegistry(ws *sandbox.Workspace) *Registry {
	reg := NewRegistry()
	registerReadTools(reg, ws)
	return reg
}

// NewVerifierRegistry registers read tools plus sandboxed test-writing and `go test` tools.
func NewVerifierRegistry(ws *sandbox.Workspace) *Registry {
	reg := NewRegistry()
	registerReadTools(reg, ws)

	reg.Register(
		"write_test_file",
		"Create or overwrite a Go test file (*_test.go only). Production files cannot be modified.",
		`{
			"type": "object",
			"properties": {
				"path":    { "type": "string", "description": "Relative path ending with _test.go" },
				"content": { "type": "string", "description": "Complete Go test file source code" }
			},
			"required": ["path", "content"]
		}`,
		func(_ context.Context, argsJSON string) (string, error) {
			var args struct {
				Path    string `json:"path"`
				Content string `json:"content"`
			}
			if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			return ws.WriteTestFile(args.Path, args.Content)
		},
	)

	reg.Register(
		"edit_test_file",
		"Apply a unique search-and-replace edit to an existing *_test.go file.",
		`{
			"type": "object",
			"properties": {
				"path":       { "type": "string", "description": "Relative path ending with _test.go" },
				"old_string": { "type": "string", "description": "Exact unique snippet to replace" },
				"new_string": { "type": "string", "description": "Replacement snippet" }
			},
			"required": ["path", "old_string", "new_string"]
		}`,
		func(_ context.Context, argsJSON string) (string, error) {
			var args struct {
				Path      string `json:"path"`
				OldString string `json:"old_string"`
				NewString string `json:"new_string"`
			}
			if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			return ws.EditTestFile(args.Path, args.OldString, args.NewString)
		},
	)

	reg.Register(
		"run_go_test",
		"Run `go test` inside the isolated sandbox and return exit code, stdout, and stderr.",
		`{
			"type": "object",
			"properties": {
				"package": { "type": "string", "description": "Go package pattern, e.g. ./..." },
				"race":    { "type": "boolean", "description": "Enable Go race detector (-race)" }
			}
		}`,
		func(ctx context.Context, argsJSON string) (string, error) {
			var args struct {
				Package string `json:"package"`
				Race    bool   `json:"race"`
			}
			if argsJSON != "" {
				if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
			}
			res, err := ws.RunGoTest(ctx, args.Package, args.Race)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("exit_code=%d\n--- stdout ---\n%s\n--- stderr ---\n%s",
				res.ExitCode, res.Stdout, res.Stderr), nil
		},
	)

	return reg
}

func registerReadTools(reg *Registry, ws *sandbox.Workspace) {
	reg.Register(
		"read_file",
		"Read a line range from a file in the repository (max 150 lines per call).",
		`{
			"type": "object",
			"properties": {
				"path":       { "type": "string", "description": "Relative path to the file" },
				"start_line": { "type": "integer", "description": "1-indexed start line" },
				"end_line":   { "type": "integer", "description": "1-indexed end line" }
			},
			"required": ["path", "start_line", "end_line"]
		}`,
		func(_ context.Context, argsJSON string) (string, error) {
			var args struct {
				Path      string `json:"path"`
				StartLine int    `json:"start_line"`
				EndLine   int    `json:"end_line"`
			}
			if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			return ws.ReadFile(args.Path, args.StartLine, args.EndLine)
		},
	)

	reg.Register(
		"search_code",
		"Search for a symbol or substring across Go files in the repository.",
		`{
			"type": "object",
			"properties": {
				"query": { "type": "string", "description": "Symbol or text to search for" }
			},
			"required": ["query"]
		}`,
		func(_ context.Context, argsJSON string) (string, error) {
			var args struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			return ws.SearchText(args.Query)
		},
	)
}
