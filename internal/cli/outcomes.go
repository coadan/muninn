package cli

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A completion episode is the privacy-safe analytical proxy for one task. It
// starts after the previous completion marker and ends at the next marker.
type codexTaskEpisode struct {
	AgentKind         string
	Model             string
	ReasoningEffort   string
	StartedAt         time.Time
	EndedAt           time.Time
	Completed         bool
	LeftCensored      bool
	Tokens            normalizedTokenUsage
	ToolCalls         int
	FailedCalls       int
	Compactions       int
	ToolOutputBytes   int64
	Families          map[string]int
	OwnedOperations   map[string]int
	Targets           map[string]int
	TargetCohorts     map[string]int
	Phases            map[string]taskPhaseCost
	currentPhase      string
	lastObservedAt    time.Time
	delivered         bool
	reworkActive      bool
	editSinceDelivery bool
	sessionOrdinal    int
}

type taskPhaseCost struct {
	Tokens          normalizedTokenUsage
	ToolCalls       int
	FailedCalls     int
	Compactions     int
	ToolOutputBytes int64
	DurationSeconds int64
}

func (episode *codexTaskEpisode) observe(event normalizedSessionEvent, tokenIncrement normalizedTokenUsage, operations []string) {
	if episode.StartedAt.IsZero() || event.OccurredAt.Before(episode.StartedAt) {
		episode.StartedAt = event.OccurredAt
	}
	if episode.EndedAt.IsZero() || event.OccurredAt.After(episode.EndedAt) {
		episode.EndedAt = event.OccurredAt
	}
	episode.observePhase(event, tokenIncrement, operations)
	switch event.Kind {
	case sessionEventToken:
		addNormalizedTokenUsage(&episode.Tokens, tokenIncrement)
	case sessionEventToolCall:
		episode.ToolCalls++
		if event.Family != "" {
			if episode.Families == nil {
				episode.Families = map[string]int{}
			}
			episode.Families[event.Family]++
		}
		if len(operations) > 0 {
			if episode.OwnedOperations == nil {
				episode.OwnedOperations = map[string]int{}
			}
			for _, operation := range operations {
				episode.OwnedOperations[operation]++
			}
		}
		if len(event.Targets) > 0 {
			if episode.Targets == nil {
				episode.Targets = map[string]int{}
			}
			if episode.TargetCohorts == nil {
				episode.TargetCohorts = map[string]int{}
			}
			var sourceTargets []string
			for _, target := range event.Targets {
				if taskCostSourceTarget(target) {
					sourceTargets = append(sourceTargets, target)
					episode.Targets[target]++
				}
			}
			for cohort := range eventTargetCohorts(sourceTargets) {
				if cohort != "(unknown)" {
					episode.TargetCohorts[cohort]++
				}
			}
		}
	case sessionEventToolOutput:
		episode.ToolOutputBytes += event.OutputBytes
		if event.Failed {
			episode.FailedCalls++
		}
	case sessionEventCompaction:
		episode.Compactions++
	case sessionEventComplete:
		episode.Completed = true
	}
}

func (episode *codexTaskEpisode) observePhase(
	event normalizedSessionEvent,
	tokenIncrement normalizedTokenUsage,
	operations []string,
) {
	if episode.Phases == nil {
		episode.Phases = map[string]taskPhaseCost{}
	}
	if episode.currentPhase == "" {
		episode.currentPhase = "discovery"
	}
	if !episode.lastObservedAt.IsZero() && event.OccurredAt.After(episode.lastObservedAt) {
		metrics := episode.Phases[episode.currentPhase]
		metrics.DurationSeconds += int64(event.OccurredAt.Sub(episode.lastObservedAt).Seconds())
		episode.Phases[episode.currentPhase] = metrics
	}
	episode.lastObservedAt = event.OccurredAt

	phase := episode.currentPhase
	if event.Kind == sessionEventToolCall {
		phase = episode.phaseForToolCall(event, operations)
		episode.currentPhase = phase
	}
	if event.Kind == sessionEventToolOutput {
		phase = episode.phaseForToolOutput(event, operations)
	}
	if event.Kind == sessionEventDelivery {
		phase = "delivery"
	}
	metrics := episode.Phases[phase]
	switch event.Kind {
	case sessionEventToken:
		addNormalizedTokenUsage(&metrics.Tokens, tokenIncrement)
	case sessionEventToolCall:
		metrics.ToolCalls++
	case sessionEventToolOutput:
		metrics.ToolOutputBytes += event.OutputBytes
		if event.Failed && !event.OperationContinues {
			metrics.FailedCalls++
		}
		if event.Failed && !event.OperationContinues && episode.delivered &&
			!episode.editSinceDelivery &&
			len(downstreamCheckIDs(event, operations)) > 0 {
			episode.reworkActive = true
		}
	case sessionEventCompaction:
		metrics.Compactions++
	}
	if completedDelivery(event, operations) {
		episode.delivered = true
		episode.reworkActive = false
		episode.editSinceDelivery = false
	}
	episode.Phases[phase] = metrics
}

func (episode *codexTaskEpisode) phaseForToolCall(
	event normalizedSessionEvent,
	operations []string,
) string {
	if deliveryOperation(event, operations) {
		return "delivery"
	}
	if episode.delivered && revertOperation(event) {
		episode.reworkActive = true
	}
	if episode.delivered && reviewStart(event, operations) {
		episode.reworkActive = true
	}
	if episode.delivered && isEditTool(event.ToolName) && !episode.reworkActive {
		episode.editSinceDelivery = true
	}
	if episode.reworkActive {
		return "rework"
	}
	if delegationOperation(event) {
		return "delegation"
	}
	if isEditTool(event.ToolName) {
		return "editing"
	}
	if verificationOperation(event, operations) {
		return "verification"
	}
	if discoveryOperation(event, operations) {
		return "discovery"
	}
	return episode.currentPhase
}

