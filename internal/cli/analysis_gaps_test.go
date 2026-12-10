package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestShellHeredocStrippingAndInlineRuntime(t *testing.T) {
	cmd := "python3 - <<'EOF'\nimport json\nfor x in [1, 2]:\n    print(x)\nEOF\n"
	family, shape, _, _ := shellCommandDetails([]string{cmd})
	if family != "inline runtime" || shape != "" {
		t.Fatalf("expected inline runtime without mixed shape, got family=%q shape=%q", family, shape)
	}
	invocations := commandInvocations(cmd)
	if len(invocations) != 1 || invocations[0].Executable != "python3" {
		t.Fatalf("expected single python3 invocation, got %+v", invocations)
	}
}

func TestClaudeWorktreesIgnoredInInstructionsAndAttributedAsTask(t *testing.T) {
	root := t.TempDir()
	rootAgents := filepath.Join(root, "AGENTS.md")
	wtAgents := filepath.Join(root, ".claude", "worktrees", "feat-x", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(wtAgents), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootAgents, []byte("# root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wtAgents, []byte("# worktree copy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	footprint := inspectRepositoryInstructions(root, "all")
	if footprint.RootFiles != 1 || footprint.ScopedFiles != 0 {
		t.Fatalf("expected .claude/worktrees AGENTS.md to be ignored, got root=%d scoped=%d",
			footprint.RootFiles, footprint.ScopedFiles)
	}
	if got := codexTaskName(root, filepath.Join(root, ".claude", "worktrees", "feat-x")); got != "feat-x" {
		t.Fatalf("expected task feat-x, got %q", got)
	}
	if got := repositoryTaskForTargetCandidates([]string{".claude/worktrees/feat-x/src/a.go"}, root, root); got != "feat-x" {
		t.Fatalf("expected target task feat-x, got %q", got)
	}
}

func TestNonCommandToolsExcludedFromProgressStalls(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	record := newCodexSessionRecord()
	for _, tool := range []string{"edit_file", "write_file", "update_focus", "update_steps", "ask_question"} {
		recordProgressWait(record, normalizedSessionEvent{
			ToolName:       tool,
			CallOccurredAt: now,
			OccurredAt:     now.Add(45 * time.Second),
			OutputBytes:    2,
		}, nil, ownershipCatalog{})
	}
	if len(record.ProgressStalls) != 0 {
		t.Fatalf("expected no progress stalls for non-command tools, got %+v", record.ProgressStalls)
	}
}

func TestAntigravitySystemTaskCompletionClosesContinuation(t *testing.T) {
	repoRoot := t.TempDir()
	appDir := t.TempDir()
	writeAntigravityTestSummariesDB(t, filepath.Join(appDir, "conversation_summaries.db"), []antigravityTestDBRow{{
		id:            "async-conv",
		workspaceURIs: `["file://` + filepath.ToSlash(repoRoot) + `"]`,
		status:        "CASCADE_RUN_STATUS_IDLE",
	}})
	logs := filepath.Join(appDir, "brain", "async-conv", ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	writeJSONLLines(t, filepath.Join(logs, "transcript_full.jsonl"), []map[string]any{
		{
			"step_index":        1,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      100,
			"cache_read_tokens": 0,
			"output_tokens":     20,
			"tool_calls": []map[string]any{
				{"name": "run_command", "args": map[string]any{"CommandLine": "go build ./..."}},
			},
		},
		{
			"step_index": 2,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "RUNNING",
			"created_at": base.Add(time.Second).Format(time.RFC3339),
			"content":    "Created At: " + base.Format(time.RFC3339) + "\nTool is running as a background task with task id: async-conv/task-9\n",
		},
		{
			"step_index": 3,
			"source":     "SYSTEM",
			"type":       "SYSTEM_MESSAGE",
			"status":     "DONE",
			"created_at": base.Add(5 * time.Second).Format(time.RFC3339),
			"content":    "<SYSTEM_MESSAGE>\n[Message] sender=async-conv/task-9 content=Task id \"async-conv/task-9\" finished with result:\nCommand exited with code 2.\nbuild failed: syntax error\n</SYSTEM_MESSAGE>",
		},
		{
			"step_index":        4,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(6 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      50,
			"cache_read_tokens": 100,
			"output_tokens":     10,
			"content":           "Done.",
		},
	})

	provider, err := resolveSessionSource("antigravity")
	if err != nil {
		t.Fatal(err)
	}
	discovery, err := provider.Discover(appDir, false)
	if err != nil {
		t.Fatal(err)
	}
	report, err := analyzeProviderSessions(
		provider,
		discovery,
		repoRoot,
		base.Add(-time.Minute),
		base.Add(time.Minute),
		"",
		ownershipCatalog{},
		provider.Metadata(discovery),
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Summary.AbandonedContinuations) != 0 {
		t.Fatalf("expected 0 abandoned continuations after SYSTEM_MESSAGE completion, got %+v", report.Summary.AbandonedContinuations)
	}
	// The agent was not blocked on the background build: only the launch
	// (0-1s) is tool time, and the rest of the 6s span is the model's.
	if ledger := report.Summary.TimeLedger; ledger.ToolSeconds != 1 || ledger.ModelSeconds != 5 || ledger.SpanSeconds != 6 {
		t.Fatalf("time ledger: span=%d tool=%d model=%d", ledger.SpanSeconds, ledger.ToolSeconds, ledger.ModelSeconds)
	}
	if report.Summary.FailureReasons["compile or build error"] != 1 {
		t.Fatalf("expected compile or build error failure from async task, got %+v", report.Summary.FailureReasons)
	}

	// A window that opens after the launch holds only the notification: the
	// failure belongs to the call's own window, not to this one.
	later, err := analyzeProviderSessions(
		provider,
		discovery,
		repoRoot,
		base.Add(2*time.Second),
		base.Add(time.Minute),
		"",
		ownershipCatalog{},
		provider.Metadata(discovery),
	)
	if err != nil {
		t.Fatal(err)
	}
	if later.Summary.FailureReasons["compile or build error"] != 0 {
		t.Fatalf("a pre-window launch counted its failure in a later window: %+v", later.Summary.FailureReasons)
	}
}
