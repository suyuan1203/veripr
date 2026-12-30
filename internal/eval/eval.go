package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/veripr/veripr/internal/agent"
	"github.com/veripr/veripr/internal/llm"
	"github.com/veripr/veripr/internal/sandbox"
)

// ExpectedBug defines a ground-truth defect in an evaluation case.
type ExpectedBug struct {
	File     string `json:"file"`
	Category string `json:"category"` // e.g. "nil_pointer", "data_race", "logic_bug"
	MinLine  int    `json:"min_line"`
	MaxLine  int    `json:"max_line"`
}

// CaseSpec is loaded from case.json inside each eval case directory.
type CaseSpec struct {
	Name         string        `json:"name"`
	Kind         string        `json:"kind"` // "buggy" or "clean"
	Description  string        `json:"description"`
	ExpectedBugs []ExpectedBug `json:"expected_bugs"`
}

// Case holds the loaded specification, diff text, and source repo directory.
type Case struct {
	Spec    CaseSpec
	Diff    string
	RepoDir string
}

// ReportedFinding records a single finding emitted by the evaluated system for auditability.
type ReportedFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Category string `json:"category"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence,omitempty"`
	Matched  bool   `json:"matched"`
}

// CaseResult captures the graded outcome for one case under one system (baseline or veripr).
type CaseResult struct {
	CaseName         string            `json:"case_name"`
	Kind             string            `json:"kind"`
	ExpectedCount    int               `json:"expected_count"`
	ReportedCount    int               `json:"reported_count"`
	TruePositives    int               `json:"true_positives"`
	FalsePositives   int               `json:"false_positives"`
	FalseNegatives   int               `json:"false_negatives"`
	DurationMs       int64             `json:"duration_ms"`
	TotalTokens      int               `json:"total_tokens"`
	ReportedFindings []ReportedFinding `json:"reported_findings,omitempty"`
	Error            string            `json:"error,omitempty"`
}

// Summary aggregates benchmark metrics across all cases for one system.
type Summary struct {
	System            string       `json:"system"`
	CasesRun          int          `json:"cases_run"`
	BuggyCases        int          `json:"buggy_cases"`
	CleanCases        int          `json:"clean_cases"`
	TruePositives     int          `json:"true_positives"`
	FalsePositives    int          `json:"false_positives"`
	FalseNegatives    int          `json:"false_negatives"`
	Recall            float64      `json:"recall"`
	Precision         float64      `json:"precision"`
	FalsePositiveRate float64      `json:"false_positive_rate"`
	AvgDurationMs     int64        `json:"avg_duration_ms"`
	TotalTokens       int          `json:"total_tokens"`
	Results           []CaseResult `json:"results"`
}

// LoadCases reads all case subdirectories under casesDir in sorted order.
func LoadCases(casesDir string) ([]Case, error) {
	entries, err := os.ReadDir(casesDir)
	if err != nil {
		return nil, fmt.Errorf("read cases dir: %w", err)
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	var cases []Case
	for _, name := range names {
		dir := filepath.Join(casesDir, name)
		specBytes, err := os.ReadFile(filepath.Join(dir, "case.json"))
		if err != nil {
			return nil, fmt.Errorf("read %s/case.json: %w", name, err)
		}
		var spec CaseSpec
		if err := json.Unmarshal(specBytes, &spec); err != nil {
			return nil, fmt.Errorf("parse %s/case.json: %w", name, err)
		}
		if spec.Name == "" {
			spec.Name = name
		}

		diffBytes, err := os.ReadFile(filepath.Join(dir, "pr.diff"))
		if err != nil {
			return nil, fmt.Errorf("read %s/pr.diff: %w", name, err)
		}

		cases = append(cases, Case{
			Spec:    spec,
			Diff:    string(diffBytes),
			RepoDir: filepath.Join(dir, "repo"),
		})
	}
	return cases, nil
}

const baselinePrompt = `You are a Go code reviewer. Review the given git diff and report real bugs only.
Return ONLY a JSON array matching this schema:
[
  {
    "file": "relative/path.go",
    "line": 10,
    "severity": "high|medium|low",
    "category": "nil_pointer|data_race|logic_bug|security",
    "reason": "Short explanation"
  }
]
Return [] if there are no bugs.`

// RunBaseline evaluates a single-shot prompt with only the diff (no tools, no sandbox).
func RunBaseline(ctx context.Context, client llm.Client, c Case) CaseResult {
	start := time.Now()
	resp, err := client.Chat(ctx, llm.ChatRequest{
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: baselinePrompt},
			{Role: llm.RoleUser, Content: "Review this diff:\n\n```diff\n" + c.Diff + "\n```"},
		},
	})
	dur := time.Since(start).Milliseconds()

	if err != nil {
		return CaseResult{
			CaseName:       c.Spec.Name,
			Kind:           c.Spec.Kind,
			ExpectedCount:  len(c.Spec.ExpectedBugs),
			FalseNegatives: len(c.Spec.ExpectedBugs),
			DurationMs:     dur,
			Error:          err.Error(),
		}
	}

	var findings []agent.Finding
	if err := json.Unmarshal([]byte(stripFences(resp.Message.Content)), &findings); err != nil {
		return CaseResult{
			CaseName:       c.Spec.Name,
			Kind:           c.Spec.Kind,
			ExpectedCount:  len(c.Spec.ExpectedBugs),
			FalseNegatives: len(c.Spec.ExpectedBugs),
			DurationMs:     dur,
			TotalTokens:    resp.Usage.TotalTokens,
			Error:          fmt.Sprintf("parse baseline JSON: %v", err),
		}
	}

	reported := make([]ReportedFinding, 0, len(findings))
	for _, f := range findings {
		reported = append(reported, ReportedFinding{
			File:     f.File,
			Line:     f.Line,
			Category: f.Category,
			Reason:   f.Reason,
		})
	}
	return GradeReported(c.Spec, reported, dur, resp.Usage.TotalTokens)
}

