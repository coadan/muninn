package cli

import (
	"math"
	"sort"
	"strings"
	"time"
)

func sessionRecordFromNormalized(session normalizedSession, workspaceRoot string, since, generatedAt time.Time, ownership ownershipCatalog) (codexSessionRecord, error) {
	record := newCodexSessionRecord()
	record.SourcePath = session.SourcePath
	record.CWD = session.CWD
	record.Model = session.Model
	record.ReasoningEffort = session.ReasoningEffort
	record.AgentKind = session.AgentKind
	record.LineageKey = session.LineageKey
	record.ParentLineageKey = session.ParentLineageKey
	record.SpawnStatus = session.SpawnStatus
	record.UnrecognizedRecords = session.UnrecognizedRecords
	record.UnrecognizedContentBlocks = session.UnrecognizedContentBlocks
	if record.CWD == "" {
		return codexSessionRecord{}, nil
	}
	inside, err := pathInsideRoot(workspaceRoot, record.CWD)
	if err != nil {
		return codexSessionRecord{}, nil
	}
	if !inside && !normalizedSessionTouchesRepository(session, workspaceRoot) {
		return codexSessionRecord{}, nil
	}
	if !inside {
		record.CWD = workspaceRoot
	}
	record.Task = codexTaskName(workspaceRoot, record.CWD)
	record.TokenTelemetryExcluded = hasImplausibleTokenTelemetry(session.Events, since, generatedAt)
	record.ContextProfile = profileSessionContext(contextProfileSession(session, record.TokenTelemetryExcluded), workspaceRoot, since, generatedAt)

	previousCommandRound := 0
	previousCommand := normalizedSessionEvent{}
	previousTokens := normalizedTokenUsage{}
	hasPreviousTokens := false
	previousCost := normalizedProviderCost{}
	costShare := providerCostShare{}
	operationChain := ownedOperationChainState{}
	operationRetry := ownedOperationRetryState{}
	helpEffectiveness := helpEffectivenessState{}
	verificationEscalation := verificationEscalationState{}
	searchEffectiveness := searchBurstState{}
	episode := newTaskEpisode(record)
	taskSkillLoads := map[string]int{}
	taskSkillReloads := map[string]bool{}
	contextSkillLoads := map[string]int{}
	skillUsage := newSkillUsageState()
	deliveryTrackers := map[string]*deliveryReworkTracker{}
	downstreamTrackers := map[string]*downstreamQualityTracker{}
	var activeDiagnostic *diagnosticFailureEpisode
	pendingContinuations := map[string]int{}
	refusedEdits := refusedEditCalls(session.Events, generatedAt)
	contextInRepositoryScope := inside
	lastEventKind := ""
	// A resumed transcript can replay history dated before the window after
	// in-window activity. Replayed events still advance the cumulative token
	// and cost counters, but censoring is decided only by pre-window events
	// before the first event episode accounting accepts. That point is always
	// at or after the first in-window event, from which the index streams
	// every event, so both analysis paths apply the same rule.
	episodeActivitySeen := false
	ledger := sessionTimeLedger{}
	for _, event := range session.Events {
		inRepositoryScope := repositoryScopeForEvent(event, session.CWD, workspaceRoot, &contextInRepositoryScope)
		event = withoutContinuationCallAttribution(event)
		if event.Kind == sessionEventProviderCost {
			// Cost is handled before turn and episode accounting so a
			// provider's bookkeeping record never looks like task activity.
			if event.OccurredAt.After(generatedAt) {
				continue
			}
			increment := normalizedProviderCostIncrement(event.Cost, previousCost)
			previousCost = event.Cost
			if event.OccurredAt.Before(since) {
				continue
			}
			if attributed, ok := costShare.attribute(increment, inRepositoryScope); ok {
				record.ProviderCostReported = true
				addNormalizedProviderCost(&record.ProviderCost, attributed)
			}
			continue
		}
		if event.OccurredAt.Before(since) {
			ledger.observeBeforeWindow(event)
			if event.Kind == sessionEventToken {
				previousTokens = event.Tokens
				hasPreviousTokens = true
			}
			if inRepositoryScope && !episodeActivitySeen && event.Kind != sessionEventTurnStart {
				episode.LeftCensored = event.Kind != sessionEventComplete
			}
			continue
		}
		if event.OccurredAt.After(generatedAt) {
			if inRepositoryScope && event.Kind == sessionEventToolOutput && !event.CallOccurredAt.After(generatedAt) {
				// A call still running when the window ended was tool time.
				ledger.observeLateResult(event)
			}
			continue
		}
		tokenIncrement := normalizedTokenUsage{}
		if event.Kind == sessionEventToken {
			tokenIncrement = normalizedTokenUsageIncrement(event.Tokens, previousTokens, hasPreviousTokens)
			previousTokens = event.Tokens
			hasPreviousTokens = true
			costShare.addTokens(tokenIncrement.TotalTokens, inRepositoryScope)
		}
		if event.Kind == sessionEventCompaction || event.Kind == sessionEventComplete {
			// Context boundaries apply even while activity is outside this
			// repository; returning cannot restore a compacted skill.
			skillUsage.observe(event, normalizedTokenUsage{})
		}
		if !inRepositoryScope {
			// Work elsewhere still bounds this repository's gaps.
			ledger.observe(event, false, contextInRepositoryScope)
			continue
		}
		if event.Kind == sessionEventTurnStart {
			ledger.observe(event, true, contextInRepositoryScope)
			continue
		}
		if event.Kind == sessionEventDelivery {
			// Provider links can bind existing deliveries. Only consume a
			// link when this task still has edits to deliver; configured
			// delivery operations and pushes already consume those edits.
			event.OperationTask = repositoryTaskForWorkingDirectory(
				eventRepositoryWorkingDirectory(event, session.CWD, workspaceRoot), workspaceRoot,
			)
			tracker := deliveryTrackers[ownedOperationTask(event, ownership, record.Task)]
			if tracker == nil || len(tracker.pendingEditCohorts) == 0 {
				continue
			}
		}
		if event.Kind == sessionEventToken && !record.TokenTelemetryExcluded {
			addNormalizedTokenUsage(&record.Tokens, tokenIncrement)
		}
		if activeDiagnostic != nil &&
			event.Kind != sessionEventToolOutput &&
			event.OccurredAt.Sub(activeDiagnostic.EndedAt) > 30*time.Minute {
			record.DiagnosticFailures = append(record.DiagnosticFailures, *activeDiagnostic)
			activeDiagnostic = nil
		}
		if activeDiagnostic != nil {
			if event.Diagnostic != nil {
				record.DiagnosticFailures = append(record.DiagnosticFailures, *activeDiagnostic)
				activeDiagnostic = nil
			} else {
				activeDiagnostic.EndedAt = event.OccurredAt
				switch event.Kind {
				case sessionEventToken:
					if record.TokenTelemetryExcluded {
						break
					}
					addNormalizedTokenUsage(&activeDiagnostic.Tokens, tokenIncrement)
				case sessionEventToolCall:
					activeDiagnostic.ToolCalls++
				case sessionEventToolOutput:
					activeDiagnostic.OutputBytes += event.OutputBytes
					if event.Failed {
						activeDiagnostic.FailedCalls++
					}
				}
				if event.Kind == sessionEventComplete {
					record.DiagnosticFailures = append(record.DiagnosticFailures, *activeDiagnostic)
					activeDiagnostic = nil
				}
			}
		}
		if event.Diagnostic != nil && event.Diagnostic.Status == "passed" {
			record.DiagnosticPasses = append(record.DiagnosticPasses, *event.Diagnostic)
			touchSessionActivity(record.Activity, "diagnostic-pass", event.Diagnostic.Target, event.OccurredAt)
		}
		if event.Diagnostic != nil && event.Diagnostic.Failure != nil {
			observedAt := event.OccurredAt
			if observedAt.IsZero() {
				observedAt = event.Diagnostic.Failure.FailedAt
			}
			activeDiagnostic = &diagnosticFailureEpisode{
				normalizedDiagnosticFailure: *event.Diagnostic.Failure,
				Target:                      event.Diagnostic.Target,
				TargetLabels:                event.Diagnostic.TargetLabels,
				Model:                       record.Model,
				ReasoningEffort:             record.ReasoningEffort,
				AgentKind:                   record.AgentKind,
				EndedAt:                     event.OccurredAt,
			}
			// Recovery cost starts when the agent observes the report. The
			// provider's failure timestamp may describe a stale artifact.
			activeDiagnostic.FailedAt = observedAt
			touchSessionActivity(record.Activity, "diagnostic-failure", event.Diagnostic.Failure.Fingerprint, event.OccurredAt)
		}
		if record.StartedAt.IsZero() || event.OccurredAt.Before(record.StartedAt) {
			record.StartedAt = event.OccurredAt
		}
		if record.EndedAt.IsZero() || event.OccurredAt.After(record.EndedAt) {
			record.EndedAt = event.OccurredAt
		}
		ledger.observe(event, true, contextInRepositoryScope)
		lastEventKind = event.Kind
		if event.Kind == sessionEventToolCall && len(event.Targets) == 0 {
			// Relative targets resolve against the call's own working
			// directory, as the index does.
			eventCWD := eventRepositoryWorkingDirectory(event, session.CWD, workspaceRoot)
			if isEditTool(event.ToolName) {
				if event.OperationTask == "" {
					event.OperationTask = repositoryTaskForTargetCandidates(
						event.TargetCandidates,
						eventCWD,
						workspaceRoot,
					)
				}
				event.Targets = normalizeRepositoryEditTargets(event.TargetCandidates, eventCWD, workspaceRoot)
			} else {
				event.Targets = normalizeRepositoryTargets(event.TargetCandidates, eventCWD, workspaceRoot)
			}
		}
		eventOperations := event.OwnedOperations
		if len(eventOperations) == 0 {
			eventOperations = ownership.classifyOperations(event.CommandCandidates)
		}
		eventBypassedOperations := event.BypassedOperations
		if len(eventBypassedOperations) == 0 {
			eventBypassedOperations = ownership.classifyBypassedOperations(event.CommandCandidates)
		}
		eventFlags := event.OwnedFlags
		eventFlagScopes := event.OwnedFlagScopes
		if len(event.CommandCandidates) > 0 {
			if len(eventFlags) == 0 {
				eventFlags = ownership.classifyFlags(event.CommandCandidates)
			}
			if len(eventFlagScopes) == 0 {
				eventFlagScopes = ownership.classifyFlagScopes(event.CommandCandidates)
			}
		}
		if event.OperationTask == "" {
			event.OperationTask = ownership.taskForInvocations(event.CommandCandidates)
		}
		if event.OperationTask == "" {
			eventCWD := eventRepositoryWorkingDirectory(event, session.CWD, workspaceRoot)
			event.OperationTask = repositoryTaskForWorkingDirectory(eventCWD, workspaceRoot)
		}
		if event.Kind != sessionEventToolOutput &&
			(event.Kind != sessionEventDelivery || !episode.StartedAt.IsZero()) {
			episodeTokens := tokenIncrement
			if record.TokenTelemetryExcluded && event.Kind == sessionEventToken {
				episodeTokens = normalizedTokenUsage{}
			}
			episode.observe(event, episodeTokens, eventOperations)
			episodeActivitySeen = true
		}
		skillTokens := tokenIncrement
		if record.TokenTelemetryExcluded {
			skillTokens = normalizedTokenUsage{}
		}
		skillEvent := event
		skillEvent.OwnedOperations = eventOperations
		if event.Kind != sessionEventCompaction && event.Kind != sessionEventComplete {
			skillUsage.observe(skillEvent, skillTokens)
		}
		// A refused call never ran, so its output is no result: record the
		// refusal but keep it out of every outcome tracker, which would read a
		// non-failed output as a success (delivery, test run, retry, help use).
		if event.Kind == sessionEventToolOutput && knownToolRefusal(event.Refusal) != "" {
			if !event.CallOccurredAt.Before(since) && !event.CallOccurredAt.After(generatedAt) {
				recordToolRefusal(&record, event)
				helpEffectiveness.observeRefusal(&record, event, eventOperations, ownership)
				verificationEscalation.observeRefusal(event)
				operationRetry.observeRefusal(event)
			}
			continue
		}
		eventTask := ownedOperationTask(event, ownership, record.Task)
		deliveryTracker := deliveryTrackers[eventTask]
		if deliveryTracker == nil {
			deliveryTracker = &deliveryReworkTracker{}
			deliveryTrackers[eventTask] = deliveryTracker
		}
		downstreamTracker := downstreamTrackers[eventTask]
		if downstreamTracker == nil {
			downstreamTracker = &downstreamQualityTracker{}
			downstreamTrackers[eventTask] = downstreamTracker
		}
		postDeliveryEdits := deliveryTracker.metrics.PostDeliveryEditCalls
		postDeliveryReviews := deliveryTracker.metrics.PostDeliveryReviewChecks
		downstreamFailures := downstreamTracker.metrics.DeliveriesWithFailure
		downstreamRecoveries := downstreamTracker.metrics.RecoveredDeliveries
		downstreamReverts := downstreamTracker.metrics.Reverts
		if !refusedEdits.consume(event) {
			deliveryTracker.observe(event, eventOperations)
			downstreamTracker.observe(event, eventOperations)
		}
		if deliveryTracker.metrics.PostDeliveryEditCalls > postDeliveryEdits {
			touchSessionActivity(record.Activity, "delivery-rework", "", event.OccurredAt)
		}
		if deliveryTracker.metrics.PostDeliveryReviewChecks > postDeliveryReviews {
			touchSessionActivity(record.Activity, "delivery-review", "", event.OccurredAt)
		}
		if downstreamTracker.metrics.DeliveriesWithFailure > downstreamFailures {
			touchSessionActivity(record.Activity, "downstream-failure", "", event.OccurredAt)
		}
		if downstreamTracker.metrics.RecoveredDeliveries > downstreamRecoveries {
			touchSessionActivity(record.Activity, "downstream-recovery", "", event.OccurredAt)
		}
		if downstreamTracker.metrics.Reverts > downstreamReverts {
			touchSessionActivity(record.Activity, "downstream-revert", "", event.OccurredAt)
		}
		switch event.Kind {
		case sessionEventComplete:
			finishSkillLoadTask(&record, taskSkillLoads, taskSkillReloads)
			clear(taskSkillLoads)
			clear(taskSkillReloads)
			clear(contextSkillLoads)
			helpEffectiveness.finish(&record, true)
			record.Completed = true
			touchSessionActivity(record.Activity, "completion", "", event.OccurredAt)
			record.TaskEpisodes = append(record.TaskEpisodes, episode)
			episode = newTaskEpisode(record)
			previousCommand = normalizedSessionEvent{}
			previousCommandRound = 0
			operationChain.reset()
			operationRetry.reset()
			helpEffectiveness.reset()
			verificationEscalation.reset()
			searchEffectiveness.reset()
		case sessionEventCompaction:
			record.Compactions++
			clear(contextSkillLoads)
			touchSessionActivity(record.Activity, "compaction", "", event.OccurredAt)
		case sessionEventToolCall:
			record.ToolCalls++
			for _, artifact := range event.GuidanceArtifacts {
				if artifact.Kind != "skill" || artifact.ID == "" {
					continue
				}
				recordGuidanceLoad(
					&record, taskSkillLoads, taskSkillReloads, contextSkillLoads, artifact,
				)
				record.SkillInstructionTokens[artifact.ID] = max(
					record.SkillInstructionTokens[artifact.ID], artifact.EstimatedTokens,
				)
				touchSessionActivity(record.Activity, "skill-load", artifact.ID, event.OccurredAt)
			}
			operationChain.observe(&record, event, eventOperations)
			operationRetry.observeCall(event, eventOperations)
			helpEffectiveness.observeCall(&record, event, eventOperations, ownership)
			verificationEscalation.observeCall(&record, event, eventOperations, ownership)
			searchEffectiveness.observeCall(&record, event, eventOperations, ownership)
			recordToolingBypasses(&record, event, eventOperations, eventBypassedOperations)
			if delegationOperation(event) {
				touchSessionActivity(record.Activity, "delegation", event.ToolName, event.OccurredAt)
			}
			if event.InlineBytes > 0 && event.InlineFileEdit {
				recordInlineMetric(record.ShellFileEdits, event.ToolName, event.InlineBytes)
			} else if event.InlineBytes > 0 {
				record.InlineOrchestrationCalls++
				record.InlineOrchestrationBytes += event.InlineBytes
				record.InlineOrchestrationMaxBytes = max(record.InlineOrchestrationMaxBytes, event.InlineBytes)
				recordInlineMetric(record.InlineOrchestrationByTool, event.ToolName, event.InlineBytes)
				family := event.Family
				if family == "" {
					family = "other CLI"
				}
				recordInlineMetric(record.InlineOrchestrationByFamily, family, event.InlineBytes)
				recordInlineMetric(
					record.InlineOrchestrationByOwner,
					inlineOrchestrationOwner(event, eventOperations, ownership),
					event.InlineBytes,
				)
				touchSessionActivity(record.Activity, "inline", "", event.OccurredAt)
			}
			record.ToolCallsByName[event.ToolName]++
			addCodexToolMetrics(record.ToolMetricsByName, event.ToolName, 1, false, false, 0)
			if event.Family != "" {
				addCodexToolMetrics(record.ShellCommandsByFamily, event.Family, 1, false, false, 0)
			}
			if event.Shape != "" {
				addCodexToolMetrics(record.MixedShellShapes, event.Shape, 1, false, false, 0)
				touchSessionActivity(record.Activity, "shape", event.Shape, event.OccurredAt)
			}
			for _, ownedTool := range ownership.match(event.SelectorDigests) {
				addCodexOwnedToolMetrics(record.OwnedTooling, ownedTool, event.OperationAttributionAmbiguous, 1, false, false, 0)
				if !ownedToolOperationMatched(ownedTool, eventOperations) {
					addCodexOwnedToolMetrics(record.OwnedToolUnmatched, ownedTool, event.OperationAttributionAmbiguous, 1, false, false, 0)
				}
				touchSessionActivity(record.Activity, "owned-tool", ownedTool, event.OccurredAt)
			}
			if !event.OperationAttributionAmbiguous {
				for _, scope := range eventFlagScopes {
					record.OwnedFlagEligibleCalls[scope]++
				}
				for _, flag := range eventFlags {
					record.OwnedFlags[flag]++
					touchSessionActivity(record.Activity, "owned-flag", flag, event.OccurredAt)
				}
			}
			ownedOperations := eventOperations
			for _, operation := range ownedOperations {
				target := record.OwnedOperations
				if event.OperationAttributionAmbiguous {
					target = record.OwnedOperationAmbiguous
				}
				addCodexToolMetrics(target, operation, 1, false, false, 0)
				recordOwnedOperationTask(
					record.OwnedOperationTasks,
					operation,
					ownedOperationTask(event, ownership, record.Task),
					event.OperationAttributionAmbiguous,
					1,
					false,
					false,
					0,
				)
				touchSessionActivity(record.Activity, "owned-operation", operation, event.OccurredAt)
			}
			for _, target := range event.Targets {
				metrics := record.ReadTargets[target]
				if isEditTool(event.ToolName) {
					record.EditTargets[target]++
					touchSessionActivity(record.Activity, "edit", target, event.OccurredAt)
				} else {
					metrics.Reads++
				}
				if previousCommand.LastFamily == "search" && previousCommandRound == event.ToolRound-1 {
					metrics.SearchReadLoops++
				}
				if !isEditTool(event.ToolName) {
					record.ReadTargets[target] = metrics
					touchSessionActivity(record.Activity, "read", target, event.OccurredAt)
				}
			}
			if event.FirstFamily != "" {
				if previousCommand.LastFamily != "" && previousCommandRound == event.ToolRound-1 {
					transition := previousCommand.LastFamily + " -> " + event.FirstFamily
					record.CrossCallTransitions[transition]++
					touchSessionActivity(record.Activity, "transition", transition, event.OccurredAt)
				}
				previousCommand = event
				previousCommandRound = event.ToolRound
			}
		case sessionEventToolOutput:
			// Match direct analysis semantics: output is attributable only when
			// both the originating call and its output are inside the window.
			if event.CallOccurredAt.Before(since) || event.CallOccurredAt.After(generatedAt) {
				continue
			}
			operationRetry.observeOutput(&record, event, eventOperations)
			helpEffectiveness.observeOutput(&record, event, eventOperations, ownership)
			verificationEscalation.observeOutput(&record, event, eventOperations)
			episode.observe(event, normalizedTokenUsage{}, eventOperations)
			episodeActivitySeen = true
			record.ToolOutputBytes += event.OutputBytes
			if event.Truncated {
				record.TruncatedToolCalls++
			}
			if event.Failed {
				record.FailedToolCalls++
				record.FailureReasons[event.FailureReason]++
				addCodexFailureContext(record.FailureContexts, event.FailureReason, event.FailureContext)
				touchSessionActivity(record.Activity, "failure", event.FailureReason+"\x00"+event.FailureContext, event.OccurredAt)
			}
			if event.ToolName != "" {
				addCodexToolMetrics(record.ToolMetricsByName, event.ToolName, 0, event.Failed, event.Truncated, event.OutputBytes)
			}
			if event.Family != "" {
				addCodexToolMetrics(record.ShellCommandsByFamily, event.Family, 0, event.Failed, event.Truncated, event.OutputBytes)
			}
			if event.Shape != "" {
				addCodexToolMetrics(record.MixedShellShapes, event.Shape, 0, event.Failed, event.Truncated, event.OutputBytes)
				touchSessionActivity(record.Activity, "shape", event.Shape, event.OccurredAt)
			}
			for _, ownedTool := range ownership.match(event.SelectorDigests) {
				addCodexOwnedToolMetrics(record.OwnedTooling, ownedTool, event.OperationAttributionAmbiguous, 0, event.Failed, event.Truncated, event.OutputBytes)
				if !ownedToolOperationMatched(ownedTool, eventOperations) {
					addCodexOwnedToolMetrics(record.OwnedToolUnmatched, ownedTool, event.OperationAttributionAmbiguous, 0, event.Failed, event.Truncated, event.OutputBytes)
				}
				touchSessionActivity(record.Activity, "owned-tool", ownedTool, event.OccurredAt)
			}
			ownedOperations := eventOperations
			recordContinuationState(pendingContinuations, event, ownedOperations)
			recordProgressWait(record, event, ownedOperations, ownership)
			recordRapidContinuationPoll(record, event, ownedOperations)
			recordOversizedOutput(record, event, ownedOperations)
			for _, operation := range ownedOperations {
				target := record.OwnedOperations
				if event.OperationAttributionAmbiguous {
					target = record.OwnedOperationAmbiguous
				}
				addCodexToolMetrics(target, operation, 0, event.Failed, event.Truncated, event.OutputBytes)
				recordOwnedOperationTask(
					record.OwnedOperationTasks,
					operation,
					ownedOperationTask(event, ownership, record.Task),
					event.OperationAttributionAmbiguous,
					0,
					event.Failed,
					event.Truncated,
					event.OutputBytes,
				)
				touchSessionActivity(record.Activity, "owned-operation", operation, event.OccurredAt)
				if !event.OperationAttributionAmbiguous &&
					(event.Truncated || (event.Failed && !ownership.operationFailureExpected(operation, event.FailureReason))) {
					touchSessionActivity(record.Activity, "owned-operation-friction", operation, event.OccurredAt)
				}
				if !event.Failed {
					continue
				}
				if !event.OperationAttributionAmbiguous {
					addCodexFailureContext(record.OwnedOperationFailureReasons, operation, event.FailureReason)
				}
			}
		}
	}
	record.TimeAccount = ledger.account()
	record.TimeLedgerObserved = ledger.observedInScope()
	finishSkillLoadTask(&record, taskSkillLoads, taskSkillReloads)
	skillUsage.finish(false)
	record.SkillUsageAfterLoad = skillUsage.metrics
	if !episode.StartedAt.IsZero() {
		record.TaskEpisodes = append(record.TaskEpisodes, episode)
	}
	if record.TokenTelemetryExcluded {
		// The same malformed provider stream also replays completion markers.
		// Keep its tool and lifecycle evidence, but do not manufacture task
		// outcomes from an untrustworthy transcript.
		record.TaskEpisodes = nil
	}
	if activeDiagnostic != nil {
		record.DiagnosticFailures = append(record.DiagnosticFailures, *activeDiagnostic)
	}
	terminal := lastEventKind == sessionEventComplete || generatedAt.Sub(record.EndedAt) >= 30*time.Minute
	helpEffectiveness.finish(&record, terminal)
	searchEffectiveness.finishSession(&record, terminal)
	for _, tracker := range deliveryTrackers {
		addDeliveryReworkMetrics(&record.DeliveryRework, tracker.metrics)
	}
	if record.DeliveryRework.Deliveries > 0 ||
		record.DeliveryRework.PostDeliveryReviewChecks > 0 {
		record.DeliveryRework.Sessions = 1
	}
	for _, tracker := range downstreamTrackers {
		addDownstreamQualityMetrics(&record.DownstreamQuality, tracker.metrics)
	}
	if record.DownstreamQuality.Deliveries > 0 ||
		record.DownstreamQuality.DeliveriesWithFailure > 0 ||
		record.DownstreamQuality.Reverts > 0 {
		record.DownstreamQuality.Sessions = 1
	}
	if record.DownstreamQuality.DeliveriesWithFailure > 0 ||
		record.DownstreamQuality.Reverts > 0 {
		record.DownstreamQuality.FailureSessions = 1
	}
	if record.StartedAt.IsZero() {
		return codexSessionRecord{}, nil
	}
	if terminal {
		// ponytail: context-level accounting can undercount concurrent yielded
		// operations with the same attribution; add provider operation IDs if
		// this becomes material in real session evidence.
		for context, count := range pendingContinuations {
			if count > 0 {
				record.AbandonedContinuations[context] += count
				touchSessionActivity(record.Activity, "abandoned-continuation", context, record.EndedAt)
			}
		}
	}
	for operation, tasks := range record.OwnedOperationTasks {
		for task, metrics := range tasks {
			if metrics.Calls > 0 {
				metrics.Sessions = 1
				record.OwnedOperationTasks[operation][task] = metrics
			}
		}
	}
	touchSessionActivity(record.Activity, "task", record.Task, record.EndedAt)
	return record, nil
}