func (episode codexTaskEpisode) phaseForToolOutput(
	event normalizedSessionEvent,
	operations []string,
) string {
	if deliveryOperation(event, operations) {
		return "delivery"
	}
	if episode.reworkActive || episode.delivered && revertOperation(event) {
		return "rework"
	}
	if delegationOperation(event) {
		return "delegation"
	}
	if verificationOperation(event, operations) {
		return "verification"
	}
	if discoveryOperation(event, operations) {
		return "discovery"
	}
	return episode.currentPhase
}

func verificationOperation(event normalizedSessionEvent, operations []string) bool {
	switch event.Family {
	case "tests", "build, lint, or install", "review":
		return true
	}
	if reviewOperation(event, operations) {
		return true
	}
	for _, operation := range operations {
		name := operation[strings.LastIndex(operation, "/")+1:]
		if name == "validate" || name == "ready" || name == "plan-check" {
			return true
		}
	}
	return false
}

func delegationOperation(event normalizedSessionEvent) bool {
	return delegationToolName(event.ToolName)
}

func discoveryOperation(event normalizedSessionEvent, operations []string) bool {
	switch event.Family {
	case "search", "file reads", "git inspect", "bounded task inspect":
		return true
	case "":
		// A dedicated (non-shell) search or read tool carries only its
		// transition family.
		if event.FirstFamily == "search" || event.FirstFamily == "file reads" ||
			event.LastFamily == "search" || event.LastFamily == "file reads" {
			return true
		}
	}
	for _, operation := range operations {
		name := operation[strings.LastIndex(operation, "/")+1:]
		if strings.HasPrefix(name, "inspect") || strings.HasPrefix(name, "status") {
			return true
		}
	}
	return false
}

type outcomeDistribution struct {
	Count int   `json:"count"`
	P50   int64 `json:"p50"`
	P75   int64 `json:"p75"`
	P90   int64 `json:"p90"`
	Max   int64 `json:"max"`
}

type completionEpisodeAnalysis struct {
	Completed                int                          `json:"completed"`
	FullyObservedCompleted   int                          `json:"fullyObservedCompleted"`
	LeftCensoredCompleted    int                          `json:"leftCensoredCompleted"`
	ToolUsingCompleted       int                          `json:"toolUsingCompleted"`
	ResponseOnlyCompleted    int                          `json:"responseOnlyCompleted"`
	Incomplete               int                          `json:"incomplete"`
	CachedInputTokens        outcomeDistribution          `json:"cachedInputTokens"`
	UncachedInputTokens      outcomeDistribution          `json:"uncachedInputTokens"`
	ModelOutputTokens        outcomeDistribution          `json:"modelOutputTokens"`
	FreshTokens              outcomeDistribution          `json:"freshTokens"`
	ToolCalls                outcomeDistribution          `json:"toolCalls"`
	VisibleOutputTokens      outcomeDistribution          `json:"visibleOutputTokens"`
	DurationSeconds          outcomeDistribution          `json:"durationSeconds"`
	FailedCalls              outcomeDistribution          `json:"failedCalls"`
	Compactions              outcomeDistribution          `json:"compactions"`
	TopDecileFreshTokenShare float64                      `json:"topDecileFreshTokenShare"`
	TailDrivers              taskCostTailDrivers          `json:"tailDrivers"`
	Phases                   map[string]taskPhaseAnalysis `json:"phases,omitempty"`
	TailPhases               []taskPhaseTailAssociation   `json:"tailPhases,omitempty"`
	FileHotspots             []fileHotspotMetrics         `json:"fileHotspots,omitempty"`
	PerformanceCohorts       []taskPerformanceCohort      `json:"performanceCohorts,omitempty"`
	OwnedOperationEffects    []ownedOperationEffect       `json:"ownedOperationEffects,omitempty"`
	QualityCohorts           []taskQualityCohort          `json:"qualityCohorts,omitempty"`
}

type taskPerformanceCohort struct {
	AgentKind       string              `json:"agentKind"`
	Model           string              `json:"model"`
	ReasoningEffort string              `json:"reasoningEffort"`
	TaskFamily      string              `json:"taskFamily"`
	CompletedTasks  int                 `json:"completedTasks"`
	FreshTokens     outcomeDistribution `json:"freshTokens"`
	ToolRoundtrips  outcomeDistribution `json:"toolRoundtrips"`
	DurationSeconds outcomeDistribution `json:"durationSeconds"`
}

type taskQualityCohort struct {
	AgentKind         string `json:"agentKind"`
	Model             string `json:"model"`
	ReasoningEffort   string `json:"reasoningEffort"`
	TaskFamily        string `json:"taskFamily"`
	Deliveries        int    `json:"deliveries"`
	ReviewFixes       int    `json:"reviewFixes"`
	DownstreamFailure int    `json:"downstreamFailures"`
	FollowUpEdits     int    `json:"followUpEdits"`
	Reverts           int    `json:"reverts"`
}