// RunVeriPR copies the case repo into a temporary directory and runs the full sandboxed VeriPR pipeline.
func RunVeriPR(
	ctx context.Context,
	client llm.Client,
	c Case,
	sandboxMode string,
	dockerImage string,
	maxTokens int,
) CaseResult {
	start := time.Now()
	tmpDir, err := os.MkdirTemp("", "veripr-eval-*")
	if err != nil {
		return CaseResult{CaseName: c.Spec.Name, Kind: c.Spec.Kind, Error: err.Error()}
	}
	defer os.RemoveAll(tmpDir)

	if err := copyDir(c.RepoDir, tmpDir); err != nil {
		return CaseResult{CaseName: c.Spec.Name, Kind: c.Spec.Kind, Error: fmt.Sprintf("copy repo: %v", err)}
	}

	var runner sandbox.Runner
	switch sandboxMode {
	case "docker":
		runner = sandbox.NewDockerRunner(tmpDir, dockerImage)
	default:
		runner = sandbox.NewLocalRunner(tmpDir)
	}

	ws, err := sandbox.NewWorkspace(tmpDir, runner)
	if err != nil {
		return CaseResult{CaseName: c.Spec.Name, Kind: c.Spec.Kind, Error: err.Error()}
	}

	pipeline := agent.NewPipeline(client, ws, agent.PipelineOptions{
		MaxTokensPerAgent: maxTokens,
	})

	report, err := pipeline.Run(ctx, c.Diff)
	dur := time.Since(start).Milliseconds()
	if err != nil {
		tokens := 0
		if report != nil {
			tokens = report.TotalTokens
		}
		return CaseResult{
			CaseName:       c.Spec.Name,
			Kind:           c.Spec.Kind,
			ExpectedCount:  len(c.Spec.ExpectedBugs),
			FalseNegatives: len(c.Spec.ExpectedBugs),
			DurationMs:     dur,
			TotalTokens:    tokens,
			Error:          err.Error(),
		}
	}

	reported := make([]ReportedFinding, 0, len(report.VerifiedFindings))
	for _, vf := range report.VerifiedFindings {
		reported = append(reported, ReportedFinding{
			File:     vf.File,
			Line:     vf.Line,
			Category: vf.Category,
			Reason:   vf.Reason,
			Evidence: vf.Evidence,
		})
	}
	return GradeReported(c.Spec, reported, dur, report.TotalTokens)
}

// GradeFindings scores plain agent.Finding slices against the ground-truth ExpectedBugs.
func GradeFindings(spec CaseSpec, reported []agent.Finding, durationMs int64, totalTokens int) CaseResult {
	items := make([]ReportedFinding, 0, len(reported))
	for _, f := range reported {
		items = append(items, ReportedFinding{
			File:     f.File,
			Line:     f.Line,
			Category: f.Category,
			Reason:   f.Reason,
		})
	}
	return GradeReported(spec, items, durationMs, totalTokens)
}

// GradeReported scores reported findings (including optional sandbox evidence) against ExpectedBugs.
func GradeReported(spec CaseSpec, reported []ReportedFinding, durationMs int64, totalTokens int) CaseResult {
	matchedExpected := make([]bool, len(spec.ExpectedBugs))
	graded := make([]ReportedFinding, len(reported))
	tp := 0
	fp := 0

	for idx, f := range reported {
		matched := false
		for i, exp := range spec.ExpectedBugs {
			if matchedExpected[i] {
				continue
			}
			if findingMatches(f, exp) {
				matchedExpected[i] = true
				matched = true
				tp++
				break
			}
		}
		if !matched {
			fp++
		}
		f.Matched = matched
		graded[idx] = f
	}

	fn := len(spec.ExpectedBugs) - tp
	return CaseResult{
		CaseName:         spec.Name,
		Kind:             spec.Kind,
		ExpectedCount:    len(spec.ExpectedBugs),
		ReportedCount:    len(reported),
		TruePositives:    tp,
		FalsePositives:   fp,
		FalseNegatives:   fn,
		DurationMs:       durationMs,
		TotalTokens:      totalTokens,
		ReportedFindings: graded,
	}
}