func newTaskEpisode(record codexSessionRecord) codexTaskEpisode {
	return codexTaskEpisode{
		AgentKind:       record.AgentKind,
		Model:           record.Model,
		ReasoningEffort: record.ReasoningEffort,
	}
}

func normalizedTokenUsageIncrement(current, previous normalizedTokenUsage, hasPrevious bool) normalizedTokenUsage {
	if !hasPrevious || current.TotalTokens < previous.TotalTokens {
		return current
	}
	return normalizedTokenUsage{
		InputTokens:         max(int64(0), current.InputTokens-previous.InputTokens),
		CachedInputTokens:   max(int64(0), current.CachedInputTokens-previous.CachedInputTokens),
		UncachedInputTokens: max(int64(0), current.UncachedInputTokens-previous.UncachedInputTokens),
		OutputTokens:        max(int64(0), current.OutputTokens-previous.OutputTokens),
		ReasoningTokens:     max(int64(0), current.ReasoningTokens-previous.ReasoningTokens),
		TotalTokens:         max(int64(0), current.TotalTokens-previous.TotalTokens),
	}
}

// normalizedProviderCostIncrement returns the growth of a cumulative provider
// cost counter. A counter that went backwards restarted, so its current value
// is the increment.
func normalizedProviderCostIncrement(current, previous normalizedProviderCost) normalizedProviderCost {
	if current.CostUSD < previous.CostUSD ||
		current.APIDurationMs < previous.APIDurationMs ||
		current.ToolDurationMs < previous.ToolDurationMs {
		return current
	}
	return normalizedProviderCost{
		CostUSD:        current.CostUSD - previous.CostUSD,
		APIDurationMs:  current.APIDurationMs - previous.APIDurationMs,
		ToolDurationMs: current.ToolDurationMs - previous.ToolDurationMs,
	}
}

