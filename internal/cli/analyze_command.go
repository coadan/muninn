package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func cmdAnalyze(root string, args []string) error {
	fs := flag.NewFlagSet("muninn analyze", flag.ContinueOnError)
	sinceRaw := fs.String("since", "7d", "lookback duration (for example 24h, 7d, or 2w)")
	sinceCommit := fs.String("since-commit", "", "analyze activity after a Git commit timestamp")
	providerName := fs.String("provider", defaultSessionProvider, sessionProviderFlagHelp())
	sessionsDir := fs.String("sessions-dir", "", "override the selected provider's default session directory")
	repoRoot := root
	fs.StringVar(&repoRoot, "repo", root, "only include session activity attributed to this repository")
	taskFilter := fs.String("task", "", "only include sessions attributed to this exact worktree/task ID")
	configPath := fs.String("config", "", "repository config path (default: <repo>/.muninn.json when present)")
	includeArchived := fs.Bool("include-archived", false, "also scan provider archives when supported")
	defaultStorePath, err := defaultSessionStorePath()
	if err != nil {
		return err
	}
	storePath := fs.String("db", defaultStorePath, "local privacy-safe SQLite index path")
	noCache := fs.Bool("no-cache", false, "scan provider files directly without the SQLite index")
	forceRefresh := fs.Bool("refresh", false, "re-index all discovered session files")
	compare := fs.String("compare", "", "comparison cohort: previous")
	detailsOutput := fs.Bool("details", false, "emit the full JSON report; with --operation, show all operation rows")
	format := fs.String("format", "json", "output format: json or text")
	focus := fs.String("focus", "", "filter findings: friction (broad), tooling, instructions, interface, structure, discovery, failures, loops, output, or quality")
	operation := fs.String("operation", "", "show configured operations for one locally owned tool or exact tool/operation ID")
	showUsage := setFlagSetUsage(
		fs,
		"muninn analyze [--repo <path>] [--since <duration>] [--task <task-id>] [--focus <area>] [--details] [--operation <tool-or-operation>] [--compare previous]",
		"Summarize token usage and tool-output attribution without exposing session content or command text.",
		[]string{
			"muninn analyze --repo .",
			"muninn analyze --repo . --since 24h",
			"muninn analyze --repo . --since 1d --compare previous",
			"muninn analyze --repo . --since 7d --compare previous",
			"muninn analyze --repo . --since-commit HEAD~3 --compare previous",
			"muninn analyze --repo . --since 24h --operation repository-cli",
			"muninn analyze --repo . --since 24h --operation repository-cli/test",
			"muninn analyze --repo . --since 24h --operation repository-cli --details",
			"muninn analyze --repo . --focus structure --details",
			"muninn analyze --repo . --task my-worktree",
			"muninn analyze --repo . --since 14d --include-archived",
		},
	)
	if flagHelpRequested(args) {
		showUsage()
		return flag.ErrHelp
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: muninn analyze [flags]")
	}
	sinceWasSet := false
	fs.Visit(func(visited *flag.Flag) {
		if visited.Name == "since" {
			sinceWasSet = true
		}
	})
	if strings.TrimSpace(*sinceCommit) != "" && sinceWasSet {
		return errors.New("--since and --since-commit are mutually exclusive")
	}
	comparison := strings.ToLower(strings.TrimSpace(*compare))
	if comparison != "" && comparison != "previous" {
		return errors.New("--compare must be \"previous\" when set")
	}
	if comparison == "previous" && strings.TrimSpace(*operation) != "" {
		return errors.New("--compare previous cannot be combined with --operation")
	}
	if *noCache && *forceRefresh {
		return errors.New("--no-cache cannot be combined with --refresh")
	}
	outputFormat := strings.ToLower(strings.TrimSpace(*format))
	if outputFormat != "json" && outputFormat != "text" {
		return fmt.Errorf("unsupported --format value %q (must be json or text)", *format)
	}
	if outputFormat == "text" && strings.TrimSpace(*operation) != "" {
		return errors.New("--format text cannot be combined with --operation")
	}
	outputSelection, err := resolveAnalyzeOutputSelection(
		*detailsOutput,
		*focus,
		*operation,
	)
	if err != nil {
		return err
	}
	providers, isAllProviders, err := resolveSessionSources(*providerName)
	if err != nil {
		return err
	}
	sources, err := discoverProviderSources(providers, *sessionsDir, *includeArchived, isAllProviders)
	if err != nil {
		return err
	}
	reportProviderName := sources[0].Provider.Name()
	var guidanceProvider sessionProvider = sources[0].Provider
	if isAllProviders {
		reportProviderName = allSessionProviders
		activeProviders := make([]sessionProvider, 0, len(sources))
		for _, src := range sources {
			activeProviders = append(activeProviders, src.Provider)
		}
		guidanceProvider = multiProviderGuidanceSizer{providers: activeProviders}
	}
	resolvedRepoRoot, err := filepath.Abs(strings.TrimSpace(repoRoot))
	if err != nil {
		return fmt.Errorf("resolve --repo: %w", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	since := time.Time{}
	windowKind := "lookback"
	lookbackSeconds := int64(0)
	if reference := strings.TrimSpace(*sinceCommit); reference != "" {
		windowKind = "since-commit"
		since, err = resolveSinceCommit(resolvedRepoRoot, reference)
		if err != nil {
			return err
		}
		lookbackSeconds = int64(now.Sub(since) / time.Second)
		if lookbackSeconds <= 0 {
			return errors.New("--since-commit must resolve before analysis time")
		}
	} else {
		lookback, err := parseCodexLookback(*sinceRaw)
		if err != nil {
			return fmt.Errorf("invalid --since value %q: %w", *sinceRaw, err)
		}
		since = now.Add(-lookback)
		lookbackSeconds = int64(lookback / time.Second)
	}
	config, err := loadRepositoryConfig(resolvedRepoRoot, *configPath)
	if err != nil {
		return err
	}
	ownership := newOwnershipCatalog(config.OwnedTools)
	stopHeartbeat := startAnalyzeHeartbeat(os.Stderr, 10*time.Second, 30*time.Second)
	defer stopHeartbeat()
	var store *sessionStore
	var analyzeWindow func(time.Time, time.Time) (codexSessionInsightsReport, error)
	if *noCache {
		analyzeWindow = func(windowSince, windowUntil time.Time) (codexSessionInsightsReport, error) {
			return analyzeMultiProviderSessions(
				reportProviderName,
				sources,
				resolvedRepoRoot,
				windowSince,
				windowUntil,
				strings.TrimSpace(*taskFilter),
				ownership,
			)
		}
	} else {
		store, err = openSessionStore(*storePath)
		if err != nil {
			return fmt.Errorf("%w (use --no-cache to bypass the index)", err)
		}
		defer store.Close()
		if *forceRefresh {
			fmt.Fprintf(os.Stderr, "Refreshing Muninn index for %s...\n", filepath.Base(resolvedRepoRoot))
		}
		queries := make([]indexedProviderQuery, 0, len(sources))
		var combinedStats sessionRefreshStats
		for _, src := range sources {
			stats, err := store.refresh(context.Background(), src.Provider.Name(), src.Discovery, resolvedRepoRoot, src.Provider, ownership, *forceRefresh)
			if err != nil {
				return err
			}
			combinedStats.FilesScanned += stats.FilesScanned
			combinedStats.FilesUnreadable += stats.FilesUnreadable
			combinedStats.FilesIndexed += stats.FilesIndexed
			combinedStats.FilesReused += stats.FilesReused
			combinedStats.FilesPruned += stats.FilesPruned
			queries = append(queries, indexedProviderQuery{
				Provider:    src.Provider.Name(),
				SessionDirs: src.Discovery.Dirs,
				Stats:       stats,
				Metadata:    src.Metadata,
			})
		}
		if *forceRefresh {
			fmt.Fprintln(os.Stderr, formatRefreshCompletion(combinedStats))
		}
		analyzeWindow = func(windowSince, windowUntil time.Time) (codexSessionInsightsReport, error) {
			return store.analyzeProviders(
				context.Background(),
				reportProviderName,
				queries,
				resolvedRepoRoot,
				windowSince,
				windowUntil,
				strings.TrimSpace(*taskFilter),
				ownership,
			)
		}
	}
	report, err := analyzeWindow(since, now)
	if err != nil {
		return err
	}
	refreshReportGuidanceSizes(&report, guidanceProvider, resolvedRepoRoot)
	report.Provider = reportProviderName
	report.AnalysisScope = sessionAnalysisScope{
		WindowKind:      windowKind,
		LookbackSeconds: lookbackSeconds,
		Task:            strings.TrimSpace(*taskFilter),
		IncludeArchived: *includeArchived,
		Focus:           normalizeTrendFocus(*focus),
	}
	report.Instructions = inspectRepositoryInstructions(resolvedRepoRoot, reportProviderName)
	report.WorkbenchReviews = inspectWorkbenchReviews(resolvedRepoRoot, since, now)
	report.Decretion = buildDecretionCandidates(report)
	report.Findings = buildSessionFindings(report, config)
	report.Findings, err = filterSessionFindings(report.Findings, *focus)
	if err != nil {
		return err
	}
	report.Interventions = buildSessionInterventions(report.Findings)
	var baseline *codexSessionInsightsReport
	if comparison == "previous" {
		previousSince, previousUntil, err := previousLookbackWindow(since, now, lookbackSeconds)
		if err != nil {
			return err
		}
		previous, err := analyzeWindow(previousSince, previousUntil)
		if err != nil {
			return err
		}
		refreshReportGuidanceSizes(&previous, guidanceProvider, resolvedRepoRoot)
		previous.Provider = reportProviderName
		previous.AnalysisScope = report.AnalysisScope
		instructionBoundary := previousUntil
		if windowKind == "since-commit" {
			instructionBoundary = instructionBoundary.Add(-time.Second)
		}
		if historical, ok := inspectRepositoryInstructionsAt(
			resolvedRepoRoot,
			reportProviderName,
			instructionBoundary,
		); ok {
			previous.Instructions = historical
		} else {
			previous.Instructions = report.Instructions
			previous.Instructions.comparisonResolved = false
		}
		previous.Decretion = buildDecretionCandidates(previous)
		previous.Findings = buildSessionFindings(previous, config)
		previous.Findings, err = filterSessionFindings(previous.Findings, *focus)
		if err != nil {
			return err
		}
		previous.Interventions = buildSessionInterventions(previous.Findings)
		baseline = &previous
	}
	stopHeartbeat()
	if toolID := strings.TrimSpace(*operation); toolID != "" {
		drilldown, err := buildOwnedOperationsDrilldown(report, config, toolID, outputSelection.OperationLimit)
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(drilldown)
	}
	if outputFormat == "text" {
		if baseline != nil {
			return writeComparisonTextReport(os.Stdout, *baseline, report)
		}
		return writeAnalysisTextReport(os.Stdout, report)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if baseline != nil {
		return encoder.Encode(comparisonJSONPayload(*baseline, report, *detailsOutput))
	}
	return encoder.Encode(analysisJSONPayload(report, *detailsOutput))
}

func startAnalyzeHeartbeat(output io.Writer, initialDelay, interval time.Duration) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		timer := time.NewTimer(initialDelay)
		defer timer.Stop()
		select {
		case <-done:
			return
		case <-timer.C:
		}

		fmt.Fprintln(output, "Muninn is still analyzing sessions; waiting for bounded results...")
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				fmt.Fprintln(output, "Muninn is still analyzing sessions; waiting for bounded results...")
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-stopped
		})
	}
}