type fileHotspotMetrics struct {
	Target              string              `json:"target"`
	CompletedTasks      int                 `json:"completedTasks"`
	EditCalls           int                 `json:"editCalls"`
	TaskShare           float64             `json:"taskShare"`
	FreshTokens         outcomeDistribution `json:"freshTokens"`
	ToolRoundtrips      outcomeDistribution `json:"toolRoundtrips"`
	PostReviewEditCalls int                 `json:"postReviewEditCalls"`
	DownstreamFailures  int                 `json:"downstreamFailures"`
	FollowUpEdits       int                 `json:"followUpEdits"`
	Reverts             int                 `json:"reverts"`
	Classification      string              `json:"classification"`
	LastSeen            string              `json:"lastSeen,omitempty"`
}

type taskPhaseAnalysis struct {
	Episodes             int                 `json:"episodes"`
	Sessions             int                 `json:"sessions"`
	CompactionSessions   int                 `json:"compactionSessions"`
	TotalFreshTokens     int64               `json:"totalFreshTokens"`
	TotalToolCalls       int64               `json:"totalToolCalls"`
	TotalOutputTokens    int64               `json:"totalOutputTokens"`
	TotalDurationSeconds int64               `json:"totalDurationSeconds"`
	TotalCompactions     int64               `json:"totalCompactions"`
	FreshTokens          outcomeDistribution `json:"freshTokens"`
	ToolCalls            outcomeDistribution `json:"toolCalls"`
	VisibleOutputTokens  outcomeDistribution `json:"visibleOutputTokens"`
	DurationSeconds      outcomeDistribution `json:"durationSeconds"`
	FailedCalls          outcomeDistribution `json:"failedCalls"`
	Compactions          outcomeDistribution `json:"compactions"`
}

type taskPhaseTailAssociation struct {
	Phase               string  `json:"phase"`
	TailFreshTokens     int64   `json:"tailFreshTokens"`
	OrdinaryFreshTokens int64   `json:"ordinaryFreshTokens"`
	TailShare           float64 `json:"tailShare"`
	OrdinaryShare       float64 `json:"ordinaryShare"`
	ShareDelta          float64 `json:"shareDelta"`
}

type taskCostTailDrivers struct {
	TailEpisodes     int                  `json:"tailEpisodes"`
	OrdinaryEpisodes int                  `json:"ordinaryEpisodes"`
	Families         []taskCostTailDriver `json:"families,omitempty"`
	OwnedOperations  []taskCostTailDriver `json:"ownedOperations,omitempty"`
	Targets          []taskCostTailDriver `json:"targets,omitempty"`
	TargetCohorts    []taskCostTailDriver `json:"targetCohorts,omitempty"`
}

type taskCostTailDriver struct {
	Name             string  `json:"name"`
	TailEpisodes     int     `json:"tailEpisodes"`
	OrdinaryEpisodes int     `json:"ordinaryEpisodes"`
	TailCalls        int     `json:"tailCalls"`
	OrdinaryCalls    int     `json:"ordinaryCalls"`
	PrevalenceDelta  float64 `json:"prevalenceDelta"`
	PrevalenceLift   float64 `json:"prevalenceLift"`
}

func analyzeCompletionEpisodes(episodes []codexTaskEpisode) completionEpisodeAnalysis {
	analysis := completionEpisodeAnalysis{}
	var cachedInputTokens, uncachedInputTokens, modelOutputTokens []int64
	var freshTokens, toolCalls, outputTokens, durations, failures, compactions []int64
	var eligible []codexTaskEpisode
	for _, episode := range episodes {
		if !episode.Completed {
			analysis.Incomplete++
			continue
		}
		analysis.Completed++
		if episode.LeftCensored {
			analysis.LeftCensoredCompleted++
			continue
		}
		analysis.FullyObservedCompleted++
		if episode.ToolCalls == 0 {
			analysis.ResponseOnlyCompleted++
			continue
		}
		analysis.ToolUsingCompleted++
		eligible = append(eligible, episode)
		cachedInputTokens = append(cachedInputTokens, episode.Tokens.CachedInputTokens)
		uncachedInputTokens = append(uncachedInputTokens, episode.Tokens.UncachedInputTokens)
		modelOutputTokens = append(modelOutputTokens, episode.Tokens.OutputTokens)
		freshTokens = append(freshTokens, episode.Tokens.UncachedInputTokens+episode.Tokens.OutputTokens)
		toolCalls = append(toolCalls, int64(episode.ToolCalls))
		outputTokens = append(outputTokens, estimatedTokens(episode.ToolOutputBytes))
		durations = append(durations, taskEpisodeDuration(episode))
		failures = append(failures, int64(episode.FailedCalls))
		compactions = append(compactions, int64(episode.Compactions))
	}
	analysis.CachedInputTokens = summarizeOutcomeDistribution(cachedInputTokens)
	analysis.UncachedInputTokens = summarizeOutcomeDistribution(uncachedInputTokens)
	analysis.ModelOutputTokens = summarizeOutcomeDistribution(modelOutputTokens)
	analysis.FreshTokens = summarizeOutcomeDistribution(freshTokens)
	analysis.ToolCalls = summarizeOutcomeDistribution(toolCalls)
	analysis.VisibleOutputTokens = summarizeOutcomeDistribution(outputTokens)
	analysis.DurationSeconds = summarizeOutcomeDistribution(durations)
	analysis.FailedCalls = summarizeOutcomeDistribution(failures)
	analysis.Compactions = summarizeOutcomeDistribution(compactions)
	analysis.TopDecileFreshTokenShare = topOutcomeShare(freshTokens, 0.10)
	analysis.TailDrivers = analyzeTaskCostTailDrivers(eligible)
	analysis.Phases = analyzeTaskPhases(eligible)
	analysis.TailPhases = analyzeTaskPhaseTailAssociations(eligible)
	analysis.PerformanceCohorts = analyzeTaskPerformanceCohorts(eligible)
	analysis.OwnedOperationEffects = analyzeOwnedOperationEffects(eligible)
	return analysis
}