// providerCostShare attributes provider cost to the repository. Providers
// report cost as a coarse session-wide counter, so each observed growth is
// split by the repository's share of the tokens used since the previous
// observation. With no tokens in between, the current scope decides.
type providerCostShare struct {
	tokens        int64
	inScopeTokens int64
}

func (share *providerCostShare) addTokens(tokens int64, inScope bool) {
	share.tokens += tokens
	if inScope {
		share.inScopeTokens += tokens
	}
}

func (share *providerCostShare) attribute(increment normalizedProviderCost, inScope bool) (normalizedProviderCost, bool) {
	if increment == (normalizedProviderCost{}) {
		return normalizedProviderCost{}, false
	}
	fraction := 0.0
	switch {
	case share.tokens > 0:
		fraction = float64(share.inScopeTokens) / float64(share.tokens)
	case inScope:
		fraction = 1
	}
	*share = providerCostShare{}
	if fraction == 0 {
		return normalizedProviderCost{}, false
	}
	return normalizedProviderCost{
		CostUSD:        increment.CostUSD * fraction,
		APIDurationMs:  int64(math.Round(float64(increment.APIDurationMs) * fraction)),
		ToolDurationMs: int64(math.Round(float64(increment.ToolDurationMs) * fraction)),
	}, true
}

