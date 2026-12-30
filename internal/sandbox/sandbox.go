package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ExecResult holds the result of running a command inside the sandbox.
type ExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// Runner executes commands inside an isolated environment (Docker or local dir).
type Runner interface {
	RunGoTest(ctx context.Context, pkgPattern string, race bool) (*ExecResult, error)
}

// Workspace provides jailed file operations and command execution for a repository.
type Workspace struct {
	root   string
	runner Runner

	mu           sync.Mutex
	createdTests map[string]struct{}
}

// NewWorkspace creates a jailed workspace rooted at rootDir.
func NewWorkspace(rootDir string, runner Runner) (*Workspace, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root: %w", err)
	}
	info, err := os.Stat(absRoot)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace root must be an existing directory: %s", absRoot)
	}
	return &Workspace{
		root:         absRoot,
		runner:       runner,
		createdTests: make(map[string]struct{}),
	}, nil
}

// Root returns the absolute path of the workspace root.
func (w *Workspace) Root() string {
	return w.root
}

// ResolveSafePath prevents path traversal outside the workspace root.
func (w *Workspace) ResolveSafePath(relPath string) (string, error) {
	cleaned := filepath.Clean(relPath)
	if filepath.IsAbs(cleaned) {
		return "", fmt.Errorf("absolute paths are not allowed: %s", relPath)
	}
	joined := filepath.Join(w.root, cleaned)
	absTarget, err := filepath.Abs(joined)
	if err != nil {
		return "", fmt.Errorf("resolve target path: %w", err)
	}
	rel, err := filepath.Rel(w.root, absTarget)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path escapes workspace root: %s", relPath)
	}
	return absTarget, nil
}

// ReadFile reads lines [startLine, endLine] (1-indexed, inclusive) with a hard line cap.
func (w *Workspace) ReadFile(relPath string, startLine, endLine int) (string, error) {
	const maxLinesPerRead = 150

	safePath, err := w.ResolveSafePath(relPath)
	if err != nil {
		return "", err
	}
	f, err := os.Open(safePath)
	if err != nil {
		return "", fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	if startLine < 1 {
		startLine = 1
	}
	if endLine < startLine {
		endLine = startLine + maxLinesPerRead - 1
	}
	if endLine-startLine+1 > maxLinesPerRead {
		endLine = startLine + maxLinesPerRead - 1
	}

	var b strings.Builder
	scanner := bufio.NewScanner(f)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		if lineNum < startLine {
			continue
		}
		if lineNum > endLine {
			break
		}
		fmt.Fprintf(&b, "%4d | %s\n", lineNum, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("scan file: %w", err)
	}
	if b.Len() == 0 {
		return "(no lines in requested range)", nil
	}
	return b.String(), nil
}

// SearchText performs a bounded substring search across Go files in the workspace.
func (w *Workspace) SearchText(query string) (string, error) {
	if strings.TrimSpace(query) == "" {
		return "", fmt.Errorf("query must not be empty")
	}

	const maxMatches = 30
	var b strings.Builder
	matches := 0

	err := filepath.WalkDir(w.root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(w.root, path)
		lines := strings.Split(string(raw), "\n")
		for idx, line := range lines {
			if strings.Contains(line, query) {
				fmt.Fprintf(&b, "%s:%d: %s\n", rel, idx+1, strings.TrimSpace(line))
				matches++
				if matches >= maxMatches {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("search workspace: %w", err)
	}
	if matches == 0 {
		return "no matches found", nil
	}
	return b.String(), nil
}

// WriteTestFile writes a new or updated Go test file.
// It strictly restricts writes to *_test.go so the VerifierAgent cannot modify production code.
func (w *Workspace) WriteTestFile(relPath, content string) (string, error) {
	if !strings.HasSuffix(relPath, "_test.go") {
		return "", fmt.Errorf("write rejected: only *_test.go files may be written, got %q", relPath)
	}
	safePath, err := w.ResolveSafePath(relPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(safePath), 0o755); err != nil {
		return "", fmt.Errorf("create parent directory: %w", err)
	}
	_, statErr := os.Stat(safePath)
	existedBefore := statErr == nil

	if err := os.WriteFile(safePath, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write test file: %w", err)
	}
	if !existedBefore {
		w.mu.Lock()
		w.createdTests[safePath] = struct{}{}
		w.mu.Unlock()
	}
	return fmt.Sprintf("ok: wrote %d bytes to %s", len(content), relPath), nil
}

// CleanupCreatedTests removes any *_test.go files created by WriteTestFile so
// verifying one finding never contaminates subsequent findings.
func (w *Workspace) CleanupCreatedTests() {
	w.mu.Lock()
	paths := make([]string, 0, len(w.createdTests))
	for p := range w.createdTests {
		paths = append(paths, p)
	}
	w.createdTests = make(map[string]struct{})
	w.mu.Unlock()

	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// EditTestFile applies a unique search-and-replace edit to a *_test.go file.
// Returns actionable error messages so the LLM can self-correct on the next turn.
func (w *Workspace) EditTestFile(relPath, oldString, newString string) (string, error) {
	if !strings.HasSuffix(relPath, "_test.go") {
		return "", fmt.Errorf("edit rejected: only *_test.go files may be edited, got %q", relPath)
	}
	safePath, err := w.ResolveSafePath(relPath)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(safePath)
	if err != nil {
		return fmt.Sprintf("error: file not found: %v", err), nil
	}
	content := string(raw)

	count := strings.Count(content, oldString)
	if count == 0 {
		return "error: old_string not found. Call read_file to inspect exact content and indentation.", nil
	}
	if count > 1 {
		return fmt.Sprintf("error: old_string matched %d times. Include more surrounding lines to make it unique.", count), nil
	}

	updated := strings.Replace(content, oldString, newString, 1)
	if err := os.WriteFile(safePath, []byte(updated), 0o644); err != nil {
		return "", fmt.Errorf("save edited test file: %w", err)
	}
	return fmt.Sprintf("ok: updated %s", relPath), nil
}

// RunGoTest delegates test execution to the configured sandbox runner.
func (w *Workspace) RunGoTest(ctx context.Context, pkgPattern string, race bool) (*ExecResult, error) {
	if pkgPattern == "" {
		pkgPattern = "./..."
	}
	if strings.HasPrefix(pkgPattern, "-") {
		return nil, fmt.Errorf("invalid package pattern: %s", pkgPattern)
	}
	return w.runner.RunGoTest(ctx, pkgPattern, race)
}
