package eval

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/veripr/veripr/internal/agent"
)

func TestLoadStarterCases(t *testing.T) {
	casesDir := filepath.Join("..", "..", "eval", "cases")
	cases, err := LoadCases(casesDir)
	if err != nil {
		t.Fatalf("LoadCases failed: %v", err)
	}
	if len(cases) != 5 {
		t.Fatalf("expected 5 starter cases, got %d", len(cases))
	}

	buggy, clean := 0, 0
	for _, c := range cases {
		if c.Spec.Kind == "clean" {
			clean++
		} else {
			buggy++
		}
	}
	if buggy != 3 || clean != 2 {
		t.Fatalf("expected 3 buggy and 2 clean cases, got %d buggy and %d clean", buggy, clean)
	}
}

func TestGradeAndSummarizeMetrics(t *testing.T) {
	buggySpec := CaseSpec{
		Name: "01_nil_pointer",
		Kind: "buggy",
		ExpectedBugs: []ExpectedBug{{
			File:     "handler.go",
			Category: "nil_pointer",
			MinLine:  6,
			MaxLine:  14,
		}},
	}
	cleanSpec := CaseSpec{
		Name:         "04_clean_nil_guarded",
		Kind:         "clean",
		ExpectedBugs: nil,
	}

	r1 := GradeFindings(buggySpec, []agent.Finding{{
		File:     "handler.go",
		Line:     10,
		Category: "nil_pointer",
	}}, 1500, 1200)
	if r1.TruePositives != 1 || r1.FalsePositives != 0 || r1.FalseNegatives != 0 {
		t.Fatalf("unexpected buggy grade: %+v", r1)
	}

	r2 := GradeFindings(cleanSpec, []agent.Finding{{
		File:     "handler.go",
		Line:     10,
		Category: "nil_pointer",
	}}, 800, 500)
	if r2.FalsePositives != 1 || r2.TruePositives != 0 {
		t.Fatalf("unexpected clean grade: %+v", r2)
	}

	summary := Summarize("Baseline", []CaseResult{r1, r2})
	if summary.Recall != 1.0 {
		t.Fatalf("expected recall 1.0, got %v", summary.Recall)
	}
	if summary.Precision != 0.5 {
		t.Fatalf("expected precision 0.5, got %v", summary.Precision)
	}
	if summary.FalsePositiveRate != 1.0 {
		t.Fatalf("expected clean-PR FPR 1.0, got %v", summary.FalsePositiveRate)
	}

	md := FormatMarkdown([]Summary{summary})
	if !strings.Contains(md, "# VeriPR Evaluation Report") ||
		!strings.Contains(md, "01_nil_pointer") ||
		!strings.Contains(md, "### Reported Findings: Baseline") ||
		!strings.Contains(md, "`[TP]` `handler.go:10`") ||
		!strings.Contains(md, "`[FP]` `handler.go:10`") {
		t.Fatalf("unexpected markdown output:\n%s", md)
	}
}