func addNormalizedProviderCost(total *normalizedProviderCost, cost normalizedProviderCost) {
	total.CostUSD += cost.CostUSD
	total.APIDurationMs += cost.APIDurationMs
	total.ToolDurationMs += cost.ToolDurationMs
}

const (
	minTokenTelemetrySnapshots = 1_000
	minTokenTelemetryElapsed   = time.Second
	maxTokenTelemetryPerSecond = 1_000_000
	maxFreshTelemetryPerSecond = 100_000
)

// hasImplausibleTokenTelemetry rejects a provider counter stream only when its
// aggregate rate is physically implausible. Codex sometimes mirrors a global
// token stream into a short-lived child transcript; treating those snapshots as
// that child's cumulative usage overwhelms profile and delegation analysis.
func hasImplausibleTokenTelemetry(events []normalizedSessionEvent, since, generatedAt time.Time) bool {
	previous := normalizedTokenUsage{}
	hasPrevious := false
	usage := normalizedTokenUsage{}
	snapshots := 0
	var first, last time.Time
	for _, event := range events {
		if event.Kind != sessionEventToken {
			continue
		}
		if event.OccurredAt.Before(since) {
			previous = event.Tokens
			hasPrevious = true
			continue
		}
		if event.OccurredAt.After(generatedAt) {
			continue
		}
		increment := normalizedTokenUsageIncrement(event.Tokens, previous, hasPrevious)
		previous = event.Tokens
		hasPrevious = true
		if first.IsZero() {
			first = event.OccurredAt
		}
		last = event.OccurredAt
		snapshots++
		addNormalizedTokenUsage(&usage, increment)
	}
	if snapshots < minTokenTelemetrySnapshots || last.Sub(first) < minTokenTelemetryElapsed {
		return false
	}
	seconds := int64(last.Sub(first).Seconds())
	if seconds < 1 {
		seconds = 1
	}
	fresh := usage.UncachedInputTokens + usage.OutputTokens
	return usage.TotalTokens/seconds > maxTokenTelemetryPerSecond &&
		fresh/seconds > maxFreshTelemetryPerSecond
}