func analyzeTaskPerformanceCohorts(episodes []codexTaskEpisode) []taskPerformanceCohort {
	type observations struct {
		cohort     taskPerformanceCohort
		fresh      []int64
		roundtrips []int64
		durations  []int64
	}
	byKey := map[string]*observations{}
	for _, episode := range episodes {
		agentKind := nonemptyProfileLabel(episode.AgentKind, "(unknown)")
		model := nonemptyProfileLabel(episode.Model, "(unknown)")
		effort := nonemptyProfileLabel(episode.ReasoningEffort, "(unknown)")
		family := taskPerformanceFamily(episode)
		key := strings.Join([]string{agentKind, model, effort, family}, "\x00")
		current := byKey[key]
		if current == nil {
			current = &observations{cohort: taskPerformanceCohort{
				AgentKind:       agentKind,
				Model:           model,
				ReasoningEffort: effort,
				TaskFamily:      family,
			}}
			byKey[key] = current
		}
		current.fresh = append(current.fresh, episodeFreshTokens(episode))
		current.roundtrips = append(current.roundtrips, int64(episode.ToolCalls))
		current.durations = append(current.durations, taskEpisodeDuration(episode))
	}
	cohorts := make([]taskPerformanceCohort, 0, len(byKey))
	for _, current := range byKey {
		current.cohort.CompletedTasks = len(current.fresh)
		current.cohort.FreshTokens = summarizeOutcomeDistribution(current.fresh)
		current.cohort.ToolRoundtrips = summarizeOutcomeDistribution(current.roundtrips)
		current.cohort.DurationSeconds = summarizeOutcomeDistribution(current.durations)
		cohorts = append(cohorts, current.cohort)
	}
	sort.Slice(cohorts, func(i, j int) bool {
		if cohorts[i].CompletedTasks != cohorts[j].CompletedTasks {
			return cohorts[i].CompletedTasks > cohorts[j].CompletedTasks
		}
		return taskPerformanceCohortKey(cohorts[i]) < taskPerformanceCohortKey(cohorts[j])
	})
	return cohorts
}

func taskPerformanceFamily(episode codexTaskEpisode) string {
	if episode.Families["browser QA"] > 0 {
		return "browser-qa"
	}
	if family := dominantCountLabel(episode.TargetCohorts); family != "" {
		return family
	}
	if family := dominantCountLabel(episode.Families); family != "" {
		return "operation:" + family
	}
	return "(unknown)"
}

func dominantCountLabel(values map[string]int) string {
	best := ""
	bestCount := 0
	for label, count := range values {
		if count > bestCount || (count == bestCount && (best == "" || label < best)) {
			best = label
			bestCount = count
		}
	}
	return best
}

func taskPerformanceCohortKey(cohort taskPerformanceCohort) string {
	return strings.Join(
		[]string{cohort.AgentKind, cohort.Model, cohort.ReasoningEffort, cohort.TaskFamily},
		"\x00",
	)
}

func taskQualityCohortKey(cohort taskQualityCohort) string {
	return strings.Join(
		[]string{cohort.AgentKind, cohort.Model, cohort.ReasoningEffort, cohort.TaskFamily},
		"\x00",
	)
}

func analyzeTaskQualityCohorts(records []codexSessionRecord) []taskQualityCohort {
	byKey := map[string]taskQualityCohort{}
	for _, record := range records {
		agentKind := nonemptyProfileLabel(record.AgentKind, "(unknown)")
		model := nonemptyProfileLabel(record.Model, "(unknown)")
		effort := nonemptyProfileLabel(record.ReasoningEffort, "(unknown)")
		families := map[string]struct{}{}
		for family := range record.DeliveryRework.Cohorts {
			families[family] = struct{}{}
		}
		for family := range record.DownstreamQuality.Cohorts {
			families[family] = struct{}{}
		}
		for sourceFamily := range families {
			family := qualityTaskFamily(record, sourceFamily)
			cohort := taskQualityCohort{
				AgentKind:       agentKind,
				Model:           model,
				ReasoningEffort: effort,
				TaskFamily:      family,
			}
			key := taskQualityCohortKey(cohort)
			cohort = byKey[key]
			cohort.AgentKind = agentKind
			cohort.Model = model
			cohort.ReasoningEffort = effort
			cohort.TaskFamily = family
			rework := record.DeliveryRework.Cohorts[sourceFamily]
			quality := record.DownstreamQuality.Cohorts[sourceFamily]
			cohort.Deliveries += max(rework.Deliveries, quality.Deliveries)
			cohort.ReviewFixes += rework.DeliveriesWithRework
			cohort.DownstreamFailure += quality.DeliveriesWithFailure
			cohort.FollowUpEdits += quality.FollowUpEditCycles
			cohort.Reverts += quality.Reverts
			byKey[key] = cohort
		}
	}
	cohorts := make([]taskQualityCohort, 0, len(byKey))
	for _, cohort := range byKey {
		cohorts = append(cohorts, cohort)
	}
	sort.Slice(cohorts, func(i, j int) bool {
		if cohorts[i].Deliveries != cohorts[j].Deliveries {
			return cohorts[i].Deliveries > cohorts[j].Deliveries
		}
		return taskQualityCohortKey(cohorts[i]) < taskQualityCohortKey(cohorts[j])
	})
	return cohorts
}

