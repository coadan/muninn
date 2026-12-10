package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSessionStoreReusesUnchangedSourcesAndMatchesDirectAnalysis(t *testing.T) {
	sessionsDir := t.TempDir()
	repositoryRoot := filepath.Join(t.TempDir(), "repository")
	sessionPath := writeCodexSessionFixture(t, sessionsDir, "indexed", []any{
		map[string]any{
			"timestamp": "2026-07-23T08:00:00Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type": "token_count",
				"info": map[string]any{"total_token_usage": map[string]any{
					"input_tokens": 60, "cached_input_tokens": 40,
					"output_tokens": 5, "total_tokens": 65,
				}},
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:00Z",
			"type":      "session_meta",
			"payload":   map[string]any{"cwd": repositoryRoot},
		},
		// A turn another agent started: the index must keep its trigger
		// for the time ledger to match direct analysis.
		map[string]any{
			"timestamp": "2026-07-24T08:00:00.500Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type":             "task_started",
				"turn_attribution": map[string]any{"initiating_agent_path": "/root/worker"},
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:01Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"call_id":   "search",
				"name":      "exec_command",
				"arguments": `{"cmd":"rg -n target src"}`,
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:02Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "search",
				"output":  "exit code: 1",
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:02.500Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"call_id":   "skill",
				"name":      "exec_command",
				"arguments": `{"cmd":"sed -n '1,200p' .codex/skills/browser-qa/SKILL.md"}`,
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:02.750Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "skill",
				"output":  "exit code: 0",
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:03Z",
			"type":      "event_msg",
			"payload": map[string]any{
				"type": "token_count",
				"info": map[string]any{"total_token_usage": map[string]any{
					"input_tokens": 80, "cached_input_tokens": 50,
					"output_tokens": 10, "total_tokens": 90,
				}},
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:03.500Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "custom_tool_call",
				"call_id": "edit",
				"name":    "apply_patch",
				"input":   "*** Begin Patch\n*** Update File: src/example.go\n@@\n-old\n+new\n*** End Patch\n",
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:04Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"call_id":   "delivery",
				"name":      "exec_command",
				"arguments": `{"cmd":"git push origin feature"}`,
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:05Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "delivery",
				"output":  "exit code: 0",
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:06Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"call_id":   "downstream-test",
				"name":      "exec_command",
				"arguments": `{"cmd":"go test ./..."}`,
			},
		},
		map[string]any{
			"timestamp": "2026-07-24T08:00:07Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "downstream-test",
				"output":  "exit code: 1",
			},
		},
	})

	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	discovery, err := discoverJSONLSessions("Codex", []string{sessionsDir})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.refresh(ctx, "codex", discovery, repositoryRoot, codexSessionProvider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	if first.FilesIndexed != 1 || first.FilesReused != 0 {
		t.Fatalf("unexpected first refresh: %#v", first)
	}
	second, err := store.refresh(ctx, "codex", discovery, repositoryRoot, codexSessionProvider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatalf("second refresh: %v", err)
	}
	if second.FilesIndexed != 0 || second.FilesReused != 1 {
		t.Fatalf("unchanged source was not reused: %#v", second)
	}

	generatedAt := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	since := generatedAt.Add(-24 * time.Hour)
	metadata := map[string]normalizedSessionMetadata{
		filepath.Clean(sessionPath): {
			Model:           "gpt-5.6-sol",
			ReasoningEffort: "xhigh",
			AgentKind:       "root",
			LineageKey:      "privacy-safe-lineage",
		},
	}
	indexed, err := store.analyze(ctx, "codex", []string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, second, metadata)
	if err != nil {
		t.Fatalf("indexed analysis: %v", err)
	}
	direct, err := analyzeCodexSessionsFilteredWithMetadata(
		[]string{sessionsDir},
		repositoryRoot,
		since,
		generatedAt,
		"",
		ownershipCatalog{},
		metadata,
	)
	if err != nil {
		t.Fatalf("direct analysis: %v", err)
	}
	indexedJSON, _ := json.Marshal(indexed.Summary)
	directJSON, _ := json.Marshal(direct.Summary)
	if string(indexedJSON) != string(directJSON) {
		t.Fatalf("indexed and direct summaries differ:\nindexed=%s\ndirect=%s", indexedJSON, directJSON)
	}
	indexedOutcomesJSON, _ := json.Marshal(indexed.Outcomes)
	directOutcomesJSON, _ := json.Marshal(direct.Outcomes)
	if string(indexedOutcomesJSON) != string(directOutcomesJSON) {
		t.Fatalf("indexed and direct outcomes differ:\nindexed=%s\ndirect=%s", indexedOutcomesJSON, directOutcomesJSON)
	}
	indexedProfilesJSON, _ := json.Marshal(indexed.Profiles)
	directProfilesJSON, _ := json.Marshal(direct.Profiles)
	if string(indexedProfilesJSON) != string(directProfilesJSON) {
		t.Fatalf("indexed and direct profiles differ:\nindexed=%s\ndirect=%s", indexedProfilesJSON, directProfilesJSON)
	}
	// Codex reports no provider cost or format drift, so neither appears.
	for _, report := range []codexSessionInsightsReport{indexed, direct} {
		for _, detailed := range []bool{true, false} {
			raw, _ := json.Marshal(analysisJSONPayload(report, detailed))
			if strings.Contains(string(raw), "providerCost") || strings.Contains(string(raw), "providerFormatDrift") {
				t.Fatalf("Codex report (detailed=%v) reports provider telemetry: %s", detailed, raw)
			}
		}
	}
	if got := indexed.Summary.DownstreamQuality; got.Deliveries != 1 ||
		got.DeliveriesWithFailure != 1 || got.FailureRuns != 1 {
		t.Fatalf("indexed downstream quality mismatch: %#v", got)
	}
	if got := indexed.Summary.Tokens; got.InputTokens != 20 ||
		got.CachedInputTokens != 10 ||
		got.UncachedInputTokens != 10 ||
		got.OutputTokens != 5 ||
		got.TotalTokens != 25 {
		t.Fatalf("indexed window token delta mismatch: %#v", got)
	}
	if got := indexed.Summary.SkillLoads["browser-qa"]; got.Loads != 1 || got.Tasks != 1 {
		t.Fatalf("indexed skill loads mismatch: %#v", got)
	}
}