func newCodexSessionRecord() codexSessionRecord {
	return codexSessionRecord{
		ToolCallsByName:              map[string]int{},
		ToolMetricsByName:            map[string]codexToolMetrics{},
		ShellCommandsByFamily:        map[string]codexToolMetrics{},
		MixedShellShapes:             map[string]codexToolMetrics{},
		CrossCallTransitions:         map[string]int{},
		OwnedOperationChains:         map[string]int{},
		OwnedOperationRetries:        map[string]ownedOperationRetryMetrics{},
		ToolingBypasses:              map[string]int{},
		HelpEffectiveness:            map[string]helpEffectivenessMetrics{},
		VerificationEscalations:      map[string]int{},
		SearchEffectiveness:          map[string]searchEffectivenessMetrics{},
		OwnedTooling:                 map[string]codexToolMetrics{},
		OwnedToolUnmatched:           map[string]codexToolMetrics{},
		OwnedOperations:              map[string]codexToolMetrics{},
		OwnedOperationAmbiguous:      map[string]codexToolMetrics{},
		OwnedFlags:                   map[string]int{},
		OwnedFlagEligibleCalls:       map[string]int{},
		OwnedOperationTasks:          map[string]map[string]codexOwnedOperationMetrics{},
		OwnedOperationFailureReasons: map[string]map[string]int{},
		ReadTargets:                  map[string]codexTargetMetrics{},
		EditTargets:                  map[string]int{},
		SkillLoads:                   map[string]int{},
		SkillLoadTasks:               map[string]int{},
		SkillReloads:                 map[string]int{},
		SkillReloadTasks:             map[string]int{},
		SkillInstructionTokens:       map[string]int64{},
		InlineOrchestrationByTool:    map[string]codexInlineMetrics{},
		InlineOrchestrationByFamily:  map[string]codexInlineMetrics{},
		InlineOrchestrationByOwner:   map[string]codexInlineMetrics{},
		ShellFileEdits:               map[string]codexInlineMetrics{},
		FailureReasons:               map[string]int{},
		FailureContexts:              map[string]map[string]int{},
		ToolRefusals:                 map[string]map[string]int{},
		ProgressStalls:               map[string]codexWaitMetrics{},
		ExpectedWaits:                map[string]codexWaitMetrics{},
		RapidPolls:                   map[string]codexWaitMetrics{},
		AbandonedContinuations:       map[string]int{},
		OversizedOutputs:             map[string]codexOversizedOutputMetrics{},
		Activity:                     map[string]time.Time{},
	}
}

