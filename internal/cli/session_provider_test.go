package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSessionProviderRegistryOwnsPublicProviderList(t *testing.T) {
	original := sessionProviders
	sessionProviders = map[string]sessionProviderAdapter{
		"zeta": {
			name: "zeta", discover: emptySessionDiscovery,
			normalize: emptyNormalizedSession,
		},
		"alpha": {
			name: "alpha", discover: emptySessionDiscovery,
			normalize: emptyNormalizedSession,
		},
	}
	t.Cleanup(func() { sessionProviders = original })

	if got := availableSessionProviders(); !reflect.DeepEqual(got, []string{"alpha", "zeta"}) {
		t.Fatalf("available providers=%v", got)
	}
	if got := sessionProviderFlagHelp(); got != "session provider (available: alpha, zeta, all)" {
		t.Fatalf("provider help=%q", got)
	}
}

func emptySessionDiscovery(string, bool) (sessionDiscovery, error) {
	return sessionDiscovery{}, nil
}

func emptyNormalizedSession(string) (normalizedSession, error) {
	return normalizedSession{}, nil
}

func TestSessionProviderRegistryRejectsIncompleteOrMismatchedAdapters(t *testing.T) {
	original := sessionProviders
	t.Cleanup(func() { sessionProviders = original })

	sessionProviders = map[string]sessionProviderAdapter{
		"other": {name: "different"},
	}
	if _, err := resolveSessionSource("other"); err == nil {
		t.Fatal("mismatched provider registration unexpectedly accepted")
	}
	sessionProviders = map[string]sessionProviderAdapter{
		"other": {name: "other"},
	}
	if _, err := resolveSessionSource("other"); err == nil {
		t.Fatal("incomplete provider registration unexpectedly accepted")
	}
}