type analyzeOutputSelection struct {
	OperationLimit int
}

func resolveAnalyzeOutputSelection(
	details bool,
	focus,
	operations string,
) (analyzeOutputSelection, error) {
	focus = strings.TrimSpace(focus)
	operations = strings.TrimSpace(operations)
	if operations != "" && focus != "" {
		return analyzeOutputSelection{}, errors.New("--operation cannot be combined with --focus")
	}

	selection := analyzeOutputSelection{
		OperationLimit: compactInterventionLimit,
	}
	if operations != "" && details {
		selection.OperationLimit = 0
	}
	return selection, nil
}

func formatRefreshCompletion(stats sessionRefreshStats) string {
	return fmt.Sprintf(
		"Refresh complete: %s scanned, %s indexed, %s reused, %s pruned, %s unreadable.",
		formatCodexCount(int64(stats.FilesScanned)),
		formatCodexCount(int64(stats.FilesIndexed)),
		formatCodexCount(int64(stats.FilesReused)),
		formatCodexCount(int64(stats.FilesPruned)),
		formatCodexCount(int64(stats.FilesUnreadable)),
	)
}

func resolveCodexSessionsDir(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		path, err := filepath.Abs(strings.TrimSpace(explicit))
		if err != nil {
			return "", err
		}
		if !dirExists(path) {
			return "", fmt.Errorf("Codex sessions directory does not exist: %s", path)
		}
		return path, nil
	}
	codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if codexHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		codexHome = filepath.Join(home, ".codex")
	}
	path := filepath.Join(codexHome, "sessions")
	if !dirExists(path) {
		return "", fmt.Errorf("Codex sessions directory does not exist: %s (use --sessions-dir)", path)
	}
	return path, nil
}

func parseCodexLookback(raw string) (time.Duration, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return 0, errors.New("duration cannot be empty")
	}
	multiplier := time.Duration(1)
	switch {
	case strings.HasSuffix(value, "d"):
		multiplier = 24 * time.Hour
		value = strings.TrimSuffix(value, "d")
	case strings.HasSuffix(value, "w"):
		multiplier = 7 * 24 * time.Hour
		value = strings.TrimSuffix(value, "w")
	default:
		duration, err := time.ParseDuration(value)
		if err != nil {
			return 0, err
		}
		if duration <= 0 {
			return 0, errors.New("duration must be positive")
		}
		return duration, nil
	}
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number <= 0 {
		return 0, errors.New("duration must be positive")
	}
	return time.Duration(number * float64(multiplier)), nil
}