func recordGuidanceLoad(
	record *codexSessionRecord,
	taskLoads map[string]int,
	taskReloads map[string]bool,
	contextLoads map[string]int,
	artifact normalizedGuidanceArtifact,
) {
	record.SkillLoads[artifact.ID]++
	taskLoads[artifact.ID]++
	if contextLoads[artifact.ID] > 0 {
		record.SkillReloads[artifact.ID]++
		taskReloads[artifact.ID] = true
	}
	contextLoads[artifact.ID]++
}

func finishSkillLoadTask(record *codexSessionRecord, loads map[string]int, reloads map[string]bool) {
	for id, count := range loads {
		if count <= 0 {
			continue
		}
		record.SkillLoadTasks[id]++
		if reloads[id] {
			record.SkillReloadTasks[id]++
		}
	}
}

func ownedToolOperationMatched(tool string, operations []string) bool {
	prefix := tool + "/"
	for _, operation := range operations {
		if strings.HasPrefix(operation, prefix) {
			return true
		}
	}
	return false
}

func recordInlineMetric(target map[string]codexInlineMetrics, key string, bytes int64) {
	metrics := target[key]
	metrics.Calls++
	metrics.Bytes += bytes
	metrics.MaxBytes = max(metrics.MaxBytes, bytes)
	target[key] = metrics
}

