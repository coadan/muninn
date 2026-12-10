package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"time"
)

type codexToolCallDescriptor struct {
	Name   string
	Family string
	Shape  string
	Active bool
	First  string
	Last   string
}

type codexRolloutEnvelope struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexRolloutPayload struct {
	Type           string `json:"type"`
	ID             string `json:"id"`
	ParentThreadID string `json:"parent_thread_id"`
	CWD            string `json:"cwd"`
	CallID         string `json:"call_id"`
	Name           string `json:"name"`
	Namespace      string `json:"namespace"`
	Arguments      string `json:"arguments"`
	Input          string `json:"input"`
	// TurnAttribution is read only to tell whether another agent started a
	// turn; the path itself is never kept.
	TurnAttribution struct {
		InitiatingAgentPath json.RawMessage `json:"initiating_agent_path"`
	} `json:"turn_attribution"`
	Info struct {
		LastTokenUsage *struct {
			InputTokens int64 `json:"input_tokens"`
		} `json:"last_token_usage"`
		ModelContextWindow int64 `json:"model_context_window"`
		TotalTokenUsage    struct {
			InputTokens       int64 `json:"input_tokens"`
			CachedInputTokens int64 `json:"cached_input_tokens"`
			OutputTokens      int64 `json:"output_tokens"`
			ReasoningTokens   int64 `json:"reasoning_output_tokens"`
			TotalTokens       int64 `json:"total_tokens"`
		} `json:"total_token_usage"`
	} `json:"info"`
	Output json.RawMessage `json:"output"`
}

type indexedCodexDescriptor struct {
	codexToolCallDescriptor
	OccurredAt                    time.Time
	ToolRound                     int
	SelectorDigests               []string
	CommandCandidates             []ownedCommandInvocation
	OwnedOperations               []string
	OperationAttributionAmbiguous bool
	EmitsSessionMarker            bool
	ConcurrentBatch               bool
	ConcurrentBatchSize           int
	NestedToolContext             string
	WorkingDirectories            []string
}

func codexRolloutLineNeeded(line []byte) bool {
	return bytes.Contains(line, []byte(`"type":"session_meta"`)) ||
		bytes.Contains(line, []byte(`"type":"compacted"`)) ||
		bytes.Contains(line, []byte(`"type":"context_compacted"`)) ||
		bytes.Contains(line, []byte(`"type":"token_count"`)) ||
		bytes.Contains(line, []byte(`"type":"task_started"`)) ||
		bytes.Contains(line, []byte(`"type":"task_complete"`)) ||
		bytes.Contains(line, []byte(`"type":"task_completed"`)) ||
		bytes.Contains(line, []byte(`"type":"function_call"`)) ||
		bytes.Contains(line, []byte(`"type":"function_call_output"`)) ||
		bytes.Contains(line, []byte(`"type":"custom_tool_call"`)) ||
		bytes.Contains(line, []byte(`"type":"custom_tool_call_output"`))
}

