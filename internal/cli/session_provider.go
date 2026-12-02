package cli

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const defaultSessionProvider = "codex"
const allSessionProviders = "all"

type sessionDiscovery struct {
	Dirs            []string
	Files           []string
	FilesUnreadable int
}

type sessionNormalizer interface {
	NormalizeSession(path string) (normalizedSession, error)
}

// sessionProvider is the complete provider-specific boundary. Analysis and
// storage consume only sessionDiscovery and normalizedSession values.
type sessionProvider interface {
	sessionNormalizer
	Name() string
	Discover(explicit string, includeArchived bool) (sessionDiscovery, error)
	Metadata(sessionDiscovery) map[string]normalizedSessionMetadata
	GuidanceArtifactSizes(workspaceRoot string, ids []string) map[string]int64
}

// sessionProviderAdapter keeps provider registration declarative. A new
// harness supplies discovery and normalization; metadata enrichment is
// optional.
type sessionProviderAdapter struct {
	name          string
	discover      func(string, bool) (sessionDiscovery, error)
	normalize     func(string) (normalizedSession, error)
	metadata      func(sessionDiscovery) map[string]normalizedSessionMetadata
	guidanceSizes func(string, []string) map[string]int64
}

func (provider sessionProviderAdapter) Name() string {
	return provider.name
}

func (provider sessionProviderAdapter) Discover(explicit string, includeArchived bool) (sessionDiscovery, error) {
	if provider.discover == nil {
		return sessionDiscovery{}, fmt.Errorf("session provider %q has no discovery adapter", provider.name)
	}
	return provider.discover(explicit, includeArchived)
}

func (provider sessionProviderAdapter) NormalizeSession(path string) (normalizedSession, error) {
	if provider.normalize == nil {
		return normalizedSession{}, fmt.Errorf("session provider %q has no normalization adapter", provider.name)
	}
	return provider.normalize(path)
}

func (provider sessionProviderAdapter) Metadata(discovery sessionDiscovery) map[string]normalizedSessionMetadata {
	if provider.metadata == nil {
		return nil
	}
	return provider.metadata(discovery)
}

func (provider sessionProviderAdapter) GuidanceArtifactSizes(
	workspaceRoot string,
	ids []string,
) map[string]int64 {
	if provider.guidanceSizes == nil {
		return nil
	}
	return provider.guidanceSizes(workspaceRoot, ids)
}

func (provider sessionProviderAdapter) validate(registryName string) error {
	if provider.name == "" {
		return fmt.Errorf("session provider %q has no stable name", registryName)
	}
	if provider.name != registryName {
		return fmt.Errorf("session provider registry key %q does not match adapter name %q", registryName, provider.name)
	}
	if provider.discover == nil || provider.normalize == nil {
		return fmt.Errorf("session provider %q must define discovery and normalization adapters", registryName)
	}
	return nil
}

var codexSessionProvider = sessionProviderAdapter{
	name:          "codex",
	discover:      discoverCodexSessionSource,
	normalize:     parseCodexNormalizedSession,
	metadata:      codexSessionMetadata,
	guidanceSizes: codexGuidanceArtifactSizes,
}

var antigravitySessionProvider = sessionProviderAdapter{
	name:          "antigravity",
	discover:      discoverAntigravitySessionSource,
	normalize:     parseAntigravityNormalizedSession,
	metadata:      antigravitySessionMetadata,
	guidanceSizes: antigravityGuidanceArtifactSizes,
}

var claudeSessionProvider = sessionProviderAdapter{
	name:          "claude",
	discover:      discoverClaudeSessionSource,
	normalize:     parseClaudeNormalizedSession,
	guidanceSizes: claudeGuidanceArtifactSizes,
}

var sessionProviders = map[string]sessionProviderAdapter{
	"antigravity": antigravitySessionProvider,
	"claude":      claudeSessionProvider,
	"codex":       codexSessionProvider,
}

func resolveSessionSource(name string) (sessionProvider, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = defaultSessionProvider
	}
	provider, ok := sessionProviders[name]
	if ok {
		if err := provider.validate(name); err != nil {
			return nil, err
		}
		return provider, nil
	}
	return nil, fmt.Errorf("unsupported session provider %q (available: %s)", name, strings.Join(availableSessionProviders(), ", "))
}

func sessionProviderFlagHelp() string {
	return fmt.Sprintf("session provider (available: %s, %s)", strings.Join(availableSessionProviders(), ", "), allSessionProviders)
}

type resolvedProviderSource struct {
	Provider  sessionProvider
	Discovery sessionDiscovery
	Metadata  map[string]normalizedSessionMetadata
}

func resolveSessionSources(name string) ([]sessionProvider, bool, error) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == allSessionProviders {
		names := availableSessionProviders()
		providers := make([]sessionProvider, 0, len(names))
		for _, providerName := range names {
			provider, err := resolveSessionSource(providerName)
			if err != nil {
				return nil, false, err
			}
			providers = append(providers, provider)
		}
		return providers, true, nil
	}
	provider, err := resolveSessionSource(name)
	if err != nil {
		return nil, false, err
	}
	return []sessionProvider{provider}, false, nil
}