func inlineOrchestrationOwner(
	event normalizedSessionEvent,
	operations []string,
	ownership ownershipCatalog,
) string {
	owner := ""
	for _, operation := range operations {
		if len(operation) > len(owner) || len(operation) == len(owner) && operation < owner {
			owner = operation
		}
	}
	if owner != "" {
		return owner
	}
	tools := ownership.match(event.SelectorDigests)
	sort.Strings(tools)
	if len(tools) > 0 {
		return tools[0]
	}
	return "(unowned)"
}

func recordContinuationState(pending map[string]int, event normalizedSessionEvent, ownedOperations []string) {
	context := progressWaitContext(event, ownedOperations)
	if event.OperationContinues {
		if pending[context] == 0 || !continuedOperationToolName(event.ToolName) {
			pending[context]++
		}
		return
	}
	if (!continuedOperationToolName(event.ToolName) && !isShellExecTool(event.ToolName)) || pending[context] == 0 {
		return
	}
	pending[context]--
}

func continuedOperationToolName(name string) bool {
	return isContinuationPollTool(name) || strings.EqualFold(strings.TrimSpace(name), "exec")
}

func ownedOperationTask(event normalizedSessionEvent, ownership ownershipCatalog, fallback string) string {
	if event.OperationAttributionAmbiguous {
		if fallback = strings.TrimSpace(fallback); fallback != "" {
			return fallback
		}
		return "(root)"
	}
	if task := strings.TrimSpace(event.OperationTask); task != "" {
		return task
	}
	if task := strings.TrimSpace(ownership.taskForInvocations(event.CommandCandidates)); task != "" {
		return task
	}
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		return fallback
	}
	return "(root)"
}