func TestSessionStoreIsolatesRepositoryDerivedState(t *testing.T) {
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	root := t.TempDir()
	repositoryA := filepath.Join(root, "a")
	repositoryB := filepath.Join(root, "b")
	sessionPath := filepath.Join(root, "session.fake")
	if err := os.WriteFile(sessionPath, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	invocationA := []ownedCommandInvocation{{Executable: "runner", Args: []string{"a", "--json"}}}
	invocationB := []ownedCommandInvocation{{Executable: "runner", Args: []string{"b", "--json"}}}
	session := normalizedSession{
		CWD: repositoryA,
		Events: []normalizedSessionEvent{
			{
				Sequence: 1, OccurredAt: startedAt, Kind: sessionEventToolCall,
				ToolName: "exec_command", WorkingDirectories: []string{repositoryA},
				CommandCandidates: invocationA,
			},
			{
				Sequence: 2, OccurredAt: startedAt.Add(time.Second),
				CallOccurredAt: startedAt, Kind: sessionEventToolOutput,
				ToolName: "exec_command", WorkingDirectories: []string{repositoryA},
				CommandCandidates: invocationA,
			},
			{
				Sequence: 3, OccurredAt: startedAt.Add(2 * time.Second),
				Kind: sessionEventToolCall, ToolName: "exec_command",
				WorkingDirectories: []string{repositoryB}, CommandCandidates: invocationB,
			},
			{
				Sequence: 4, OccurredAt: startedAt.Add(3 * time.Second),
				CallOccurredAt: startedAt.Add(2 * time.Second), Kind: sessionEventToolOutput,
				ToolName: "exec_command", WorkingDirectories: []string{repositoryB},
				CommandCandidates: invocationB,
			},
		},
	}
	normalizer := sessionProviderAdapter{
		name: "fake",
		normalize: func(path string) (normalizedSession, error) {
			if path != sessionPath {
				t.Fatalf("normalize path=%q", path)
			}
			copySession := session
			copySession.Events = append([]normalizedSessionEvent(nil), session.Events...)
			return copySession, nil
		},
	}
	discovery := sessionDiscovery{Dirs: []string{root}, Files: []string{sessionPath}}
	ownershipA := newOwnershipCatalog([]ownedToolConfig{{
		ID: "tool-a", Executables: []string{"runner"},
		Operations: []ownedOperationConfig{{ID: "check", Args: []string{"a"}}},
	}})
	ownershipB := newOwnershipCatalog([]ownedToolConfig{{
		ID: "tool-b", Executables: []string{"runner"},
		Operations: []ownedOperationConfig{{ID: "check", Args: []string{"b"}}},
	}})
	ctx := context.Background()
	for _, scope := range []struct {
		root      string
		ownership ownershipCatalog
	}{
		{repositoryA, ownershipA},
		{repositoryB, ownershipB},
	} {
		stats, err := store.refresh(ctx, "fake", discovery, scope.root, normalizer, scope.ownership, false)
		if err != nil {
			t.Fatalf("refresh %s: %v", scope.root, err)
		}
		if stats.FilesIndexed != 1 {
			t.Fatalf("refresh %s stats=%#v", scope.root, stats)
		}
	}
	repositoryC := filepath.Join(root, "c")
	for attempt := 0; attempt < 2; attempt++ {
		stats, err := store.refresh(
			ctx,
			"fake",
			discovery,
			repositoryC,
			normalizer,
			ownershipCatalog{},
			false,
		)
		if err != nil {
			t.Fatalf("refresh unrelated scope: %v", err)
		}
		if attempt == 0 && (stats.FilesIndexed != 0 || stats.FilesReused != 0) {
			t.Fatalf("initial unrelated refresh=%#v", stats)
		}
		if attempt == 1 && stats.FilesReused != 1 {
			t.Fatalf("unrelated source was not negatively cached: %#v", stats)
		}
	}
	ownershipAChanged := newOwnershipCatalog([]ownedToolConfig{{
		ID: "tool-a-v2", Executables: []string{"runner"},
		Operations: []ownedOperationConfig{{ID: "check", Args: []string{"a"}}},
	}})
	changedStats, err := store.refresh(
		ctx,
		"fake",
		discovery,
		repositoryA,
		normalizer,
		ownershipAChanged,
		false,
	)
	if err != nil {
		t.Fatalf("refresh changed ownership config: %v", err)
	}
	if changedStats.FilesIndexed != 1 || changedStats.FilesReused != 0 {
		t.Fatalf("changed ownership config reused stale state: %#v", changedStats)
	}

	var sources int
	if err := store.db.QueryRow(
		`SELECT COUNT(*) FROM sources WHERE provider = 'fake'`,
	).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if sources != 4 {
		t.Fatalf("derived source views=%d want repository, negative, and config scopes", sources)
	}
	for _, want := range []struct {
		root      string
		ownership ownershipCatalog
		operation string
	}{
		{repositoryA, ownershipA, "tool-a/check"},
		{repositoryB, ownershipB, "tool-b/check"},
		{repositoryA, ownershipAChanged, "tool-a-v2/check"},
	} {
		report, err := store.analyze(
			ctx,
			"fake",
			[]string{root},
			want.root,
			startedAt.Add(-time.Minute),
			startedAt.Add(time.Hour),
			"",
			want.ownership,
			sessionRefreshStats{},
		)
		if err != nil {
			t.Fatalf("analyze %s: %v", want.root, err)
		}
		if report.Summary.Sessions != 1 || report.Summary.ToolCalls != 1 ||
			report.Summary.OwnedOperations[want.operation].Calls != 1 ||
			len(report.Summary.OwnedOperations) != 1 {
			t.Fatalf("scope %s report=%#v", want.root, report.Summary)
		}
		if got := report.Summary.OwnedFlags[want.operation+"/json"]; got.Count != 1 || got.Sessions != 1 {
			t.Fatalf("scope %s owned flag=%#v", want.root, got)
		}
		if got := report.Summary.OwnedFlagEligibleCalls[want.operation]; got.Count != 1 || got.Sessions != 1 {
			t.Fatalf("scope %s owned flag calls=%#v", want.root, got)
		}
	}
}

func TestSessionStorePreservesScopeAcrossAnalysisBoundary(t *testing.T) {
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	root := t.TempDir()
	repositoryRoot := filepath.Join(root, "repository")
	otherRoot := filepath.Join(root, "other")
	sessionPath := filepath.Join(root, "session.fake")
	if err := os.WriteFile(sessionPath, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC)
	session := normalizedSession{
		CWD: repositoryRoot,
		Events: []normalizedSessionEvent{
			{
				Sequence:         1,
				OccurredAt:       since.Add(-time.Minute),
				Kind:             sessionEventToolCall,
				ToolName:         "apply_patch",
				TargetCandidates: []string{filepath.Join(otherRoot, "file.go")},
			},
			{
				Sequence:   2,
				OccurredAt: since.Add(time.Minute),
				Kind:       sessionEventToolCall,
				ToolName:   "read_file",
			},
		},
	}
	normalizer := sessionProviderAdapter{
		name: "fake",
		normalize: func(string) (normalizedSession, error) {
			return session, nil
		},
	}
	discovery := sessionDiscovery{Dirs: []string{root}, Files: []string{sessionPath}}
	ctx := context.Background()
	stats, err := store.refresh(
		ctx,
		"fake",
		discovery,
		repositoryRoot,
		normalizer,
		ownershipCatalog{},
		false,
	)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	report, err := store.analyze(
		ctx,
		"fake",
		[]string{root},
		repositoryRoot,
		since,
		since.Add(time.Hour),
		"",
		ownershipCatalog{},
		stats,
	)
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if report.Summary.ToolCalls != 0 {
		t.Fatalf("indexed out-of-scope tool calls=%d want 0", report.Summary.ToolCalls)
	}
}

func TestSessionStorePrunesSourcesMissingFromCompleteDiscovery(t *testing.T) {
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	root := t.TempDir()
	sessionPath := filepath.Join(root, "session.fake")
	if err := os.WriteFile(sessionPath, []byte("session"), 0o600); err != nil {
		t.Fatal(err)
	}
	normalizer := sessionProviderAdapter{
		name: "fake",
		normalize: func(string) (normalizedSession, error) {
			return normalizedSession{
				CWD: root,
				Events: []normalizedSessionEvent{{
					Sequence:   1,
					OccurredAt: time.Date(2026, 7, 29, 12, 0, 0, 0, time.UTC),
					Kind:       sessionEventToolCall,
					ToolName:   "exec_command",
				}},
			}, nil
		},
	}
	ctx := context.Background()
	initial := sessionDiscovery{Dirs: []string{root}, Files: []string{sessionPath}}
	stats, err := store.refresh(ctx, "fake", initial, root, normalizer, ownershipCatalog{}, false)
	if err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	if stats.FilesIndexed != 1 {
		t.Fatalf("initial refresh stats=%#v", stats)
	}
	if err := os.Remove(sessionPath); err != nil {
		t.Fatal(err)
	}

	incomplete := sessionDiscovery{Dirs: []string{root}, FilesUnreadable: 1}
	stats, err = store.refresh(ctx, "fake", incomplete, root, normalizer, ownershipCatalog{}, false)
	if err != nil {
		t.Fatalf("incomplete refresh: %v", err)
	}
	if stats.FilesPruned != 0 {
		t.Fatalf("incomplete discovery pruned sources: %#v", stats)
	}
	var sources int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sources`).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if sources != 1 {
		t.Fatalf("incomplete discovery retained %d sources, want 1", sources)
	}

	complete := sessionDiscovery{Dirs: []string{root}}
	stats, err = store.refresh(ctx, "fake", complete, root, normalizer, ownershipCatalog{}, false)
	if err != nil {
		t.Fatalf("complete refresh: %v", err)
	}
	if stats.FilesPruned != 1 {
		t.Fatalf("complete discovery pruning stats=%#v", stats)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sources`).Scan(&sources); err != nil {
		t.Fatal(err)
	}
	if sources != 0 {
		t.Fatalf("complete discovery retained %d stale sources", sources)
	}
}