func qualityTaskFamily(record codexSessionRecord, family string) string {
	if family != "tests/browser" {
		return family
	}
	for _, episode := range record.TaskEpisodes {
		if taskPerformanceFamily(episode) == "browser-qa" {
			return "browser-qa"
		}
	}
	return family
}

func analyzeFileHotspots(
	episodes []codexTaskEpisode,
	reworkTargets map[string]int,
	quality downstreamQualityMetrics,
) []fileHotspotMetrics {
	type observations struct {
		tasks      int
		editCalls  int
		fresh      []int64
		roundtrips []int64
		lastSeen   time.Time
	}
	eligibleTasks := 0
	byTarget := map[string]*observations{}
	for _, episode := range episodes {
		if !episode.Completed || episode.LeftCensored || episode.ToolCalls == 0 {
			continue
		}
		eligibleTasks++
		for target, calls := range episode.Targets {
			if calls <= 0 {
				continue
			}
			label := deliveryTargetLabel(target)
			current := byTarget[label]
			if current == nil {
				current = &observations{}
				byTarget[label] = current
			}
			current.tasks++
			current.editCalls += calls
			current.fresh = append(current.fresh, episodeFreshTokens(episode))
			current.roundtrips = append(current.roundtrips, int64(episode.ToolCalls))
			if episode.EndedAt.After(current.lastSeen) {
				current.lastSeen = episode.EndedAt
			}
		}
	}
	reworkByTarget := map[string]int{}
	for target, calls := range reworkTargets {
		reworkByTarget[deliveryTargetLabel(target)] += calls
	}
	failuresByTarget := normalizedTargetCounts(quality.FailureTargets)
	followUpsByTarget := normalizedTargetCounts(quality.FollowUpTargets)
	revertsByTarget := normalizedTargetCounts(quality.RevertTargets)
	var hotspots []fileHotspotMetrics
	for target, current := range byTarget {
		if current.tasks < 2 {
			continue
		}
		hotspots = append(hotspots, fileHotspotMetrics{
			Target:              target,
			CompletedTasks:      current.tasks,
			EditCalls:           current.editCalls,
			TaskShare:           ratio(float64(current.tasks), float64(eligibleTasks)),
			FreshTokens:         summarizeOutcomeDistribution(current.fresh),
			ToolRoundtrips:      summarizeOutcomeDistribution(current.roundtrips),
			PostReviewEditCalls: reworkByTarget[target],
			DownstreamFailures:  failuresByTarget[target],
			FollowUpEdits:       followUpsByTarget[target],
			Reverts:             revertsByTarget[target],
			LastSeen:            formatSessionFindingTime(current.lastSeen),
			Classification: hotspotClassification(
				current.tasks,
				reworkByTarget[target],
				failuresByTarget[target],
				followUpsByTarget[target],
				revertsByTarget[target],
				summarizeOutcomeDistribution(current.roundtrips),
			),
		})
	}
	sort.Slice(hotspots, func(i, j int) bool {
		if hotspots[i].CompletedTasks != hotspots[j].CompletedTasks {
			return hotspots[i].CompletedTasks > hotspots[j].CompletedTasks
		}
		leftRisk := hotspots[i].PostReviewEditCalls + hotspots[i].DownstreamFailures +
			hotspots[i].FollowUpEdits + hotspots[i].Reverts
		rightRisk := hotspots[j].PostReviewEditCalls + hotspots[j].DownstreamFailures +
			hotspots[j].FollowUpEdits + hotspots[j].Reverts
		if leftRisk != rightRisk {
			return leftRisk > rightRisk
		}
		if hotspots[i].PostReviewEditCalls != hotspots[j].PostReviewEditCalls {
			return hotspots[i].PostReviewEditCalls > hotspots[j].PostReviewEditCalls
		}
		if hotspots[i].EditCalls != hotspots[j].EditCalls {
			return hotspots[i].EditCalls > hotspots[j].EditCalls
		}
		return hotspots[i].Target < hotspots[j].Target
	})
	return hotspots
}

func normalizedTargetCounts(values map[string]int) map[string]int {
	result := map[string]int{}
	for target, count := range values {
		result[deliveryTargetLabel(target)] += count
	}
	return result
}

func hotspotClassification(tasks, reviewFixes, failures, followUps, reverts int, roundtrips outcomeDistribution) string {
	switch {
	case reviewFixes > 0 || followUps > 0:
		return "review/rework"
	case failures > 0 || reverts > 0:
		return "downstream-risk"
	case tasks >= 3 && roundtrips.P50 >= 50:
		return "expensive-owner"
	default:
		return "healthy-demand"
	}
}