func addCodexOwnedToolMetrics(
	target map[string]codexToolMetrics,
	key string,
	ambiguous bool,
	calls int,
	failed bool,
	truncated bool,
	outputBytes int64,
) {
	addCodexToolMetrics(target, key, calls, failed, truncated, outputBytes)
	if !ambiguous {
		return
	}
	metrics := target[key]
	metrics.AmbiguousCalls += calls
	if failed {
		metrics.AmbiguousFailedCalls++
	}
	if truncated {
		metrics.AmbiguousTruncatedCalls++
	}
	metrics.AmbiguousOutputBytes += outputBytes
	metrics.EstimatedAmbiguousOutputTokens = estimatedTokens(metrics.AmbiguousOutputBytes)
	target[key] = metrics
}

func recordOwnedOperationTask(
	target map[string]map[string]codexOwnedOperationMetrics,
	operation string,
	task string,
	ambiguous bool,
	calls int,
	failed bool,
	truncated bool,
	outputBytes int64,
) {
	if target[operation] == nil {
		target[operation] = map[string]codexOwnedOperationMetrics{}
	}
	metrics := target[operation][task]
	metrics.Calls += calls
	if ambiguous {
		metrics.AmbiguousCalls += calls
		if failed {
			metrics.AmbiguousFailedCalls++
		}
		if truncated {
			metrics.AmbiguousTruncatedCalls++
		}
		metrics.AmbiguousOutputBytes += outputBytes
		metrics.EstimatedAmbiguousOutputTokens = estimatedTokens(metrics.AmbiguousOutputBytes)
	} else {
		if failed {
			metrics.FailedCalls++
		}
		if truncated {
			metrics.TruncatedCalls++
		}
		metrics.OutputBytes += outputBytes
		metrics.EstimatedOutputTokens = estimatedTokens(metrics.OutputBytes)
	}
	target[operation][task] = metrics
}

type refusedEditCallKey struct {
	round int
	at    time.Time
}

// refusedEditCallSet holds apply_patch calls whose result was a refusal. The
// call precedes its result, so the edit trackers need this before the call.
type refusedEditCallSet map[refusedEditCallKey]int

// Only results up to the report cutoff count, as the index sees no later ones.
func refusedEditCalls(events []normalizedSessionEvent, until time.Time) refusedEditCallSet {
	refused := refusedEditCallSet{}
	for _, event := range events {
		if event.OccurredAt.After(until) {
			continue
		}
		if event.Kind == sessionEventToolOutput && event.ToolName == "apply_patch" &&
			knownToolRefusal(event.Refusal) != "" && !event.CallOccurredAt.IsZero() {
			refused[refusedEditCallKey{event.ToolRound, event.CallOccurredAt}]++
		}
	}
	return refused
}

// ponytail: parallel edits in one round share a key, so a refusal may skip a
// sibling edit's targets instead of its own; pair by call identity if the
// normalized model ever carries one.
func (refused refusedEditCallSet) consume(event normalizedSessionEvent) bool {
	if event.Kind != sessionEventToolCall || event.ToolName != "apply_patch" {
		return false
	}
	key := refusedEditCallKey{event.ToolRound, event.OccurredAt}
	if refused[key] == 0 {
		return false
	}
	refused[key]--
	return true
}

// contextProfileSession drops request-context samples from a token stream the
// rest of the accounting rejects, so the profile never measures it either.
func contextProfileSession(session normalizedSession, telemetryExcluded bool) normalizedSession {
	if !telemetryExcluded {
		return session
	}
	events := append([]normalizedSessionEvent(nil), session.Events...)
	for index := range events {
		if events[index].Kind == sessionEventToken {
			events[index].ContextTokens, events[index].ContextWindowTokens = 0, 0
		}
	}
	session.Events = events
	return session
}
