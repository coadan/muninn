package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var antigravityNonZeroExitPattern = regexp.MustCompile(`(?im)^command exited with code\s+[1-9][0-9]*\.?$`)
var antigravityExitCodeOnePattern = regexp.MustCompile(`(?im)^command exited with code\s+1\.?$`)
var antigravityBackgroundTaskIDPattern = regexp.MustCompile(`(?i)background task with task id:\s*([^\s]+)`)
var antigravitySystemTaskFinishedPattern = regexp.MustCompile(`Task id "([^"]+)" finished with result:\s*`)

type antigravityTranscriptStep struct {
	StepIndex       int                   `json:"step_index"`
	Source          string                `json:"source"`
	Type            string                `json:"type"`
	Status          string                `json:"status"`
	CreatedAt       string                `json:"created_at"`
	Model           string                `json:"model"`
	InputTokens     int64                 `json:"input_tokens"`
	CacheReadTokens int64                 `json:"cache_read_tokens"`
	OutputTokens    int64                 `json:"output_tokens"`
	ToolCalls       []antigravityToolCall `json:"tool_calls"`
	Content         string                `json:"content"`
	Error           string                `json:"error"`
	TruncatedFields []string              `json:"truncated_fields"`
}

type antigravityToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type indexedAntigravityDescriptor struct {
	codexToolCallDescriptor
	OccurredAt                    time.Time
	ToolRound                     int
	SelectorDigests               []string
	CommandCandidates             []ownedCommandInvocation
	OwnedOperations               []string
	OperationAttributionAmbiguous bool
	WorkingDirectories            []string
}