func analyzeTaskPhases(episodes []codexTaskEpisode) map[string]taskPhaseAnalysis {
	type phaseValues struct {
		freshTokens, toolCalls, outputTokens, durations, failures, compactions []int64
		sessions, compactionSessions                                           map[int]struct{}
	}
	values := map[string]*phaseValues{}
	for _, episode := range episodes {
		for phase, metrics := range episode.Phases {
			current := values[phase]
			if current == nil {
				current = &phaseValues{
					sessions:           map[int]struct{}{},
					compactionSessions: map[int]struct{}{},
				}
				values[phase] = current
			}
			current.sessions[episode.sessionOrdinal] = struct{}{}
			if metrics.Compactions > 0 {
				current.compactionSessions[episode.sessionOrdinal] = struct{}{}
			}
			current.freshTokens = append(current.freshTokens, phaseFreshTokens(metrics))
			current.toolCalls = append(current.toolCalls, int64(metrics.ToolCalls))
			current.outputTokens = append(current.outputTokens, estimatedTokens(metrics.ToolOutputBytes))
			current.durations = append(current.durations, metrics.DurationSeconds)
			current.failures = append(current.failures, int64(metrics.FailedCalls))
			current.compactions = append(current.compactions, int64(metrics.Compactions))
		}
	}
	analysis := make(map[string]taskPhaseAnalysis, len(values))
	for phase, current := range values {
		analysis[phase] = taskPhaseAnalysis{
			Episodes:             len(current.freshTokens),
			Sessions:             len(current.sessions),
			CompactionSessions:   len(current.compactionSessions),
			TotalFreshTokens:     sumInt64(current.freshTokens),
			TotalToolCalls:       sumInt64(current.toolCalls),
			TotalOutputTokens:    sumInt64(current.outputTokens),
			TotalDurationSeconds: sumInt64(current.durations),
			TotalCompactions:     sumInt64(current.compactions),
			FreshTokens:          summarizeOutcomeDistribution(current.freshTokens),
			ToolCalls:            summarizeOutcomeDistribution(current.toolCalls),
			VisibleOutputTokens:  summarizeOutcomeDistribution(current.outputTokens),
			DurationSeconds:      summarizeOutcomeDistribution(current.durations),
			FailedCalls:          summarizeOutcomeDistribution(current.failures),
			Compactions:          summarizeOutcomeDistribution(current.compactions),
		}
	}
	return analysis
}

func analyzeTaskPhaseTailAssociations(episodes []codexTaskEpisode) []taskPhaseTailAssociation {
	if len(episodes) < 10 {
		return nil
	}
	ranked := append([]codexTaskEpisode(nil), episodes...)
	sort.Slice(ranked, func(i, j int) bool {
		return episodeFreshTokens(ranked[i]) > episodeFreshTokens(ranked[j])
	})
	tailCount := max(1, int(math.Ceil(0.10*float64(len(ranked)))))
	tail := aggregatePhaseFreshTokens(ranked[:tailCount])
	ordinary := aggregatePhaseFreshTokens(ranked[tailCount:])
	var tailTotal, ordinaryTotal int64
	for _, value := range tail {
		tailTotal += value
	}
	for _, value := range ordinary {
		ordinaryTotal += value
	}
	names := map[string]struct{}{}
	for phase := range tail {
		names[phase] = struct{}{}
	}
	for phase := range ordinary {
		names[phase] = struct{}{}
	}
	associations := make([]taskPhaseTailAssociation, 0, len(names))
	for phase := range names {
		tailShare := ratio(float64(tail[phase]), float64(tailTotal))
		ordinaryShare := ratio(float64(ordinary[phase]), float64(ordinaryTotal))
		associations = append(associations, taskPhaseTailAssociation{
			Phase:               phase,
			TailFreshTokens:     tail[phase],
			OrdinaryFreshTokens: ordinary[phase],
			TailShare:           tailShare,
			OrdinaryShare:       ordinaryShare,
			ShareDelta:          tailShare - ordinaryShare,
		})
	}
	sort.Slice(associations, func(i, j int) bool {
		if associations[i].ShareDelta != associations[j].ShareDelta {
			return associations[i].ShareDelta > associations[j].ShareDelta
		}
		return associations[i].Phase < associations[j].Phase
	})
	return associations
}

func aggregatePhaseFreshTokens(episodes []codexTaskEpisode) map[string]int64 {
	totals := map[string]int64{}
	for _, episode := range episodes {
		for phase, metrics := range episode.Phases {
			totals[phase] += phaseFreshTokens(metrics)
		}
	}
	return totals
}

func phaseFreshTokens(metrics taskPhaseCost) int64 {
	return metrics.Tokens.UncachedInputTokens + metrics.Tokens.OutputTokens
}

func episodeFreshTokens(episode codexTaskEpisode) int64 {
	return episode.Tokens.UncachedInputTokens + episode.Tokens.OutputTokens
}

func sumInt64(values []int64) int64 {
	var total int64
	for _, value := range values {
		total += value
	}
	return total
}

func analyzeTaskCostTailDrivers(episodes []codexTaskEpisode) taskCostTailDrivers {
	drivers := taskCostTailDrivers{}
	if len(episodes) < 10 {
		return drivers
	}
	ranked := append([]codexTaskEpisode(nil), episodes...)
	sort.Slice(ranked, func(i, j int) bool {
		iTokens := ranked[i].Tokens.UncachedInputTokens + ranked[i].Tokens.OutputTokens
		jTokens := ranked[j].Tokens.UncachedInputTokens + ranked[j].Tokens.OutputTokens
		return iTokens > jTokens
	})
	drivers.TailEpisodes = max(1, int(math.Ceil(0.10*float64(len(ranked)))))
	drivers.OrdinaryEpisodes = len(ranked) - drivers.TailEpisodes
	tail := ranked[:drivers.TailEpisodes]
	ordinary := ranked[drivers.TailEpisodes:]
	drivers.Families = taskCostTailDimension(tail, ordinary, func(episode codexTaskEpisode) map[string]int {
		return episode.Families
	})
	drivers.OwnedOperations = taskCostTailDimension(tail, ordinary, func(episode codexTaskEpisode) map[string]int {
		return taskCostDiagnosticOperations(episode.OwnedOperations)
	})
	drivers.TargetCohorts = taskCostTailDimension(tail, ordinary, func(episode codexTaskEpisode) map[string]int {
		return episode.TargetCohorts
	})
	drivers.Targets = taskCostTailTargetContributors(tail, ordinary, drivers.TargetCohorts)
	return drivers
}