func parseCodexNormalizedSession(path string) (normalizedSession, error) {
	file, err := os.Open(path)
	if err != nil {
		return normalizedSession{}, err
	}
	defer file.Close()

	session := normalizedSession{Provider: "codex", SourcePath: path}
	callDescriptors := map[string]indexedCodexDescriptor{}
	execSessions := map[string]indexedCodexDescriptor{}
	execCells := map[string]indexedCodexDescriptor{}
	toolRound := 0
	sequence := 0
	var lastCompaction time.Time
	var lastContextInputTotal int64
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 64*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !codexRolloutLineNeeded(line) {
			continue
		}
		var envelope codexRolloutEnvelope
		if err := json.Unmarshal(line, &envelope); err != nil {
			continue
		}
		timestamp, err := time.Parse(time.RFC3339Nano, envelope.Timestamp)
		if err != nil {
			continue
		}
		var payload codexRolloutPayload
		if len(envelope.Payload) > 0 {
			_ = json.Unmarshal(envelope.Payload, &payload)
		}
		switch envelope.Type {
		case "compacted":
			appendNormalizedCompaction(&session, &sequence, &lastCompaction, timestamp)
		case "session_meta":
			applyCodexSessionMeta(&session, payload)
		case "event_msg":
			switch payload.Type {
			case "task_started":
				sequence++
				session.Events = append(session.Events, normalizedSessionEvent{
					Sequence:    sequence,
					OccurredAt:  timestamp,
					Kind:        sessionEventTurnStart,
					TurnTrigger: codexTurnTrigger(payload),
				})
			case "task_complete", "task_completed":
				sequence++
				session.Events = append(session.Events, normalizedSessionEvent{
					Sequence:   sequence,
					OccurredAt: timestamp,
					Kind:       sessionEventComplete,
				})
			case "context_compacted":
				appendNormalizedCompaction(&session, &sequence, &lastCompaction, timestamp)
			case "token_count":
				usage := normalizedTokenUsage{
					InputTokens:       payload.Info.TotalTokenUsage.InputTokens,
					CachedInputTokens: payload.Info.TotalTokenUsage.CachedInputTokens,
					OutputTokens:      payload.Info.TotalTokenUsage.OutputTokens,
					ReasoningTokens:   payload.Info.TotalTokenUsage.ReasoningTokens,
					TotalTokens:       payload.Info.TotalTokenUsage.TotalTokens,
				}
				usage.UncachedInputTokens = usage.InputTokens - usage.CachedInputTokens
				if usage.UncachedInputTokens < 0 {
					usage.UncachedInputTokens = 0
				}
				sequence++
				contextTokens, contextWindow := int64(0), int64(0)
				if last := payload.Info.LastTokenUsage; last != nil && last.InputTokens > 0 &&
					usage.InputTokens > 0 && usage.InputTokens != lastContextInputTotal {
					// Token-count notifications can repeat unchanged usage. Only
					// advancing request input contributes a context observation.
					contextTokens = last.InputTokens
					contextWindow = max(int64(0), payload.Info.ModelContextWindow)
					lastContextInputTotal = usage.InputTokens
				}
				session.Events = append(session.Events, normalizedSessionEvent{
					Sequence:      sequence,
					OccurredAt:    timestamp,
					Kind:          sessionEventToken,
					Tokens:        usage,
					ContextTokens: contextTokens, ContextWindowTokens: contextWindow,
				})
			}
		case "response_item":
			switch payload.Type {
			case "function_call", "custom_tool_call":
				toolRound++
				rawName := strings.TrimSpace(payload.Name)
				// Codex sends an MCP tool's server as "namespace": "mcp__<server>"
				// beside a plain name; join them into the shared MCP form so the
				// name is digested and cannot pass for a built-in tool. Any other
				// namespace is ignored, so it can never reach a stored name.
				if namespace := strings.TrimSpace(payload.Namespace); rawName != "" &&
					strings.HasPrefix(strings.ToLower(namespace), "mcp__") {
					rawName = strings.TrimSuffix(namespace, "__") + "__" + rawName
				}
				if rawName == "" {
					rawName = "(unknown)"
				}
				name := normalizedToolName(rawName)
				concurrentBatchSize := codexConcurrentToolBatchSize(name, payload.Input)
				readTargetCandidates := codexReadTargetCandidates(name, payload.Arguments, payload.Input)
				descriptor := indexedCodexDescriptor{
					codexToolCallDescriptor: codexToolCallDescriptor{Name: name},
					OccurredAt:              timestamp,
					ToolRound:               toolRound,
					SelectorDigests:         codexSelectorDigests(rawName, payload.Arguments, payload.Input),
					CommandCandidates:       codexCommandInvocations(name, payload.Arguments, payload.Input),
					EmitsSessionMarker:      codexEmitsExplicitSessionMarker(name, payload.Input),
					ConcurrentBatch:         concurrentBatchSize > 0,
					ConcurrentBatchSize:     concurrentBatchSize,
					NestedToolContext:       codexNestedToolContext(name, payload.Input),
					WorkingDirectories:      codexToolWorkingDirectories(name, payload.Arguments, payload.Input),
				}
				guidanceDirectories := append(append([]string{}, descriptor.WorkingDirectories...), session.CWD)
				guidanceArtifacts := codexGuidanceArtifacts(readTargetCandidates, guidanceDirectories...)
				if len(guidanceArtifacts) > 0 && guidanceReadStatusUnconfirmed(name, payload.Arguments, payload.Input) {
					for i := range guidanceArtifacts {
						guidanceArtifacts[i].OutcomeUnconfirmed = true
					}
				}
				descriptor.OperationAttributionAmbiguous = len(descriptor.CommandCandidates) > 1
				continuation := false
				if reference, ok := codexNestedContinuationReference(name, payload.Input); ok {
					continuation = true
					continuationToolContext := descriptor.NestedToolContext
					if reference.Type == "session" {
						descriptor = execSessions[reference.ID]
					} else {
						descriptor = execCells[strings.ToLower(reference.ID)]
					}
					descriptor.Name = name
					descriptor.OccurredAt = timestamp
					descriptor.NestedToolContext = continuationToolContext
					descriptor.First = ""
					descriptor.Last = ""
				}
				readSearch := false
				if descriptor.Family == "" {
					descriptor.Family, descriptor.Shape, descriptor.First, descriptor.Last = codexShellCommandDetails(name, payload.Arguments, payload.Input)
					readSearch = codexShellCommandReadsOrSearches(name, payload.Arguments, payload.Input)
				}
				if descriptor.Family == "" {
					if continuationType, continuationID := codexContinuationID(name, payload.Arguments); continuationID != "" {
						continuation = true
						if continuationType == "session" {
							descriptor = execSessions[continuationID]
						} else {
							descriptor = execCells[continuationID]
						}
						descriptor.Name = name
						descriptor.OccurredAt = timestamp
						descriptor.First = ""
						descriptor.Last = ""
					}
				}
				sequence++
				event := normalizedSessionEvent{
					Sequence:                      sequence,
					OccurredAt:                    timestamp,
					Kind:                          sessionEventToolCall,
					ToolName:                      name,
					Family:                        descriptor.Family,
					Shape:                         descriptor.Shape,
					ReadSearch:                    readSearch && !continuation,
					NestedToolContext:             descriptor.NestedToolContext,
					FirstFamily:                   descriptor.First,
					LastFamily:                    descriptor.Last,
					ToolRound:                     toolRound,
					SelectorDigests:               descriptor.SelectorDigests,
					CommandCandidates:             descriptor.CommandCandidates,
					OwnedOperations:               descriptor.OwnedOperations,
					OperationAttributionAmbiguous: descriptor.OperationAttributionAmbiguous,
					ConcurrentBatch:               descriptor.ConcurrentBatch,
					ConcurrentBatchSize:           descriptor.ConcurrentBatchSize,
					TargetCandidates: append(
						readTargetCandidates,
						codexEditTargetCandidates(name, payload.Input)...,
					),
					GuidanceArtifacts:  guidanceArtifacts,
					InlineBytes:        codexInlineOrchestrationBytes(name, payload.Arguments, payload.Input),
					WorkingDirectories: descriptor.WorkingDirectories,
				}
				event.InlineFileEdit = event.InlineBytes > 0 && codexInlineFileEdit(name, payload.Arguments, payload.Input)
				if continuation {
					event.FirstFamily = ""
					event.LastFamily = ""
					event.GuidanceArtifacts = nil
				}
				session.Events = append(session.Events, event)
				if payload.CallID != "" {
					callDescriptors[payload.CallID] = descriptor
				}
			case "function_call_output", "custom_tool_call_output":
				text, statusText, byteCount := codexToolOutputText(payload.Output)
				descriptor := callDescriptors[payload.CallID]
				statusText = codexShellOutputStatusText(payload.Output, statusText, descriptor.Name)
				var continuationReferences []codexContinuationReference
				if descriptor.Family != "" {
					continuationReferences = codexToolContinuationReferences(payload.Output)
					if descriptor.EmitsSessionMarker {
						continuationReferences = append(
							continuationReferences,
							codexExplicitSessionMarkerReferences(payload.Output)...,
						)
					}
				}
				failed := codexToolOutputFailed(statusText, descriptor.Name)
				var diagnostic *normalizedDiagnosticObservation
				if isHeimdalReportInvocation(descriptor.CommandCandidates) {
					diagnostic = parseHeimdalDiagnosticObservation(text)
				}
				reason := ""
				context := ""
				if failed {
					reason = codexToolFailureReasonForDescriptor(text, descriptor.codexToolCallDescriptor)
					context = codexFailureContextLabel(descriptor.codexToolCallDescriptor)
				}
				sequence++
				session.Events = append(session.Events, normalizedSessionEvent{
					Sequence:                      sequence,
					OccurredAt:                    timestamp,
					Kind:                          sessionEventToolOutput,
					ToolName:                      descriptor.Name,
					Family:                        descriptor.Family,
					Shape:                         descriptor.Shape,
					NestedToolContext:             descriptor.NestedToolContext,
					ToolRound:                     descriptor.ToolRound,
					CallOccurredAt:                descriptor.OccurredAt,
					Failed:                        failed,
					GuidanceReadSucceeded:         !failed && codexGuidanceReadSucceeded(statusText, descriptor.Name),
					Truncated:                     codexToolOutputTruncated(text),
					OutputBytes:                   byteCount,
					FailureReason:                 reason,
					FailureContext:                context,
					SelectorDigests:               descriptor.SelectorDigests,
					CommandCandidates:             descriptor.CommandCandidates,
					OwnedOperations:               descriptor.OwnedOperations,
					OperationAttributionAmbiguous: descriptor.OperationAttributionAmbiguous,
					OperationContinues:            len(continuationReferences) > 0,
					ConcurrentBatch:               descriptor.ConcurrentBatch,
					ConcurrentBatchSize:           descriptor.ConcurrentBatchSize,
					Diagnostic:                    diagnostic,
					WorkingDirectories:            descriptor.WorkingDirectories,
				})
				if descriptor.Family != "" {
					for _, reference := range continuationReferences {
						if reference.Type == "session" {
							execSessions[reference.ID] = descriptor
						} else {
							execCells[strings.ToLower(reference.ID)] = descriptor
						}
					}
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return normalizedSession{}, err
	}
	return session, nil
}

func applyCodexSessionMeta(session *normalizedSession, payload codexRolloutPayload) {
	if session == nil {
		return
	}
	if payload.CWD != "" {
		session.CWD = payload.CWD
	}
	if payload.ID != "" {
		session.LineageKey = ownershipSelectorDigest("provider-thread", payload.ID)
	}
	if payload.ParentThreadID != "" {
		session.AgentKind = "subagent"
		session.ParentLineageKey = ownershipSelectorDigest("provider-thread", payload.ParentThreadID)
	}
}

func appendNormalizedCompaction(session *normalizedSession, sequence *int, last *time.Time, timestamp time.Time) {
	if !last.IsZero() {
		delta := timestamp.Sub(*last)
		if delta >= -5*time.Second && delta <= 5*time.Second {
			return
		}
	}
	*sequence++
	session.Events = append(session.Events, normalizedSessionEvent{
		Sequence:   *sequence,
		OccurredAt: timestamp,
		Kind:       sessionEventCompaction,
	})
	*last = timestamp
}

// codexTurnTrigger labels a Codex turn. A rollout says when another agent
// started a turn; it does not say whether a person or an automation started
// the others, so those stay unclassified.
func codexTurnTrigger(payload codexRolloutPayload) string {
	path := bytes.TrimSpace(payload.TurnAttribution.InitiatingAgentPath)
	if len(path) > 0 && !bytes.Equal(path, []byte("null")) && !bytes.Equal(path, []byte(`""`)) {
		return turnTriggerAgent
	}
	return turnTriggerUnclassified
}
