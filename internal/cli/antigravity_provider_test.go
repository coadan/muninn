package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAntigravityDiscoveryPrefersFullTranscript(t *testing.T) {
	appDir := t.TempDir()
	fullConv := filepath.Join(appDir, "brain", "conv-full", ".system_generated", "logs")
	compactConv := filepath.Join(appDir, "brain", "conv-compact", ".system_generated", "logs")
	if err := os.MkdirAll(fullConv, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(compactConv, 0o755); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(fullConv, "transcript_full.jsonl")
	compactShadow := filepath.Join(fullConv, "transcript.jsonl")
	compactOnly := filepath.Join(compactConv, "transcript.jsonl")
	for _, path := range []string{fullPath, compactShadow, compactOnly} {
		if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Passing appDir (parent of brain/) resolves to brain/.
	discovery, err := discoverAntigravitySessionSource(appDir, false)
	if err != nil {
		t.Fatalf("discover from appDir: %v", err)
	}
	if len(discovery.Files) != 2 {
		t.Fatalf("expected 2 discovered files, got %d: %v", len(discovery.Files), discovery.Files)
	}
	if discovery.Files[0] != compactOnly || discovery.Files[1] != fullPath {
		t.Fatalf("unexpected discovered files: %v", discovery.Files)
	}
}

func TestAntigravityNormalizerAndAnalysisEndToEnd(t *testing.T) {
	repoRoot := t.TempDir()
	targetFile := filepath.Join(repoRoot, "internal", "app.go")
	skillFile := filepath.Join(repoRoot, ".agent", "skills", "triage", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(targetFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(skillFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetFile, []byte("package internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillFile, []byte("# Triage skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	appDir := t.TempDir()
	writeAntigravityTestSummariesDB(t, filepath.Join(appDir, "conversation_summaries.db"), []antigravityTestDBRow{
		{
			id:            "root-conv",
			workspaceURIs: `["file://` + filepath.ToSlash(repoRoot) + `"]`,
			status:        "CASCADE_RUN_STATUS_IDLE",
		},
		{
			id:            "child-conv",
			workspaceURIs: `["file://` + filepath.ToSlash(repoRoot) + `"]`,
			parentID:      "root-conv",
			nestingDepth:  1,
			status:        "CASCADE_RUN_STATUS_IDLE",
		},
	})

	rootLogs := filepath.Join(appDir, "brain", "root-conv", ".system_generated", "logs")
	childLogs := filepath.Join(appDir, "brain", "child-conv", ".system_generated", "logs")
	if err := os.MkdirAll(rootLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(childLogs, 0o755); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	rootSteps := []map[string]any{
		// Turn 1: parallel search + read_file (same ToolRound -> no cross-call transition between them)
		{
			"step_index":        1,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      1000,
			"cache_read_tokens": 0,
			"output_tokens":     200,
			"tool_calls": []map[string]any{
				{"name": "run_command", "args": map[string]any{"CommandLine": "rg TODO internal/"}},
				{"name": "read_file", "args": map[string]any{"Path": skillFile}},
			},
		},
		{
			"step_index": 2,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "DONE",
			"created_at": base.Add(2 * time.Second).Format(time.RFC3339),
			"content":    "Created At: " + base.Format(time.RFC3339) + "\nCompleted At: " + base.Add(2*time.Second).Format(time.RFC3339) + "\nCommand exited with code 1.\n",
		},
		{
			"step_index": 3,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "DONE",
			"created_at": base.Add(2 * time.Second).Format(time.RFC3339),
			"content":    "Created At: " + base.Format(time.RFC3339) + "\nCompleted At: " + base.Add(2*time.Second).Format(time.RFC3339) + "\nShowing lines 1-1 of 1\n1: # Triage skill\n",
		},
		// Turn 2: read_file on repo target (cross-call transition from previous turn's file reads)
		{
			"step_index":        4,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(5 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      500,
			"cache_read_tokens": 1000,
			"output_tokens":     100,
			"tool_calls": []map[string]any{
				{"name": "read_file", "args": map[string]any{"Path": targetFile}},
			},
		},
		{
			"step_index":       5,
			"source":           "MODEL",
			"type":             "GENERIC",
			"status":           "DONE",
			"created_at":       base.Add(6 * time.Second).Format(time.RFC3339),
			"truncated_fields": []string{"content"},
			"content":          "Created At: " + base.Add(5*time.Second).Format(time.RFC3339) + "\nCompleted At: " + base.Add(6*time.Second).Format(time.RFC3339) + "\npackage internal\n",
		},
		// Turn 3: edit_file error then retry + background run_command + manage_task poll
		{
			"step_index":        6,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(10 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      300,
			"cache_read_tokens": 1500,
			"output_tokens":     150,
			"tool_calls": []map[string]any{
				{"name": "edit_file", "args": map[string]any{"Path": targetFile, "Target": "missing", "Replacement": "x"}},
			},
		},
		{
			"step_index": 7,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "ERROR",
			"created_at": base.Add(11 * time.Second).Format(time.RFC3339),
			"error":      "target content not found in the file",
			"content":    "Created At: " + base.Add(10*time.Second).Format(time.RFC3339) + "\n",
		},
		// Compaction checkpoint
		{
			"step_index":        8,
			"source":            "SYSTEM",
			"type":              "CHECKPOINT",
			"status":            "DONE",
			"created_at":        base.Add(20 * time.Second).Format(time.RFC3339),
			"input_tokens":      200,
			"cache_read_tokens": 1800,
			"output_tokens":     50,
			"content":           "# Resuming from a compaction\n",
		},
		// Turn 4: background run_command + rapid poll with manage_task
		{
			"step_index":        9,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(25 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      100,
			"cache_read_tokens": 200,
			"output_tokens":     50,
			"tool_calls": []map[string]any{
				{"name": "run_command", "args": map[string]any{"CommandLine": "go test ./..."}},
			},
		},
		{
			"step_index": 10,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "RUNNING",
			"created_at": base.Add(26 * time.Second).Format(time.RFC3339),
			"content":    "Created At: " + base.Add(25*time.Second).Format(time.RFC3339) + "\nTool is running as a background task with task id: root-conv/task-1\n",
		},
		{
			"step_index":        11,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(28 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      100,
			"cache_read_tokens": 300,
			"output_tokens":     50,
			"tool_calls": []map[string]any{
				{"name": "manage_task", "args": map[string]any{"Action": "status", "TaskId": "root-conv/task-1"}},
			},
		},
		{
			"step_index": 12,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "RUNNING",
			"created_at": base.Add(29 * time.Second).Format(time.RFC3339),
			"content":    "Created At: " + base.Add(28*time.Second).Format(time.RFC3339) + "\nCompleted At: " + base.Add(29*time.Second).Format(time.RFC3339) + "\nStill running\n",
		},
		// Turn 5: completion response
		{
			"step_index":        13,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(35 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      100,
			"cache_read_tokens": 400,
			"output_tokens":     50,
			"content":           "All done.",
		},
	}

	childSteps := []map[string]any{
		{
			"step_index":        1,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        base.Add(15 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-high",
			"input_tokens":      400,
			"cache_read_tokens": 0,
			"output_tokens":     100,
			"content":           "Subagent finished.",
		},
	}

	writeJSONLLines(t, filepath.Join(rootLogs, "transcript_full.jsonl"), rootSteps)
	writeJSONLLines(t, filepath.Join(childLogs, "transcript_full.jsonl"), childSteps)

	provider, err := resolveSessionSource("antigravity")
	if err != nil {
		t.Fatalf("resolve antigravity provider: %v", err)
	}
	discovery, err := provider.Discover(appDir, false)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	metadata := provider.Metadata(discovery)
	report, err := analyzeProviderSessions(
		provider,
		discovery,
		repoRoot,
		base.Add(-time.Minute),
		base.Add(time.Minute),
		"",
		newOwnershipCatalog(nil),
		metadata,
	)
	if err != nil {
		t.Fatalf("analyzeProviderSessions: %v", err)
	}

	if report.Summary.Sessions != 2 {
		t.Fatalf("expected 2 matched sessions, got %d", report.Summary.Sessions)
	}
	if report.Summary.CompletedSessions != 2 {
		t.Fatalf("expected 2 completed sessions, got %d", report.Summary.CompletedSessions)
	}
	if report.Summary.Compactions != 1 {
		t.Fatalf("expected 1 compaction, got %d", report.Summary.Compactions)
	}
	// Root uncached: 1000+500+300+200+100+100+100 = 2300; child: 400 => 2700
	if report.Summary.Tokens.UncachedInputTokens != 2700 {
		t.Fatalf("expected 2700 uncached input tokens, got %d", report.Summary.Tokens.UncachedInputTokens)
	}
	// Root cached: 0+1000+1500+1800+200+300+400 = 5200; child: 0 => 5200
	if report.Summary.Tokens.CachedInputTokens != 5200 {
		t.Fatalf("expected 5200 cached input tokens, got %d", report.Summary.Tokens.CachedInputTokens)
	}
	// Root output: 200+100+150+50+50+50+50 = 650; child: 100 => 750
	if report.Summary.Tokens.OutputTokens != 750 {
		t.Fatalf("expected 750 output tokens, got %d", report.Summary.Tokens.OutputTokens)
	}
	if report.Summary.FailureReasons["search no match"] != 1 {
		t.Fatalf("expected search no match failure = 1, got %v", report.Summary.FailureReasons)
	}
	if report.Summary.FailureReasons["edit target mismatch"] != 1 {
		t.Fatalf("expected edit target mismatch failure = 1, got %v", report.Summary.FailureReasons)
	}
	if report.Summary.ReadTargets["internal/app.go"].Reads != 1 {
		t.Fatalf("expected read target internal/app.go = 1, got %v", report.Summary.ReadTargets)
	}
	if report.Summary.RapidPolls["manage_task"].Calls != 1 {
		t.Fatalf("expected rapid poll attributed to manage_task = 1, got %v", report.Summary.RapidPolls)
	}
	if report.Delegation.SubagentSessions != 1 {
		t.Fatalf("expected 1 subagent session, got %d", report.Delegation.SubagentSessions)
	}
	if report.Summary.SkillLoads["triage"].Loads != 1 {
		t.Fatalf("expected triage skill load = 1, got %v", report.Summary.SkillLoads)
	}
	if report.Summary.ToolMetricsByName["read_file"].TruncatedCalls != 1 {
		t.Fatalf("expected 1 truncated read_file call, got %v", report.Summary.ToolMetricsByName["read_file"])
	}
	// Verify SQLite index persists Model, ReasoningEffort, AgentKind, and LineageKey
	// without needing provider.Metadata() to re-open transcripts.
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatalf("openSessionStore: %v", err)
	}
	defer store.Close()
	ownership := newOwnershipCatalog(nil)
	stats, err := store.refresh(context.Background(), provider.Name(), discovery, repoRoot, provider, ownership, false)
	if err != nil {
		t.Fatalf("store.refresh: %v", err)
	}
	indexed, err := store.analyze(
		context.Background(),
		provider.Name(),
		discovery.Dirs,
		repoRoot,
		base.Add(-time.Minute),
		base.Add(time.Minute),
		"",
		ownership,
		stats,
		nil,
	)
	if err != nil {
		t.Fatalf("store.analyze: %v", err)
	}
	if indexed.Delegation.SubagentSessions != 1 {
		t.Fatalf("expected indexed subagent sessions = 1, got %d", indexed.Delegation.SubagentSessions)
	}
	if len(indexed.Profiles.Profiles) != 2 {
		t.Fatalf("expected 2 indexed profiles (root medium + subagent high), got %+v", indexed.Profiles.Profiles)
	}
	foundRootProfile := false
	for _, p := range indexed.Profiles.Profiles {
		if p.AgentKind == "root" && p.Model == "gemini-4-neon" && p.ReasoningEffort == "medium" {
			foundRootProfile = true
		}
	}
	if !foundRootProfile {
		t.Fatalf("expected root profile gemini-4-neon/medium from SQLite index, got %+v", indexed.Profiles.Profiles)
	}
}

type antigravityTestDBRow struct {
	id            string
	workspaceURIs string
	parentID      string
	nestingDepth  int
	status        string
	killed        bool
}

func writeAntigravityTestSummariesDB(t *testing.T, dbPath string, rows []antigravityTestDBRow) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE conversation_summaries (
		conversation_id TEXT PRIMARY KEY,
		workspace_uris TEXT NOT NULL DEFAULT '',
		parent_conversation_id TEXT NOT NULL DEFAULT '',
		nesting_depth INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT '',
		killed NUMERIC NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	for _, row := range rows {
		_, err := db.Exec(
			`INSERT INTO conversation_summaries (conversation_id, workspace_uris, parent_conversation_id, nesting_depth, status, killed) VALUES (?, ?, ?, ?, ?, ?)`,
			row.id, row.workspaceURIs, row.parentID, row.nestingDepth, row.status, row.killed,
		)
		if err != nil {
			t.Fatalf("insert row: %v", err)
		}
	}
}

func writeJSONLLines(t *testing.T, path string, items []map[string]any) {
	t.Helper()
	var lines []string
	for _, item := range items {
		encoded, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("marshal jsonl item: %v", err)
		}
		lines = append(lines, string(encoded))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write jsonl %s: %v", path, err)
	}
}