func taskCostDiagnosticOperations(operations map[string]int) map[string]int {
	filtered := make(map[string]int, len(operations))
	for operation, calls := range operations {
		name := operation[strings.LastIndex(operation, "/")+1:]
		name = strings.TrimSuffix(name, "-here")
		switch name {
		case "git-add", "git-commit", "git-push", "pr", "publish",
			"worktree-create", "worktree-land", "comments", "comments-wait",
			"review", "update":
			continue
		}
		filtered[operation] = calls
	}
	return filtered
}

func taskCostTailTargetContributors(
	tail,
	ordinary []codexTaskEpisode,
	cohorts []taskCostTailDriver,
) []taskCostTailDriver {
	allowedCohorts := map[string]struct{}{}
	for _, cohort := range cohorts {
		allowedCohorts[cohort.Name] = struct{}{}
	}
	if len(allowedCohorts) == 0 {
		return nil
	}
	type counts struct {
		tailEpisodes     int
		ordinaryEpisodes int
		tailCalls        int
		ordinaryCalls    int
	}
	byName := map[string]counts{}
	collect := func(episodes []codexTaskEpisode, tailCohort bool) {
		for _, episode := range episodes {
			seen := map[string]struct{}{}
			for target, calls := range episode.Targets {
				if _, allowed := allowedCohorts[deliveryTargetCohort(target)]; !allowed {
					continue
				}
				name := deliveryTargetLabel(target)
				current := byName[name]
				if tailCohort {
					current.tailCalls += calls
					if _, exists := seen[name]; !exists {
						current.tailEpisodes++
					}
				} else {
					current.ordinaryCalls += calls
					if _, exists := seen[name]; !exists {
						current.ordinaryEpisodes++
					}
				}
				seen[name] = struct{}{}
				byName[name] = current
			}
		}
	}
	collect(tail, true)
	collect(ordinary, false)

	var targets []taskCostTailDriver
	for name, current := range byName {
		if current.tailEpisodes < 2 {
			continue
		}
		tailRate := ratio(float64(current.tailEpisodes), float64(len(tail)))
		ordinaryRate := ratio(float64(current.ordinaryEpisodes), float64(len(ordinary)))
		targets = append(targets, taskCostTailDriver{
			Name:             name,
			TailEpisodes:     current.tailEpisodes,
			OrdinaryEpisodes: current.ordinaryEpisodes,
			TailCalls:        current.tailCalls,
			OrdinaryCalls:    current.ordinaryCalls,
			PrevalenceDelta:  tailRate - ordinaryRate,
			PrevalenceLift:   tailRate / math.Max(ordinaryRate, 1/float64(max(1, len(ordinary)))),
		})
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].TailEpisodes != targets[j].TailEpisodes {
			return targets[i].TailEpisodes > targets[j].TailEpisodes
		}
		if targets[i].TailCalls != targets[j].TailCalls {
			return targets[i].TailCalls > targets[j].TailCalls
		}
		return targets[i].Name < targets[j].Name
	})
	if len(targets) > 3 {
		targets = targets[:3]
	}
	return targets
}

func taskCostTailDimension(
	tail,
	ordinary []codexTaskEpisode,
	values func(codexTaskEpisode) map[string]int,
) []taskCostTailDriver {
	type counts struct {
		tailEpisodes     int
		ordinaryEpisodes int
		tailCalls        int
		ordinaryCalls    int
	}
	byName := map[string]counts{}
	for _, episode := range tail {
		for name, calls := range values(episode) {
			current := byName[name]
			current.tailEpisodes++
			current.tailCalls += calls
			byName[name] = current
		}
	}
	for _, episode := range ordinary {
		for name, calls := range values(episode) {
			current := byName[name]
			current.ordinaryEpisodes++
			current.ordinaryCalls += calls
			byName[name] = current
		}
	}
	var drivers []taskCostTailDriver
	for name, current := range byName {
		if current.tailEpisodes < 3 {
			continue
		}
		tailRate := ratio(float64(current.tailEpisodes), float64(len(tail)))
		ordinaryRate := ratio(float64(current.ordinaryEpisodes), float64(len(ordinary)))
		if tailRate-ordinaryRate < 0.10 {
			continue
		}
		lift := tailRate / math.Max(ordinaryRate, 1/float64(max(1, len(ordinary))))
		if lift < 1.5 {
			continue
		}
		drivers = append(drivers, taskCostTailDriver{
			Name:             name,
			TailEpisodes:     current.tailEpisodes,
			OrdinaryEpisodes: current.ordinaryEpisodes,
			TailCalls:        current.tailCalls,
			OrdinaryCalls:    current.ordinaryCalls,
			PrevalenceDelta:  tailRate - ordinaryRate,
			PrevalenceLift:   lift,
		})
	}
	sort.Slice(drivers, func(i, j int) bool {
		if drivers[i].PrevalenceDelta != drivers[j].PrevalenceDelta {
			return drivers[i].PrevalenceDelta > drivers[j].PrevalenceDelta
		}
		if drivers[i].PrevalenceLift != drivers[j].PrevalenceLift {
			return drivers[i].PrevalenceLift > drivers[j].PrevalenceLift
		}
		return drivers[i].Name < drivers[j].Name
	})
	if len(drivers) > 3 {
		drivers = drivers[:3]
	}
	return drivers
}