func TestSessionProviderContractSupportsAnotherFileFormat(t *testing.T) {
	repositoryRoot := t.TempDir()
	sessionDir := t.TempDir()
	sessionPath := filepath.Join(sessionDir, "session.fake-harness")
	if err := os.WriteFile(sessionPath, []byte("provider-owned format"), 0o600); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2026, 7, 29, 8, 0, 0, 0, time.UTC)
	discovery := sessionDiscovery{
		Dirs:  []string{sessionDir},
		Files: []string{sessionPath},
	}
	session := normalizedSession{
		CWD:       repositoryRoot,
		Model:     "fake-model",
		AgentKind: "root",
		Events: []normalizedSessionEvent{
			{Sequence: 1, OccurredAt: startedAt, Kind: sessionEventToolCall, ToolName: "shell", Family: "shell", ToolRound: 1},
			{Sequence: 2, OccurredAt: startedAt.Add(time.Second), Kind: sessionEventToolOutput, ToolName: "shell", Family: "shell", ToolRound: 1, OutputBytes: 12},
			{Sequence: 3, OccurredAt: startedAt.Add(2 * time.Second), Kind: sessionEventComplete},
		},
	}
	provider := sessionProviderAdapter{
		name: "fake-harness",
		discover: func(string, bool) (sessionDiscovery, error) {
			return discovery, nil
		},
		normalize: func(path string) (normalizedSession, error) {
			if path != sessionPath {
				t.Fatalf("unexpected session path %q", path)
			}
			return session, nil
		},
	}
	original := sessionProviders
	sessionProviders = map[string]sessionProviderAdapter{
		"fake-harness": provider,
	}
	t.Cleanup(func() { sessionProviders = original })
	source, err := resolveSessionSource("fake-harness")
	if err != nil {
		t.Fatal(err)
	}

	report, err := analyzeProviderSessions(
		source,
		discovery,
		repositoryRoot,
		startedAt.Add(-time.Hour),
		startedAt.Add(time.Hour),
		"",
		ownershipCatalog{},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if report.Provider != source.Name() || report.Summary.FilesScanned != 1 ||
		report.Summary.FilesUnreadable != 0 || report.Summary.Sessions != 1 {
		t.Fatalf("provider-neutral direct analysis mismatch: %#v", report.Summary)
	}

	store, err := openSessionStore(filepath.Join(t.TempDir(), "sessions.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stats, err := store.refresh(
		t.Context(),
		source.Name(),
		discovery,
		repositoryRoot,
		source,
		ownershipCatalog{},
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FilesIndexed != 1 || stats.FilesScanned != 1 {
		t.Fatalf("provider-neutral indexed ingestion mismatch: %#v", stats)
	}
}

func TestMultiProviderAllAggregationAndParallelRefresh(t *testing.T) {
	repositoryRoot := t.TempDir()
	dirA := t.TempDir()
	dirB := t.TempDir()
	fileA1 := filepath.Join(dirA, "a1.jsonl")
	fileA2 := filepath.Join(dirA, "a2.jsonl")
	fileB1 := filepath.Join(dirB, "b1.jsonl")
	for _, f := range []string{fileA1, fileA2, fileB1} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	startedAt := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	makeSession := func(provider, path, model string, tokens int64) normalizedSession {
		return normalizedSession{
			Provider:   provider,
			SourcePath: path,
			CWD:        repositoryRoot,
			Model:      model,
			AgentKind:  "root",
			Events: []normalizedSessionEvent{
				{
					Sequence:   1,
					OccurredAt: startedAt,
					Kind:       sessionEventToken,
					Tokens: normalizedTokenUsage{
						InputTokens:         tokens,
						UncachedInputTokens: tokens,
						TotalTokens:         tokens,
					},
				},
				{
					Sequence:   2,
					OccurredAt: startedAt.Add(time.Second),
					Kind:       sessionEventComplete,
				},
			},
		}
	}

	original := sessionProviders
	sessionProviders = map[string]sessionProviderAdapter{
		"alpha": {
			name: "alpha",
			discover: func(string, bool) (sessionDiscovery, error) {
				return sessionDiscovery{Dirs: []string{dirA}, Files: []string{fileA1, fileA2}}, nil
			},
			normalize: func(path string) (normalizedSession, error) {
				return makeSession("alpha", path, "model-alpha", 100), nil
			},
		},
		"beta": {
			name: "beta",
			discover: func(string, bool) (sessionDiscovery, error) {
				return sessionDiscovery{Dirs: []string{dirB}, Files: []string{fileB1}}, nil
			},
			normalize: func(path string) (normalizedSession, error) {
				return makeSession("beta", path, "model-beta", 250), nil
			},
		},
		"missing": {
			name: "missing",
			discover: func(string, bool) (sessionDiscovery, error) {
				return sessionDiscovery{}, os.ErrNotExist
			},
			normalize: func(string) (normalizedSession, error) {
				return normalizedSession{}, os.ErrNotExist
			},
		},
	}
	t.Cleanup(func() { sessionProviders = original })

	providers, isAll, err := resolveSessionSources("all")
	if err != nil || !isAll || len(providers) != 3 {
		t.Fatalf("resolveSessionSources(all) = (%d, %v, %v)", len(providers), isAll, err)
	}
	if _, err := discoverProviderSources(providers, "/explicit", false, true); err == nil {
		t.Fatal("expected --sessions-dir with --provider all to fail")
	}
	sources, err := discoverProviderSources(providers, "", false, true)
	if err != nil {
		t.Fatalf("discoverProviderSources: %v", err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected 2 available providers (skipping missing), got %d", len(sources))
	}

	direct, err := analyzeMultiProviderSessions(
		allSessionProviders,
		sources,
		repositoryRoot,
		startedAt.Add(-time.Hour),
		startedAt.Add(time.Hour),
		"",
		ownershipCatalog{},
	)
	if err != nil {
		t.Fatalf("analyzeMultiProviderSessions: %v", err)
	}
	if direct.Summary.Sessions != 3 || direct.Summary.Tokens.TotalTokens != 450 {
		t.Fatalf("unexpected direct multi-provider summary: %+v", direct.Summary)
	}

	store, err := openSessionStore(filepath.Join(t.TempDir(), "multi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var queries []indexedProviderQuery
	for _, src := range sources {
		stats, err := store.refresh(t.Context(), src.Provider.Name(), src.Discovery, repositoryRoot, src.Provider, ownershipCatalog{}, false)
		if err != nil {
			t.Fatalf("refresh %s: %v", src.Provider.Name(), err)
		}
		queries = append(queries, indexedProviderQuery{
			Provider:    src.Provider.Name(),
			SessionDirs: src.Discovery.Dirs,
			Stats:       stats,
			Metadata:    src.Metadata,
		})
	}
	indexed, err := store.analyzeProviders(
		t.Context(),
		allSessionProviders,
		queries,
		repositoryRoot,
		startedAt.Add(-time.Hour),
		startedAt.Add(time.Hour),
		"",
		ownershipCatalog{},
	)
	if err != nil {
		t.Fatalf("analyzeProviders: %v", err)
	}
	if indexed.Summary.Sessions != 3 || indexed.Summary.Tokens.TotalTokens != 450 || len(indexed.Profiles.Profiles) != 2 {
		t.Fatalf("unexpected indexed multi-provider report: sessions=%d tokens=%d profiles=%d",
			indexed.Summary.Sessions, indexed.Summary.Tokens.TotalTokens, len(indexed.Profiles.Profiles))
	}
}
