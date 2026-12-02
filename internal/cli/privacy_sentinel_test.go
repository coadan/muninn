package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrivacySentinelsNeverLeakAcrossProviders(t *testing.T) {
	const (
		sentinelPrompt    = "SENTINEL_USER_PROMPT_PROSE_DO_NOT_LEAK"
		sentinelSecret    = "SENTINEL_SECRET_TOKEN_XYZ_987654"
		sentinelRawArg    = "SENTINEL_RAW_COMMAND_ARG_VALUE"
		sentinelRawOutput = "SENTINEL_RAW_TOOL_OUTPUT_BODY_TEXT"
		sentinelSessionID = "SENTINEL_PROVIDER_SESSION_ID_12345"
	)

	repoRoot := t.TempDir()
	targetFile := filepath.Join(repoRoot, "src", "main.go")
	if err := os.MkdirAll(filepath.Dir(targetFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(targetFile, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ownership := newOwnershipCatalog([]ownedToolConfig{{
		ID:          "demo-cli",
		Executables: []string{"demo-cli"},
		Operations: []ownedOperationConfig{{
			ID:   "test",
			Args: []string{"test"},
			Kind: "verification-broad",
		}},
	}})
	cfg := defaultRepositoryConfig()
	cfg.OwnedTools = []ownedToolConfig{{
		ID:          "demo-cli",
		Executables: []string{"demo-cli"},
		Operations: []ownedOperationConfig{{
			ID:   "test",
			Args: []string{"test"},
			Kind: "verification-broad",
		}},
	}}

	// 1. Build a Codex fixture with all sentinels.
	codexDir := t.TempDir()
	codexFile := filepath.Join(codexDir, "rollout-"+sentinelSessionID+".jsonl")
	codexLines := []map[string]any{
		{
			"timestamp": now.Format(time.RFC3339),
			"type":      "session_meta",
			"payload": map[string]any{
				"id":  sentinelSessionID,
				"cwd": repoRoot,
			},
		},
		{
			"timestamp": now.Add(time.Second).Format(time.RFC3339),
			"type":      "event_msg",
			"payload": map[string]any{
				"type":    "user_message",
				"message": sentinelPrompt + " " + sentinelSecret,
			},
		},
		{
			"timestamp": now.Add(2 * time.Second).Format(time.RFC3339),
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"call_id":   "call-1",
				"name":      "exec_command",
				"arguments": `{"cmd":"demo-cli test --token=` + sentinelSecret + ` ` + sentinelRawArg + `"}`,
			},
		},
		{
			"timestamp": now.Add(3 * time.Second).Format(time.RFC3339),
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "call-1",
				"output":  "Exit code: 1\n" + sentinelRawOutput + " " + sentinelSecret + "\n",
			},
		},
		{
			"timestamp": now.Add(4 * time.Second).Format(time.RFC3339),
			"type":      "event_msg",
			"payload":   map[string]any{"type": "task_complete"},
		},
	}
	writeJSONLLines(t, codexFile, codexLines)

	// 2. Build an Antigravity fixture with all sentinels.
	agAppDir := t.TempDir()
	writeAntigravityTestSummariesDB(t, filepath.Join(agAppDir, "conversation_summaries.db"), []antigravityTestDBRow{{
		id:            sentinelSessionID,
		workspaceURIs: `["file://` + filepath.ToSlash(repoRoot) + `"]`,
		status:        "CASCADE_RUN_STATUS_IDLE",
	}})
	agLogs := filepath.Join(agAppDir, "brain", sentinelSessionID, ".system_generated", "logs")
	if err := os.MkdirAll(agLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	agLines := []map[string]any{
		{
			"step_index": 0,
			"source":     "USER_EXPLICIT",
			"type":       "USER_INPUT",
			"status":     "DONE",
			"created_at": now.Format(time.RFC3339),
			"content":    sentinelPrompt + " " + sentinelSecret,
		},
		{
			"step_index":        1,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        now.Add(2 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      500,
			"cache_read_tokens": 0,
			"output_tokens":     100,
			"tool_calls": []map[string]any{
				{
					"name": "run_command",
					"args": map[string]any{
						"CommandLine": "demo-cli test --token=" + sentinelSecret + " " + sentinelRawArg,
					},
				},
			},
		},
		{
			"step_index": 2,
			"source":     "MODEL",
			"type":       "GENERIC",
			"status":     "DONE",
			"created_at": now.Add(3 * time.Second).Format(time.RFC3339),
			"content":    "Created At: " + now.Add(2*time.Second).Format(time.RFC3339) + "\nCompleted At: " + now.Add(3*time.Second).Format(time.RFC3339) + "\nCommand exited with code 1.\n" + sentinelRawOutput + " " + sentinelSecret + "\n",
		},
		{
			"step_index":        3,
			"source":            "MODEL",
			"type":              "PLANNER_RESPONSE",
			"status":            "DONE",
			"created_at":        now.Add(4 * time.Second).Format(time.RFC3339),
			"model":             "gemini-4-neon-medium",
			"input_tokens":      200,
			"cache_read_tokens": 500,
			"output_tokens":     50,
			"content":           sentinelPrompt,
		},
	}
	writeJSONLLines(t, filepath.Join(agLogs, "transcript_full.jsonl"), agLines)

	reportSentinels := []string{
		sentinelPrompt,
		sentinelSecret,
		sentinelRawArg,
		sentinelRawOutput,
		sentinelSessionID,
		repoRoot,
	}
	dbContentSentinels := []string{
		sentinelPrompt,
		sentinelSecret,
		sentinelRawArg,
		sentinelRawOutput,
	}

	cases := []struct {
		provider string
		dir      string
	}{
		{provider: "codex", dir: codexDir},
		{provider: "antigravity", dir: agAppDir},
	}

	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			provider, err := resolveSessionSource(tc.provider)
			if err != nil {
				t.Fatalf("resolveSessionSource(%s): %v", tc.provider, err)
			}
			discovery, err := provider.Discover(tc.dir, false)
			if err != nil {
				t.Fatalf("Discover: %v", err)
			}
			meta := provider.Metadata(discovery)

			// Direct (--no-cache) analysis
			direct, err := analyzeProviderSessions(
				provider,
				discovery,
				repoRoot,
				now.Add(-time.Hour),
				now.Add(time.Hour),
				"",
				ownership,
				meta,
			)
			if err != nil {
				t.Fatalf("analyzeProviderSessions: %v", err)
			}
			direct.Findings = buildSessionFindings(direct, cfg)
			direct.Interventions = buildSessionInterventions(direct.Findings)

			for _, payload := range []struct {
				label string
				value any
			}{
				{"compact-json", analysisJSONPayload(direct, false)},
				{"full-json", analysisJSONPayload(direct, true)},
			} {
				raw, err := json.Marshal(payload.value)
				if err != nil {
					t.Fatalf("marshal %s: %v", payload.label, err)
				}
				assertNoSentinels(t, tc.provider+"/"+payload.label, string(raw), reportSentinels)
			}

			var textBuf bytes.Buffer
			if err := writeAnalysisTextReport(&textBuf, direct); err != nil {
				t.Fatalf("writeAnalysisTextReport: %v", err)
			}
			assertNoSentinels(t, tc.provider+"/text", textBuf.String(), reportSentinels)

			// SQLite-indexed analysis + raw DB scan + failure timeline
			dbPath := filepath.Join(t.TempDir(), "muninn.db")
			store, err := openSessionStore(dbPath)
			if err != nil {
				t.Fatalf("openSessionStore: %v", err)
			}
			stats, err := store.refresh(context.Background(), provider.Name(), discovery, repoRoot, provider, ownership, false)
			if err != nil {
				t.Fatalf("store.refresh: %v", err)
			}
			indexed, err := store.analyze(
				context.Background(),
				provider.Name(),
				discovery.Dirs,
				repoRoot,
				now.Add(-time.Hour),
				now.Add(time.Hour),
				"",
				ownership,
				stats,
				meta,
			)
			if err != nil {
				t.Fatalf("store.analyze: %v", err)
			}
			indexedJSON, err := json.Marshal(analysisJSONPayload(indexed, true))
			if err != nil {
				t.Fatalf("marshal indexed: %v", err)
			}
			assertNoSentinels(t, tc.provider+"/indexed-json", string(indexedJSON), reportSentinels)

			timeline, err := store.ownedOperationFailures(
				context.Background(),
				provider.Name(),
				repoRoot,
				ownership,
				now.Add(-time.Hour),
				"demo-cli/test",
				"",
				"",
				10,
				5,
			)
			if err != nil {
				t.Fatalf("ownedOperationFailures: %v", err)
			}
			if timeline.TotalDefinite != 1 {
				t.Fatalf("expected 1 definite failure for %s, got %d", tc.provider, timeline.TotalDefinite)
			}
			timelineJSON, err := json.Marshal(timeline)
			if err != nil {
				t.Fatalf("marshal timeline: %v", err)
			}
			assertNoSentinels(t, tc.provider+"/failures-json", string(timelineJSON), reportSentinels)

			if err := store.Close(); err != nil {
				t.Fatalf("store.Close: %v", err)
			}
			dbBytes, err := os.ReadFile(dbPath)
			if err != nil {
				t.Fatalf("read db bytes: %v", err)
			}
			assertNoSentinels(t, tc.provider+"/sqlite-db", string(dbBytes), dbContentSentinels)
		})
	}
}

func assertNoSentinels(t *testing.T, surface, haystack string, sentinels []string) {
	t.Helper()
	for _, sentinel := range sentinels {
		if strings.Contains(haystack, sentinel) {
			t.Fatalf("privacy leak in %s: found sentinel %q", surface, sentinel)
		}
	}
}