func findingMatches(f ReportedFinding, exp ExpectedBug) bool {
	if filepath.Clean(f.File) != filepath.Clean(exp.File) {
		return false
	}
	if exp.MinLine > 0 && f.Line < exp.MinLine {
		return false
	}
	if exp.MaxLine > 0 && f.Line > exp.MaxLine {
		return false
	}
	if exp.Category != "" && !strings.EqualFold(f.Category, exp.Category) {
		return false
	}
	return true
}

// Summarize computes aggregate Recall, Precision, FPR, latency, and token metrics.
func Summarize(system string, results []CaseResult) Summary {
	s := Summary{
		System:   system,
		CasesRun: len(results),
		Results:  results,
	}

	var totalDur int64
	cleanWithFP := 0

	for _, r := range results {
		totalDur += r.DurationMs
		s.TotalTokens += r.TotalTokens
		s.TruePositives += r.TruePositives
		s.FalsePositives += r.FalsePositives
		s.FalseNegatives += r.FalseNegatives
		if r.Kind == "clean" {
			s.CleanCases++
			if r.FalsePositives > 0 {
				cleanWithFP++
			}
		} else {
			s.BuggyCases++
		}
	}

	if s.CasesRun > 0 {
		s.AvgDurationMs = totalDur / int64(s.CasesRun)
	}
	if denom := s.TruePositives + s.FalseNegatives; denom > 0 {
		s.Recall = float64(s.TruePositives) / float64(denom)
	}
	if denom := s.TruePositives + s.FalsePositives; denom > 0 {
		s.Precision = float64(s.TruePositives) / float64(denom)
	}
	if s.CleanCases > 0 {
		s.FalsePositiveRate = float64(cleanWithFP) / float64(s.CleanCases)
	}
	return s
}

// FormatMarkdown renders a README-ready benchmark comparison table.
func FormatMarkdown(summaries []Summary) string {
	var b strings.Builder
	b.WriteString("# VeriPR Evaluation Report\n\n")
	b.WriteString("## Summary Comparison\n\n")
	b.WriteString("| System | Cases | Recall (Bug Detection) | Precision | Clean-PR FPR | Avg Latency | Total Tokens |\n")
	b.WriteString("| :--- | :---: | :---: | :---: | :---: | :---: | :---: |\n")

	for _, s := range summaries {
		fmt.Fprintf(&b, "| **%s** | %d (%d buggy / %d clean) | %.1f%% (%d/%d) | %.1f%% | %.1f%% | %.2fs | %d |\n",
			s.System,
			s.CasesRun, s.BuggyCases, s.CleanCases,
			s.Recall*100, s.TruePositives, s.TruePositives+s.FalseNegatives,
			s.Precision*100,
			s.FalsePositiveRate*100,
			float64(s.AvgDurationMs)/1000.0,
			s.TotalTokens,
		)
	}

	for _, s := range summaries {
		fmt.Fprintf(&b, "\n## Per-Case Breakdown: %s\n\n", s.System)
		b.WriteString("| Case | Kind | Expected | Reported | TP | FP | FN | Latency | Tokens | Notes |\n")
		b.WriteString("| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |\n")
		for _, r := range s.Results {
			note := "ok"
			if r.Error != "" {
				note = "error: " + r.Error
			}
			fmt.Fprintf(&b, "| `%s` | %s | %d | %d | %d | %d | %d | %.2fs | %d | %s |\n",
				r.CaseName, r.Kind, r.ExpectedCount, r.ReportedCount,
				r.TruePositives, r.FalsePositives, r.FalseNegatives,
				float64(r.DurationMs)/1000.0, r.TotalTokens, note,
			)
		}

		fmt.Fprintf(&b, "\n### Reported Findings: %s\n\n", s.System)
		anyFinding := false
		for _, r := range s.Results {
			if len(r.ReportedFindings) == 0 {
				continue
			}
			anyFinding = true
			fmt.Fprintf(&b, "- **`%s`** (%s):\n", r.CaseName, r.Kind)
			for _, f := range r.ReportedFindings {
				tag := "FP"
				if f.Matched {
					tag = "TP"
				}
				fmt.Fprintf(&b, "  - `[%s]` `%s:%d` (`%s`): %s\n",
					tag, f.File, f.Line, f.Category, singleLine(f.Reason))
				if f.Evidence != "" {
					fmt.Fprintf(&b, "    - *Evidence*: %s\n", singleLine(f.Evidence))
				}
			}
		}
		if !anyFinding {
			b.WriteString("_No findings reported._\n")
		}
	}

	return b.String()
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func stripFences(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "```") {
		lines := strings.Split(trimmed, "\n")
		if len(lines) >= 2 {
			lines = lines[1:]
		}
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "```" {
			lines = lines[:len(lines)-1]
		}
		trimmed = strings.Join(lines, "\n")
	}
	return strings.TrimSpace(trimmed)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}