func parseAntigravityNormalizedSession(path string) (normalizedSession, error) {
	file, err := os.Open(path)
	if err != nil {
		return normalizedSession{}, err
	}
	defer file.Close()

	session := normalizedSession{Provider: "antigravity", SourcePath: path}
	if summary, ok := loadAntigravityConversationSummary(path); ok {
		session.CWD = summary.WorkspacePath
		meta := antigravityMetadataFromSummary(summary)
		session.AgentKind = meta.AgentKind
		session.LineageKey = meta.LineageKey
		session.ParentLineageKey = meta.ParentLineageKey
		session.SpawnStatus = meta.SpawnStatus
	} else if id := antigravityConversationIDFromPath(path); id != "" {
		session.LineageKey = ownershipSelectorDigest("provider-thread", id)
	}

	var pendingCalls []indexedAntigravityDescriptor
	backgroundTasks := map[string]indexedAntigravityDescriptor{}
	var cumulativeTokens normalizedTokenUsage
	toolRound := 0
	sequence := 0
	var lastCompaction time.Time
	fallbackCWD := ""

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var step antigravityTranscriptStep
		if err := json.Unmarshal(line, &step); err != nil {
			continue
		}
		timestamp, err := time.Parse(time.RFC3339Nano, step.CreatedAt)
		if err != nil {
			continue
		}
		if session.Model == "" && strings.TrimSpace(step.Model) != "" {
			session.Model, session.ReasoningEffort = parseAntigravityModelEffort(step.Model)
		}

		switch step.Type {
		case "SYSTEM_MESSAGE":
			if taskID, resultBody, ok := parseAntigravitySystemTaskCompletion(step.Content); ok {
				if descriptor, tracked := backgroundTasks[taskID]; tracked {
					delete(backgroundTasks, taskID)
					failed := antigravityToolOutputFailed("DONE", "", resultBody, descriptor.Name)
					var diagnostic *normalizedDiagnosticObservation
					if isHeimdalReportInvocation(descriptor.CommandCandidates) {
						diagnostic = parseHeimdalDiagnosticObservation(resultBody)
					}
					reason := ""
					failureContext := ""
					if failed {
						reason = antigravityToolFailureReason("", resultBody, descriptor.codexToolCallDescriptor)
						failureContext = codexFailureContextLabel(descriptor.codexToolCallDescriptor)
					}
					sequence++
					session.Events = append(session.Events, normalizedSessionEvent{
						Sequence:                      sequence,
						OccurredAt:                    timestamp,
						Kind:                          sessionEventToolOutput,
						ToolName:                      descriptor.Name,
						Family:                        descriptor.Family,
						Shape:                         descriptor.Shape,
						ToolRound:                     descriptor.ToolRound,
						CallOccurredAt:                descriptor.OccurredAt,
						Failed:                        failed,
						Truncated:                     antigravityToolOutputTruncated(resultBody, step.TruncatedFields),
						OutputBytes:                   int64(len([]byte(resultBody))),
						FailureReason:                 reason,
						FailureContext:                failureContext,
						SelectorDigests:               descriptor.SelectorDigests,
						CommandCandidates:             descriptor.CommandCandidates,
						OwnedOperations:               descriptor.OwnedOperations,
						OperationAttributionAmbiguous: descriptor.OperationAttributionAmbiguous,
						OperationContinues:            false,
						Diagnostic:                    diagnostic,
						WorkingDirectories:            descriptor.WorkingDirectories,
					})
				}
			}

		case "CHECKPOINT":
			if step.InputTokens > 0 || step.CacheReadTokens > 0 || step.OutputTokens > 0 {
				appendAntigravityTokenUsage(&session, &sequence, &cumulativeTokens, timestamp, step)
			}
			appendNormalizedCompaction(&session, &sequence, &lastCompaction, timestamp)
			pendingCalls = nil

		case "PLANNER_RESPONSE":
			pendingCalls = nil
			if step.InputTokens > 0 || step.CacheReadTokens > 0 || step.OutputTokens > 0 {
				appendAntigravityTokenUsage(&session, &sequence, &cumulativeTokens, timestamp, step)
			}
			if len(step.ToolCalls) == 0 {
				if strings.EqualFold(step.Status, "DONE") {
					sequence++
					session.Events = append(session.Events, normalizedSessionEvent{
						Sequence:   sequence,
						OccurredAt: timestamp,
						Kind:       sessionEventComplete,
					})
				}
				continue
			}
			toolRound++
			for _, tc := range step.ToolCalls {
				name := strings.TrimSpace(tc.Name)
				if name == "" {
					name = "(unknown)"
				}
				descriptor, event, firstAbsPath := buildAntigravityToolCallEvent(
					name,
					tc.Args,
					timestamp,
					toolRound,
					session.CWD,
					backgroundTasks,
				)
				if fallbackCWD == "" && firstAbsPath != "" {
					fallbackCWD = filepath.Dir(firstAbsPath)
				}
				sequence++
				event.Sequence = sequence
				session.Events = append(session.Events, event)
				pendingCalls = append(pendingCalls, descriptor)
			}

		case "GENERIC":
			if len(pendingCalls) == 0 {
				continue
			}
			descriptor := pendingCalls[0]
			pendingCalls = pendingCalls[1:]

			createdAt, completedAt, body := parseAntigravityGenericContent(step.Content)
			callAt := descriptor.OccurredAt
			if !createdAt.IsZero() {
				callAt = createdAt
			}
			outputAt := timestamp
			if !completedAt.IsZero() {
				outputAt = completedAt
			}

			continues := strings.EqualFold(step.Status, "RUNNING") &&
				(isShellExecTool(descriptor.Name) || isContinuationPollTool(descriptor.Name))
			if taskID := antigravityBackgroundTaskID(body); taskID != "" &&
				(isShellExecTool(descriptor.Name) || isContinuationPollTool(descriptor.Name)) {
				continues = true
				if descriptor.Family != "" || len(descriptor.CommandCandidates) > 0 {
					backgroundTasks[taskID] = descriptor
				}
			}

			failed := antigravityToolOutputFailed(step.Status, step.Error, body, descriptor.Name)
			var diagnostic *normalizedDiagnosticObservation
			if isHeimdalReportInvocation(descriptor.CommandCandidates) {
				diagnostic = parseHeimdalDiagnosticObservation(body)
			}
			reason := ""
			failureContext := ""
			if failed {
				reason = antigravityToolFailureReason(step.Error, body, descriptor.codexToolCallDescriptor)
				failureContext = codexFailureContextLabel(descriptor.codexToolCallDescriptor)
			}

			sequence++
			session.Events = append(session.Events, normalizedSessionEvent{
				Sequence:                      sequence,
				OccurredAt:                    outputAt,
				Kind:                          sessionEventToolOutput,
				ToolName:                      descriptor.Name,
				Family:                        descriptor.Family,
				Shape:                         descriptor.Shape,
				ToolRound:                     descriptor.ToolRound,
				CallOccurredAt:                callAt,
				Failed:                        failed,
				Truncated:                     antigravityToolOutputTruncated(body, step.TruncatedFields),
				OutputBytes:                   int64(len([]byte(body))),
				FailureReason:                 reason,
				FailureContext:                failureContext,
				SelectorDigests:               descriptor.SelectorDigests,
				CommandCandidates:             descriptor.CommandCandidates,
				OwnedOperations:               descriptor.OwnedOperations,
				OperationAttributionAmbiguous: descriptor.OperationAttributionAmbiguous,
				OperationContinues:            continues,
				Diagnostic:                    diagnostic,
				WorkingDirectories:            descriptor.WorkingDirectories,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return normalizedSession{}, err
	}
	if session.CWD == "" && fallbackCWD != "" {
		session.CWD = fallbackCWD
	}
	return session, nil
}

func appendAntigravityTokenUsage(
	session *normalizedSession,
	sequence *int,
	cumulative *normalizedTokenUsage,
	timestamp time.Time,
	step antigravityTranscriptStep,
) {
	stepInput := step.InputTokens + step.CacheReadTokens
	cumulative.InputTokens += stepInput
	cumulative.CachedInputTokens += step.CacheReadTokens
	cumulative.UncachedInputTokens += step.InputTokens
	cumulative.OutputTokens += step.OutputTokens
	cumulative.TotalTokens += stepInput + step.OutputTokens

	*sequence++
	session.Events = append(session.Events, normalizedSessionEvent{
		Sequence:   *sequence,
		OccurredAt: timestamp,
		Kind:       sessionEventToken,
		Tokens:     *cumulative,
	})
}

func buildAntigravityToolCallEvent(
	name string,
	rawArgs json.RawMessage,
	timestamp time.Time,
	toolRound int,
	sessionCWD string,
	backgroundTasks map[string]indexedAntigravityDescriptor,
) (indexedAntigravityDescriptor, normalizedSessionEvent, string) {
	lowerName := strings.ToLower(name)
	descriptor := indexedAntigravityDescriptor{
		codexToolCallDescriptor: codexToolCallDescriptor{Name: name},
		OccurredAt:              timestamp,
		ToolRound:               toolRound,
		SelectorDigests:         []string{ownershipSelectorDigest("tool", name)},
	}
	var targetCandidates []string
	var guidanceArtifacts []normalizedGuidanceArtifact
	var inlineBytes int64
	firstAbsPath := ""
	continuation := false

	switch lowerName {
	case "run_command":
		var args struct {
			CommandLine string `json:"CommandLine"`
		}
		if json.Unmarshal(rawArgs, &args) == nil && strings.TrimSpace(args.CommandLine) != "" {
			commands := []string{args.CommandLine}
			descriptor.Family, descriptor.Shape, descriptor.First, descriptor.Last = shellCommandDetails(commands)
			descriptor.SelectorDigests = selectorDigestsFromCommands(name, commands)
			descriptor.CommandCandidates = commandInvocationsFromCommands(commands)
			descriptor.OperationAttributionAmbiguous = len(descriptor.CommandCandidates) > 1
			targetCandidates = readTargetCandidatesFromCommands(commands)
			guidanceArtifacts = codexGuidanceArtifacts(targetCandidates, sessionCWD)
			if len(args.CommandLine) >= 2048 {
				inlineBytes = int64(len(args.CommandLine))
			}
		}

	case "read_file":
		var args struct {
			Path string `json:"Path"`
		}
		if json.Unmarshal(rawArgs, &args) == nil && strings.TrimSpace(args.Path) != "" {
			path := strings.TrimSpace(args.Path)
			targetCandidates = []string{path}
			guidanceArtifacts = codexGuidanceArtifacts(targetCandidates, sessionCWD)
			if filepath.IsAbs(path) {
				firstAbsPath = path
			}
		}
		descriptor.Family = "file reads"
		descriptor.First = "file reads"
		descriptor.Last = "file reads"

	case "edit_file", "write_file":
		var args struct {
			Path string `json:"Path"`
		}
		if json.Unmarshal(rawArgs, &args) == nil && strings.TrimSpace(args.Path) != "" {
			path := strings.TrimSpace(args.Path)
			targetCandidates = []string{path}
			if filepath.IsAbs(path) {
				firstAbsPath = path
			}
		}

	case "manage_task":
		var args struct {
			Action string `json:"Action"`
			TaskID string `json:"TaskId"`
		}
		if json.Unmarshal(rawArgs, &args) == nil && strings.TrimSpace(args.TaskID) != "" {
			action := strings.ToLower(strings.TrimSpace(args.Action))
			if action == "status" || action == "send_input" {
				if tracked, ok := backgroundTasks[strings.TrimSpace(args.TaskID)]; ok {
					continuation = true
					descriptor = tracked
					descriptor.Name = name
					descriptor.OccurredAt = timestamp
					descriptor.ToolRound = toolRound
					descriptor.First = ""
					descriptor.Last = ""
				}
			}
		}
	}

	event := normalizedSessionEvent{
		OccurredAt:                    timestamp,
		Kind:                          sessionEventToolCall,
		ToolName:                      name,
		Family:                        descriptor.Family,
		Shape:                         descriptor.Shape,
		FirstFamily:                   descriptor.First,
		LastFamily:                    descriptor.Last,
		ToolRound:                     toolRound,
		SelectorDigests:               descriptor.SelectorDigests,
		CommandCandidates:             descriptor.CommandCandidates,
		OwnedOperations:               descriptor.OwnedOperations,
		OperationAttributionAmbiguous: descriptor.OperationAttributionAmbiguous,
		TargetCandidates:              targetCandidates,
		GuidanceArtifacts:             guidanceArtifacts,
		InlineBytes:                   inlineBytes,
		WorkingDirectories:            descriptor.WorkingDirectories,
	}
	if continuation {
		event.FirstFamily = ""
		event.LastFamily = ""
		event.GuidanceArtifacts = nil
	}
	return descriptor, event, firstAbsPath
}

func selectorDigestsFromCommands(toolName string, commands []string) []string {
	digests := []string{ownershipSelectorDigest("tool", toolName)}
	for _, command := range commands {
		for _, segment := range codexShellCommandSegments(command) {
			for _, executable := range codexShellExecutables(segment) {
				digests = appendUniqueString(digests, ownershipSelectorDigest("exec", executable))
			}
			for _, token := range segment {
				for _, match := range shellCommandSubstitutionExecutablePattern.FindAllStringSubmatch(token, -1) {
					if len(match) > 1 {
						digests = appendUniqueString(digests, ownershipSelectorDigest("exec", filepath.Base(match[1])))
					}
				}
			}
		}
	}
	return digests
}

func commandInvocationsFromCommands(commands []string) []ownedCommandInvocation {
	var invocations []ownedCommandInvocation
	for _, command := range commands {
		invocations = append(invocations, commandInvocations(command)...)
		for _, match := range shellCommandSubstitutionPattern.FindAllStringSubmatch(command, -1) {
			if len(match) > 1 {
				invocations = append(invocations, commandInvocations(match[1])...)
			}
		}
	}
	return invocations
}

func parseAntigravityGenericContent(content string) (time.Time, time.Time, string) {
	var createdAt, completedAt time.Time
	rest := content
	for {
		line, after, hasNewline := strings.Cut(rest, "\n")
		trimmed := strings.TrimSpace(line)
		if value, ok := strings.CutPrefix(trimmed, "Created At:"); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value)); err == nil && createdAt.IsZero() {
				createdAt = parsed
			}
			if !hasNewline {
				rest = ""
				break
			}
			rest = after
			continue
		}
		if value, ok := strings.CutPrefix(trimmed, "Completed At:"); ok {
			if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value)); err == nil && completedAt.IsZero() {
				completedAt = parsed
			}
			if !hasNewline {
				rest = ""
				break
			}
			rest = after
			continue
		}
		break
	}
	return createdAt, completedAt, rest
}

