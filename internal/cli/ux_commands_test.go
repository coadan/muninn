package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteAnalysisTextReportAndComparison(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	report := newSessionInsightsReport("antigravity", nil, t.TempDir(), now.Add(-24*time.Hour), now)
	report.Summary.FilesScanned = 10
	report.Summary.Sessions = 3
	report.Summary.CompletedSessions = 2
	report.Summary.IncompleteSessions = 1
	report.Summary.FreshTokens = 12345
	report.Summary.Tokens.TotalTokens = 50000
	report.Summary.ToolCalls = 42
	report.Summary.FailedToolCalls = 2
	report.Profiles.Available = true
	report.Profiles.Profiles = []modelEffortProfile{{
		AgentKind:       "root",
		Model:           "gemini-4-neon",
		ReasoningEffort: "medium",
		Sessions:        3,
		FreshTokens:     12345,
		ToolCalls:       42,
		FailedCalls:     2,
	}}
	report.Interventions = []sessionIntervention{{
		Priority:      "high",
		Confidence:    "high",
		Title:         "repeated test failures",
		PrimarySignal: "owned-operation/repo/test",
		Evidence:      "5 failures across 3 sessions",
		Action:        "Fix test setup",
	}}

	var buf bytes.Buffer
	if err := writeAnalysisTextReport(&buf, report); err != nil {
		t.Fatalf("writeAnalysisTextReport: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Muninn analysis (antigravity",
		"Sessions: 3 (2 completed, 1 incomplete)",
		"gemini-4-neon (medium)",
		"[HIGH/high] repeated test failures",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in text report:\n%s", want, out)
		}
	}

	var cmp bytes.Buffer
	if err := writeComparisonTextReport(&cmp, report, report); err != nil {
		t.Fatalf("writeComparisonTextReport: %v", err)
	}
	if !strings.Contains(cmp.String(), "Muninn comparison (antigravity") {
		t.Fatalf("unexpected comparison text:\n%s", cmp.String())
	}
}

func TestScaffoldRepositoryConfigAndDoctor(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Makefile"), []byte("help:\ncheck:\ntest:\nbuild:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := scaffoldRepositoryConfig(root)
	if err := validateOwnedToolConfig(cfg.OwnedTools); err != nil {
		t.Fatalf("scaffolded config invalid: %v", err)
	}
	if len(cfg.OwnedTools) != 2 {
		t.Fatalf("expected 2 owned tools (make + go), got %d", len(cfg.OwnedTools))
	}
	if len(cfg.ToolingPathPrefixes) != 1 || cfg.ToolingPathPrefixes[0] != "tools/" {
		t.Fatalf("unexpected toolingPathPrefixes: %v", cfg.ToolingPathPrefixes)
	}

	if err := cmdInit(root, []string{"--repo", root}); err != nil {
		t.Fatalf("cmdInit: %v", err)
	}
	// Second run without --force should refuse to overwrite.
	if err := cmdInit(root, []string{"--repo", root}); err == nil {
		t.Fatal("expected cmdInit without --force to fail when .muninn.json exists")
	}

	doctor := buildDoctorReport(root, "", filepath.Join(t.TempDir(), "missing.db"))
	if !doctor.Config.Present || !doctor.Config.Valid || doctor.Config.OwnedTools != 2 {
		t.Fatalf("unexpected doctor config status: %+v", doctor.Config)
	}
}