func taskCostSourceTarget(target string) bool {
	if reworkTargetLever(target) != "source code" {
		return false
	}
	switch strings.ToLower(filepath.Ext(target)) {
	case ".clj", ".cljc", ".cljs", ".go", ".java", ".kt", ".kts", ".py",
		".rb", ".rs", ".js", ".jsx", ".ts", ".tsx", ".vue", ".svelte",
		".css", ".scss", ".sql":
		return true
	default:
		return false
	}
}

func summarizeOutcomeDistribution(values []int64) outcomeDistribution {
	if len(values) == 0 {
		return outcomeDistribution{}
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return outcomeDistribution{
		Count: len(sorted),
		P50:   nearestRank(sorted, 0.50),
		P75:   nearestRank(sorted, 0.75),
		P90:   nearestRank(sorted, 0.90),
		Max:   sorted[len(sorted)-1],
	}
}

func nearestRank(sorted []int64, percentile float64) int64 {
	index := int(math.Ceil(percentile*float64(len(sorted)))) - 1
	index = max(0, min(index, len(sorted)-1))
	return sorted[index]
}

func topOutcomeShare(values []int64, fraction float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] > sorted[j] })
	count := max(1, int(math.Ceil(fraction*float64(len(sorted)))))
	var top, total int64
	for index, value := range sorted {
		total += value
		if index < count {
			top += value
		}
	}
	if total <= 0 {
		return 0
	}
	return float64(top) / float64(total)
}

func taskEpisodeDuration(episode codexTaskEpisode) int64 {
	if episode.StartedAt.IsZero() || episode.EndedAt.Before(episode.StartedAt) {
		return 0
	}
	return int64(episode.EndedAt.Sub(episode.StartedAt).Seconds())
}

func formatTaskPhaseAnalysis(phases map[string]taskPhaseAnalysis) string {
	order := []string{"discovery", "editing", "verification", "delivery", "rework", "delegation"}
	var parts []string
	for _, phase := range order {
		metrics, ok := phases[phase]
		if !ok || metrics.Episodes == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf(
			"%s %s episodes, fresh p50/p90 %s/%s, calls %s/%s",
			phase,
			formatCodexCount(int64(metrics.Episodes)),
			formatCodexCount(metrics.FreshTokens.P50),
			formatCodexCount(metrics.FreshTokens.P90),
			formatCodexCount(metrics.ToolCalls.P50),
			formatCodexCount(metrics.ToolCalls.P90),
		))
	}
	return strings.Join(parts, "; ")
}

func formatTaskPhaseTailAssociations(associations []taskPhaseTailAssociation, limit int) string {
	var parts []string
	for _, association := range associations {
		if association.ShareDelta <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf(
			"%s %.0f%% tail vs %.0f%% ordinary (+%.0fpp)",
			association.Phase,
			100*association.TailShare,
			100*association.OrdinaryShare,
			100*association.ShareDelta,
		))
		if limit > 0 && len(parts) >= limit {
			break
		}
	}
	return strings.Join(parts, "; ")
}

func formatTaskCostTailDrivers(drivers taskCostTailDrivers) string {
	var parts []string
	if len(drivers.Targets) > 0 {
		rendered := make([]string, 0, len(drivers.Targets))
		for _, target := range drivers.Targets {
			rendered = append(rendered, fmt.Sprintf(
				"%s %s calls across %s tail episodes (%s ordinary episodes)",
				target.Name,
				formatCodexCount(int64(target.TailCalls)),
				formatCodexCount(int64(target.TailEpisodes)),
				formatCodexCount(int64(target.OrdinaryEpisodes)),
			))
		}
		parts = append(parts, "cohort targets "+strings.Join(rendered, ", "))
	}
	for _, dimension := range []struct {
		label   string
		drivers []taskCostTailDriver
	}{
		{label: "cohorts", drivers: drivers.TargetCohorts},
		{label: "operations", drivers: drivers.OwnedOperations},
		{label: "families", drivers: drivers.Families},
	} {
		if len(dimension.drivers) == 0 {
			continue
		}
		rendered := make([]string, 0, len(dimension.drivers))
		for _, driver := range dimension.drivers {
			rendered = append(rendered, fmt.Sprintf(
				"%s %s/%s tail vs %s/%s ordinary (+%.0fpp, %.1fx; %s tail calls)",
				driver.Name,
				formatCodexCount(int64(driver.TailEpisodes)),
				formatCodexCount(int64(drivers.TailEpisodes)),
				formatCodexCount(int64(driver.OrdinaryEpisodes)),
				formatCodexCount(int64(drivers.OrdinaryEpisodes)),
				100*driver.PrevalenceDelta,
				driver.PrevalenceLift,
				formatCodexCount(int64(driver.TailCalls)),
			))
		}
		parts = append(parts, dimension.label+" "+strings.Join(rendered, ", "))
	}
	return strings.Join(parts, "; ")
}

func dominantTaskCostTailDriver(drivers taskCostTailDrivers) (kind string, driver taskCostTailDriver) {
	for _, dimension := range []struct {
		kind    string
		drivers []taskCostTailDriver
	}{
		{kind: "operation", drivers: drivers.OwnedOperations},
		{kind: "cohort", drivers: drivers.TargetCohorts},
		{kind: "family", drivers: drivers.Families},
	} {
		if len(dimension.drivers) > 0 {
			return dimension.kind, dimension.drivers[0]
		}
	}
	return "", taskCostTailDriver{}
}