// A turn opener after the last pre-window completion must not hide that
// completion from the index: direct analysis skips openers when it decides
// whether the first window task is left-censored.
func TestSessionStoreIgnoresTurnOpenersWhenRestoringEpisodeCensoring(t *testing.T) {
	sessionsDir := t.TempDir()
	repositoryRoot := filepath.Join(t.TempDir(), "repository")
	usage := func(total int) map[string]any {
		return map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": map[string]any{
			"input_tokens": total, "cached_input_tokens": 0, "output_tokens": 0, "total_tokens": total,
		}}}
	}
	writeCodexSessionFixture(t, sessionsDir, "censoring", []any{
		map[string]any{"timestamp": "2026-07-23T08:00:00Z", "type": "session_meta", "payload": map[string]any{"cwd": repositoryRoot}},
		map[string]any{"timestamp": "2026-07-23T08:00:01Z", "type": "event_msg", "payload": usage(10)},
		map[string]any{"timestamp": "2026-07-23T08:00:02Z", "type": "event_msg", "payload": map[string]any{"type": "task_complete"}},
		map[string]any{"timestamp": "2026-07-23T08:00:03Z", "type": "event_msg", "payload": map[string]any{"type": "task_started"}},
		map[string]any{"timestamp": "2026-07-24T08:00:00Z", "type": "event_msg", "payload": usage(30)},
		map[string]any{"timestamp": "2026-07-24T08:00:05Z", "type": "event_msg", "payload": map[string]any{"type": "task_complete"}},
	})
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	discovery, err := discoverJSONLSessions("Codex", []string{sessionsDir})
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := store.refresh(ctx, "codex", discovery, repositoryRoot, codexSessionProvider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatal(err)
	}
	generatedAt := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	since := generatedAt.Add(-24 * time.Hour)
	indexed, err := store.analyze(ctx, "codex", []string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, refresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := analyzeCodexSessionsFilteredWithMetadata([]string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if direct.Outcomes.FullyObservedCompleted != 1 || direct.Outcomes.LeftCensoredCompleted != 0 {
		t.Fatalf("direct outcomes=%#v", direct.Outcomes)
	}
	indexedJSON, _ := json.Marshal(indexed.Outcomes)
	directJSON, _ := json.Marshal(direct.Outcomes)
	if string(indexedJSON) != string(directJSON) {
		t.Fatalf("indexed and direct outcomes differ:\nindexed=%s\ndirect=%s", indexedJSON, directJSON)
	}
}

// A call still running when the window ends is tool time up to the span's
// end, in both analysis paths, although its result lies after the window.
//
//	0 turn   10 call   20 token   40 token = window end   60 result
func TestTimeLedgerCountsACallRunningAtTheWindowEndInBothAnalysisPaths(t *testing.T) {
	sessionsDir := t.TempDir()
	repositoryRoot := filepath.Join(t.TempDir(), "repository")
	usage := func(total int) map[string]any {
		return map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": map[string]any{
			"input_tokens": total, "cached_input_tokens": 0, "output_tokens": 0, "total_tokens": total,
		}}}
	}
	records := []any{
		map[string]any{"timestamp": "2026-07-24T11:59:20Z", "type": "session_meta", "payload": map[string]any{"cwd": repositoryRoot}},
		map[string]any{"timestamp": "2026-07-24T11:59:20Z", "type": "event_msg", "payload": map[string]any{"type": "task_started"}},
		map[string]any{"timestamp": "2026-07-24T11:59:30Z", "type": "response_item", "payload": map[string]any{
			"type": "function_call", "name": "exec_command", "call_id": "slow", "arguments": `{"cmd":"go test ./..."}`,
		}},
		map[string]any{"timestamp": "2026-07-24T11:59:40Z", "type": "event_msg", "payload": usage(10)},
		map[string]any{"timestamp": "2026-07-24T12:00:00Z", "type": "event_msg", "payload": usage(20)},
		map[string]any{"timestamp": "2026-07-24T12:00:20Z", "type": "response_item", "payload": map[string]any{
			"type": "function_call_output", "call_id": "slow", "output": "ok",
		}},
	}
	writeCodexSessionFixture(t, sessionsDir, "window-end", records)
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	discovery, err := discoverJSONLSessions("Codex", []string{sessionsDir})
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := store.refresh(ctx, "codex", discovery, repositoryRoot, codexSessionProvider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatal(err)
	}
	generatedAt := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	since := generatedAt.Add(-24 * time.Hour)
	indexed, err := store.analyze(ctx, "codex", []string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, refresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := analyzeCodexSessionsFilteredWithMetadata([]string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, ledger := range map[string]timeLedgerMetrics{"direct": direct.Summary.TimeLedger, "indexed": indexed.Summary.TimeLedger} {
		if ledger.SpanSeconds != 40 || ledger.ToolSeconds != 30 || ledger.ModelSeconds != 10 {
			t.Errorf("%s ledger: span=%d tool=%d model=%d", name, ledger.SpanSeconds, ledger.ToolSeconds, ledger.ModelSeconds)
		}
	}
	if direct.Summary.ToolCalls != indexed.Summary.ToolCalls {
		t.Errorf("tool calls differ: direct=%d indexed=%d", direct.Summary.ToolCalls, indexed.Summary.ToolCalls)
	}
}

// The index keeps the Unblocked mark: a background notification that keeps
// its launch as call time spans no tool time, in both analysis paths.
//
//	0 turn + launch A   1 A backgrounded   10 call B   20 A's notification   40 token
func TestSessionStoreKeepsBackgroundNotificationsOutOfToolTime(t *testing.T) {
	sessionsDir := t.TempDir()
	repositoryRoot := filepath.Join(t.TempDir(), "repository")
	writeCodexSessionFixture(t, sessionsDir, "notification", []any{
		map[string]any{"timestamp": "2026-07-24T11:00:00Z", "type": "session_meta", "payload": map[string]any{"cwd": repositoryRoot}},
	})
	at := func(seconds int) time.Time { return time.Date(2026, 7, 24, 11, 0, seconds, 0, time.UTC) }
	events := []normalizedSessionEvent{
		{OccurredAt: at(0), Kind: sessionEventTurnStart, TurnTrigger: turnTriggerPerson},
		{OccurredAt: at(0), Kind: sessionEventToolCall, ToolName: "exec_command"},
		{OccurredAt: at(1), Kind: sessionEventToolOutput, ToolName: "exec_command", CallOccurredAt: at(0), OperationContinues: true},
		{OccurredAt: at(10), Kind: sessionEventToolCall, ToolName: "exec_command"},
		{OccurredAt: at(20), Kind: sessionEventToolOutput, ToolName: "wait", CallOccurredAt: at(0), Unblocked: true},
		{OccurredAt: at(40), Kind: sessionEventToken, Tokens: normalizedTokenUsage{InputTokens: 10, TotalTokens: 10}},
	}
	for i := range events {
		events[i].Sequence = i + 1
	}
	provider := codexSessionProvider
	provider.normalize = func(string) (normalizedSession, error) {
		return normalizedSession{CWD: repositoryRoot, Events: events}, nil
	}
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	discovery, err := discoverJSONLSessions("Codex", []string{sessionsDir})
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := store.refresh(ctx, "codex", discovery, repositoryRoot, provider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatal(err)
	}
	generatedAt := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	since := generatedAt.Add(-24 * time.Hour)
	indexed, err := store.analyze(ctx, "codex", []string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, refresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := analyzeProviderSessions(provider, discovery, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// tool 0-1 (A until backgrounded); B has no result yet.
	for name, ledger := range map[string]timeLedgerMetrics{"direct": direct.Summary.TimeLedger, "indexed": indexed.Summary.TimeLedger} {
		if ledger.SpanSeconds != 40 || ledger.ToolSeconds != 1 || ledger.ModelSeconds != 39 {
			t.Errorf("%s ledger: span=%d tool=%d model=%d", name, ledger.SpanSeconds, ledger.ToolSeconds, ledger.ModelSeconds)
		}
	}
}

// Turn lifecycle state reaches the ledger the same way in both analysis
// paths: token usage alone resumes no turn, a completion just before the
// window means the window opens idle, and a later opener or tool call before
// the window means it opens mid-turn.
func TestTimeLedgerReadsTurnLifecycleTheSameInBothAnalysisPaths(t *testing.T) {
	usage := func(total int) map[string]any {
		return map[string]any{"type": "token_count", "info": map[string]any{"total_token_usage": map[string]any{
			"input_tokens": total, "cached_input_tokens": 0, "output_tokens": 0, "total_tokens": total,
		}}}
	}
	event := func(at string, payload map[string]any) map[string]any {
		return map[string]any{"timestamp": at, "type": "event_msg", "payload": payload}
	}
	started := map[string]any{"type": "task_started"}
	complete := map[string]any{"type": "task_complete"}
	t.Run("repeated token snapshot", func(t *testing.T) {
		// 0 usage   10 complete   11 same usage again   310 opener   320 complete
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				event("2026-07-24T11:00:00Z", usage(10)),
				event("2026-07-24T11:00:10Z", complete),
				event("2026-07-24T11:00:11Z", usage(10)),
				event("2026-07-24T11:05:10Z", started),
				event("2026-07-24T11:05:20Z", complete),
			}
		})
		if model != 20 || tool != 0 || waiting != 300 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
	t.Run("completion before the window", func(t *testing.T) {
		// [before the window: usage, complete]   0 compaction   100 opener   110 complete
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				event("2026-07-23T10:00:00Z", usage(10)),
				event("2026-07-23T10:00:10Z", complete),
				event("2026-07-24T11:00:00Z", map[string]any{"type": "context_compacted"}),
				event("2026-07-24T11:01:40Z", started),
				event("2026-07-24T11:01:50Z", complete),
			}
		})
		if model != 10 || tool != 0 || waiting != 100 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
	t.Run("token snapshot after the last completion before the window", func(t *testing.T) {
		// [before: usage, complete, same usage again]   0 compaction   100 opener   110 complete
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				event("2026-07-23T10:00:00Z", usage(10)),
				event("2026-07-23T10:00:10Z", complete),
				event("2026-07-23T10:00:11Z", usage(10)),
				event("2026-07-24T11:00:00Z", map[string]any{"type": "context_compacted"}),
				event("2026-07-24T11:01:40Z", started),
				event("2026-07-24T11:01:50Z", complete),
			}
		})
		if model != 10 || tool != 0 || waiting != 100 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
	t.Run("tool call after the last completion before the window", func(t *testing.T) {
		// [before: usage, complete, call, result]   0 compaction   20 complete
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				event("2026-07-23T10:00:00Z", usage(10)),
				event("2026-07-23T10:00:10Z", complete),
				map[string]any{"timestamp": "2026-07-23T10:00:20Z", "type": "response_item", "payload": map[string]any{
					"type": "function_call", "name": "exec_command", "call_id": "resume", "arguments": `{"cmd":"go test ./..."}`,
				}},
				map[string]any{"timestamp": "2026-07-23T10:00:30Z", "type": "response_item", "payload": map[string]any{
					"type": "function_call_output", "call_id": "resume", "output": "ok",
				}},
				event("2026-07-24T11:00:00Z", map[string]any{"type": "context_compacted"}),
				event("2026-07-24T11:00:20Z", complete),
			}
		})
		if model != 20 || tool != 0 || waiting != 0 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
	t.Run("older history replayed after in-window activity", func(t *testing.T) {
		// [before: call 1, complete 9]   20 compaction   [replayed: call 2]   40 opener   50 complete
		call := func(at, id string) map[string]any {
			return map[string]any{"timestamp": at, "type": "response_item", "payload": map[string]any{
				"type": "function_call", "name": "exec_command", "call_id": id, "arguments": `{"cmd":"go test ./..."}`,
			}}
		}
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				call("2026-07-23T11:59:51Z", "first"),
				event("2026-07-23T11:59:59Z", complete),
				event("2026-07-24T11:00:00Z", map[string]any{"type": "context_compacted"}),
				call("2026-07-23T11:59:52Z", "replayed"),
				event("2026-07-24T11:00:20Z", started),
				event("2026-07-24T11:00:30Z", complete),
			}
		})
		if model != 10 || tool != 0 || waiting != 20 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
	t.Run("opener after the last completion before the window", func(t *testing.T) {
		// [before: usage, complete, opener]   0 compaction   10 complete   100 opener   110 complete
		model, tool, waiting := timeLedgerInBothPaths(t, func(meta map[string]any) []any {
			return []any{meta,
				event("2026-07-23T10:00:00Z", usage(10)),
				event("2026-07-23T10:00:10Z", complete),
				event("2026-07-23T10:00:20Z", started),
				event("2026-07-24T11:00:00Z", map[string]any{"type": "context_compacted"}),
				event("2026-07-24T11:00:10Z", complete),
				event("2026-07-24T11:01:40Z", started),
				event("2026-07-24T11:01:50Z", complete),
			}
		})
		if model != 20 || tool != 0 || waiting != 90 {
			t.Fatalf("model=%d tool=%d waiting=%d", model, tool, waiting)
		}
	})
}

