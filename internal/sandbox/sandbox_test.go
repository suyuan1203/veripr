package sandbox

import (
	"strings"
	"testing"
)

func TestWorkspacePathJailAndEditGuards(t *testing.T) {
	dir := t.TempDir()
	ws, err := NewWorkspace(dir, NewLocalRunner(dir))
	if err != nil {
		t.Fatalf("NewWorkspace failed: %v", err)
	}

	// 1. Path traversal must be rejected.
	if _, err := ws.ResolveSafePath("../outside.go"); err == nil {
		t.Fatalf("expected error for path traversal, got nil")
	}

	// 2. Writing production files must be rejected.
	if _, err := ws.WriteTestFile("service.go", "package foo"); err == nil {
		t.Fatalf("expected error when writing non-test file, got nil")
	}

	// 3. Writing a *_test.go file succeeds.
	initial := "package foo\n\nfunc helper() int {\n\treturn 1\n}\n"
	if _, err := ws.WriteTestFile("repro_test.go", initial); err != nil {
		t.Fatalf("WriteTestFile failed: %v", err)
	}

	// 4. Missing old_string returns actionable self-correction feedback.
	msg, err := ws.EditTestFile("repro_test.go", "return 999", "return 2")
	if err != nil {
		t.Fatalf("EditTestFile unexpected error: %v", err)
	}
	if !strings.Contains(msg, "old_string not found") {
		t.Fatalf("expected not-found message, got: %s", msg)
	}

	// 5. Unique old_string replacement succeeds.
	msg, err = ws.EditTestFile("repro_test.go", "return 1", "return 2")
	if err != nil {
		t.Fatalf("EditTestFile failed: %v", err)
	}
	if !strings.HasPrefix(msg, "ok:") {
		t.Fatalf("expected ok message, got: %s", msg)
	}

	got, err := ws.ReadFile("repro_test.go", 1, 20)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if !strings.Contains(got, "return 2") {
		t.Fatalf("expected updated content, got:\n%s", got)
	}

	// 6. CleanupCreatedTests removes newly generated *_test.go files.
	ws.CleanupCreatedTests()
	if _, err := ws.ReadFile("repro_test.go", 1, 10); err == nil {
		t.Fatalf("expected repro_test.go to be removed after CleanupCreatedTests")
	}
}