func discoverProviderSources(
	providers []sessionProvider,
	explicitDir string,
	includeArchived bool,
	isAll bool,
) ([]resolvedProviderSource, error) {
	if isAll && strings.TrimSpace(explicitDir) != "" {
		return nil, fmt.Errorf("--sessions-dir cannot be combined with --provider %s", allSessionProviders)
	}
	sources := make([]resolvedProviderSource, 0, len(providers))
	var firstErr error
	for _, provider := range providers {
		discovery, err := provider.Discover(explicitDir, includeArchived)
		if err != nil {
			if !isAll {
				return nil, err
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		sources = append(sources, resolvedProviderSource{
			Provider:  provider,
			Discovery: discovery,
			Metadata:  provider.Metadata(discovery),
		})
	}
	if len(sources) == 0 {
		if firstErr != nil {
			return nil, fmt.Errorf("no local session providers available: %w", firstErr)
		}
		return nil, fmt.Errorf("no local session providers available")
	}
	return sources, nil
}

func analyzeMultiProviderSessions(
	reportProvider string,
	sources []resolvedProviderSource,
	workspaceRoot string,
	since, generatedAt time.Time,
	taskFilter string,
	ownership ownershipCatalog,
) (codexSessionInsightsReport, error) {
	var allDirs []string
	for _, src := range sources {
		allDirs = append(allDirs, src.Discovery.Dirs...)
	}
	report := newSessionInsightsReport(reportProvider, allDirs, workspaceRoot, since, generatedAt)
	taskMap := map[string]*codexTaskInsights{}
	for _, src := range sources {
		report.Summary.FilesScanned += len(src.Discovery.Files)
		report.Summary.FilesUnreadable += src.Discovery.FilesUnreadable
		for _, path := range src.Discovery.Files {
			session, err := src.Provider.NormalizeSession(path)
			if err != nil {
				report.Summary.FilesUnreadable++
				continue
			}
			session.Provider = src.Provider.Name()
			session.SourcePath = path
			enrichNormalizedSession(&session, src.Metadata)
			record, err := sessionRecordFromNormalized(session, workspaceRoot, since, generatedAt, ownership)
			if err != nil {
				report.Summary.FilesUnreadable++
				continue
			}
			if record.CWD == "" || record.StartedAt.IsZero() {
				continue
			}
			if taskFilter != "" && record.Task != taskFilter {
				continue
			}
			addCodexSessionToReport(&report, taskMap, record)
		}
	}
	finishSessionInsightsReport(&report, taskMap)
	return report, nil
}

type multiProviderGuidanceSizer struct {
	providers []sessionProvider
}

func (sizer multiProviderGuidanceSizer) Name() string { return allSessionProviders }
func (sizer multiProviderGuidanceSizer) Discover(string, bool) (sessionDiscovery, error) {
	return sessionDiscovery{}, nil
}
func (sizer multiProviderGuidanceSizer) NormalizeSession(string) (normalizedSession, error) {
	return normalizedSession{}, nil
}
func (sizer multiProviderGuidanceSizer) Metadata(sessionDiscovery) map[string]normalizedSessionMetadata {
	return nil
}
func (sizer multiProviderGuidanceSizer) GuidanceArtifactSizes(workspaceRoot string, ids []string) map[string]int64 {
	merged := map[string]int64{}
	for _, provider := range sizer.providers {
		for id, tokens := range provider.GuidanceArtifactSizes(workspaceRoot, ids) {
			if current, ok := merged[id]; !ok || tokens > current {
				merged[id] = tokens
			}
		}
	}
	return merged
}

func availableSessionProviders() []string {
	names := make([]string, 0, len(sessionProviders))
	for name := range sessionProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func analyzeProviderSessions(provider sessionProvider, discovery sessionDiscovery, workspaceRoot string, since, generatedAt time.Time, taskFilter string, ownership ownershipCatalog, metadata map[string]normalizedSessionMetadata) (codexSessionInsightsReport, error) {
	report := newSessionInsightsReport(provider.Name(), discovery.Dirs, workspaceRoot, since, generatedAt)
	report.Summary.FilesScanned = len(discovery.Files)
	report.Summary.FilesUnreadable = discovery.FilesUnreadable
	taskMap := map[string]*codexTaskInsights{}
	for _, path := range discovery.Files {
		session, err := provider.NormalizeSession(path)
		if err != nil {
			report.Summary.FilesUnreadable++
			continue
		}
		session.Provider = provider.Name()
		session.SourcePath = path
		enrichNormalizedSession(&session, metadata)
		record, err := sessionRecordFromNormalized(session, workspaceRoot, since, generatedAt, ownership)
		if err != nil {
			report.Summary.FilesUnreadable++
			continue
		}
		if record.CWD == "" || record.StartedAt.IsZero() {
			continue
		}
		if taskFilter != "" && record.Task != taskFilter {
			continue
		}
		addCodexSessionToReport(&report, taskMap, record)
	}
	finishSessionInsightsReport(&report, taskMap)
	return report, nil
}