// timeLedgerInBothPaths analyzes one Codex fixture directly and through the
// index, for the 24 hours before 2026-07-24T12:00Z, fails when the two
// ledgers differ, and returns model, tool and total waiting seconds.
func timeLedgerInBothPaths(t *testing.T, records func(meta map[string]any) []any) (int64, int64, int64) {
	t.Helper()
	sessionsDir := t.TempDir()
	repositoryRoot := filepath.Join(t.TempDir(), "repository")
	meta := map[string]any{"timestamp": "2026-07-23T09:00:00Z", "type": "session_meta", "payload": map[string]any{"cwd": repositoryRoot}}
	writeCodexSessionFixture(t, sessionsDir, "lifecycle", records(meta))
	store, err := openSessionStore(filepath.Join(t.TempDir(), "muninn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	discovery, err := discoverJSONLSessions("Codex", []string{sessionsDir})
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := store.refresh(ctx, "codex", discovery, repositoryRoot, codexSessionProvider, ownershipCatalog{}, false)
	if err != nil {
		t.Fatal(err)
	}
	generatedAt := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	since := generatedAt.Add(-24 * time.Hour)
	indexed, err := store.analyze(ctx, "codex", []string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, refresh, nil)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := analyzeCodexSessionsFilteredWithMetadata([]string{sessionsDir}, repositoryRoot, since, generatedAt, "", ownershipCatalog{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	directJSON, _ := json.Marshal(direct.Summary.TimeLedger)
	indexedJSON, _ := json.Marshal(indexed.Summary.TimeLedger)
	if string(directJSON) != string(indexedJSON) {
		t.Fatalf("ledgers differ:\ndirect=%s\nindexed=%s", directJSON, indexedJSON)
	}
	ledger := direct.Summary.TimeLedger
	var waiting int64
	for _, seconds := range ledger.WaitingSeconds {
		waiting += seconds
	}
	return ledger.ModelSeconds, ledger.ToolSeconds, waiting
}