func antigravityBackgroundTaskID(body string) string {
	match := antigravityBackgroundTaskIDPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return ""
	}
	return strings.TrimSpace(match[1])
}

func parseAntigravitySystemTaskCompletion(content string) (string, string, bool) {
	loc := antigravitySystemTaskFinishedPattern.FindStringSubmatchIndex(content)
	if len(loc) != 4 {
		return "", "", false
	}
	taskID := strings.TrimSpace(content[loc[2]:loc[3]])
	if taskID == "" {
		return "", "", false
	}
	body := strings.TrimSpace(content[loc[1]:])
	if end := strings.Index(body, "</SYSTEM_MESSAGE>"); end >= 0 {
		body = strings.TrimSpace(body[:end])
	}
	return taskID, body, true
}

func antigravityToolOutputTruncated(body string, truncatedFields []string) bool {
	if slices.Contains(truncatedFields, "content") {
		return true
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "the tool's output was truncated") ||
		strings.Contains(lower, "output was truncated") ||
		codexToolOutputTruncated(body)
}

func antigravityToolOutputFailed(status, errText, body, toolName string) bool {
	if strings.EqualFold(strings.TrimSpace(status), "ERROR") || strings.TrimSpace(errText) != "" {
		return true
	}
	preview := body
	if len(preview) > 8192 {
		preview = preview[:8192]
	}
	if strings.EqualFold(strings.TrimSpace(toolName), "run_command") {
		if antigravityNonZeroExitPattern.MatchString(preview) {
			return true
		}
		return codexToolOutputFailed(preview, "exec_command")
	}
	return codexToolOutputFailed(preview, toolName)
}

func antigravityToolFailureReason(errText, body string, descriptor codexToolCallDescriptor) string {
	combined := strings.TrimSpace(errText)
	if combined != "" && body != "" {
		combined += "\n" + body
	} else if combined == "" {
		combined = body
	}
	lower := strings.ToLower(combined)
	switch {
	case strings.Contains(lower, "target content not found"):
		return "edit target mismatch"
	case strings.Contains(lower, "file does not exist"):
		return "missing path or fixture"
	}
	reason := codexToolFailureReasonForDescriptor(combined, descriptor)
	if reason == "other non-zero exit" && antigravityExitCodeOnePattern.MatchString(combined) &&
		(descriptor.Family == "search" || strings.Contains(descriptor.Shape, "search")) {
		return "search no match"
	}
	return reason
}
