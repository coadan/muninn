package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

func writeAnalysisTextReport(w io.Writer, report codexSessionInsightsReport) error {
	s := report.Summary
	fmt.Fprintf(w, "Muninn analysis (%s | %s -> %s)\n", report.Provider, report.Since, report.GeneratedAt)
	fmt.Fprintf(
		w,
		"Sessions: %s (%s completed, %s incomplete) | Files: %s scanned (%s unreadable)\n",
		formatCodexCount(int64(s.Sessions)),
		formatCodexCount(int64(s.CompletedSessions)),
		formatCodexCount(int64(s.IncompleteSessions)),
		formatCodexCount(int64(s.FilesScanned)),
		formatCodexCount(int64(s.FilesUnreadable)),
	)
	fmt.Fprintf(
		w,
		"Tokens: %s fresh (%s total: %s uncached, %s cached, %s output) | Compactions: %s\n",
		formatCodexCount(s.FreshTokens),
		formatCodexCount(s.Tokens.TotalTokens),
		formatCodexCount(s.Tokens.UncachedInputTokens),
		formatCodexCount(s.Tokens.CachedInputTokens),
		formatCodexCount(s.Tokens.OutputTokens),
		formatCodexCount(int64(s.Compactions)),
	)
	fmt.Fprintf(
		w,
		"Tools: %s calls (%s failed, %s truncated) | Output: ~%s tokens (%s bytes)\n",
		formatCodexCount(int64(s.ToolCalls)),
		formatCodexCount(int64(s.FailedToolCalls)),
		formatCodexCount(int64(s.TruncatedToolCalls)),
		formatCodexCount(s.ToolOutputTokens),
		formatCodexCount(s.ToolOutputBytes),
	)
	if line := timeLedgerTextLine(s.TimeLedger); line != "" {
		fmt.Fprintln(w, line)
	}
	if report.Instructions.RootFiles > 0 || report.Instructions.ScopedFiles > 0 {
		fmt.Fprintf(
			w,
			"Instructions: %d root (~%s tokens), %d scoped (~%s tokens)\n",
			report.Instructions.RootFiles,
			formatCodexCount(report.Instructions.RootEstimatedTokens),
			report.Instructions.ScopedFiles,
			formatCodexCount(report.Instructions.ScopedEstimatedTokens),
		)
	}
	if report.Profiles.Available && len(report.Profiles.Profiles) > 0 {
		fmt.Fprintln(w, "\nProfiles:")
		for _, p := range report.Profiles.Profiles {
			effort := p.ReasoningEffort
			if effort == "" || effort == "(unknown)" {
				effort = "-"
			}
			fmt.Fprintf(
				w,
				"  - %s | %s (%s): %d sessions, %s fresh tokens, %d tool calls (%d failed)\n",
				p.AgentKind,
				p.Model,
				effort,
				p.Sessions,
				formatCodexCount(p.FreshTokens),
				p.ToolCalls,
				p.FailedCalls,
			)
		}
	}
	if report.Delegation.Available && report.Delegation.SubagentSessions > 0 {
		fmt.Fprintf(
			w,
			"\nDelegation: %d parents (%d delegating), %d subagents (%d linked, %.0f%% subagent fresh-token share)\n",
			report.Delegation.ParentSessions,
			report.Delegation.DelegatingParents,
			report.Delegation.SubagentSessions,
			report.Delegation.LinkedSubagents,
			report.Delegation.SubagentFreshTokenShare*100,
		)
	}
	if len(report.Interventions) == 0 {
		fmt.Fprintln(w, "\nInterventions: none")
		return nil
	}
	fmt.Fprintf(w, "\nInterventions (%d):\n", len(report.Interventions))
	limit := min(len(report.Interventions), compactInterventionLimit)
	for i := range limit {
		item := report.Interventions[i]
		fmt.Fprintf(
			w,
			"  %d. [%s/%s] %s (%s)\n     Evidence: %s\n     Action: %s\n",
			i+1,
			strings.ToUpper(item.Priority),
			item.Confidence,
			item.Title,
			item.PrimarySignal,
			item.Evidence,
			item.Action,
		)
	}
	if len(report.Interventions) > limit {
		fmt.Fprintf(w, "  ... %d more (use --details for full list)\n", len(report.Interventions)-limit)
	}
	return nil
}

func writeComparisonTextReport(w io.Writer, baseline, current codexSessionInsightsReport) error {
	payload := comparisonJSONPayload(baseline, current, false)
	fmt.Fprintf(
		w,
		"Muninn comparison (%s | %s vs current)\n",
		current.Provider,
		payload.BaselineLabel,
	)
	fmt.Fprintf(w, "Verdict: %s\n", payload.QualityVerdict)
	fmt.Fprintf(
		w,
		"Sessions: %d -> %d | Fresh tokens: %s -> %s | Tool calls: %d -> %d (failed %d -> %d)\n",
		baseline.Summary.Sessions,
		current.Summary.Sessions,
		formatCodexCount(baseline.Summary.FreshTokens),
		formatCodexCount(current.Summary.FreshTokens),
		baseline.Summary.ToolCalls,
		current.Summary.ToolCalls,
		baseline.Summary.FailedToolCalls,
		current.Summary.FailedToolCalls,
	)
	fmt.Fprintf(
		w,
		"Interventions: %d resolved, %d persistent, %d new\n",
		len(payload.InterventionTrend.Resolved),
		len(payload.InterventionTrend.Persistent),
		len(payload.InterventionTrend.New),
	)
	for _, item := range payload.InterventionTrend.New {
		fmt.Fprintf(w, "  + [NEW] %s (%s)\n", item.Title, item.PrimarySignal)
	}
	for _, item := range payload.InterventionTrend.Persistent {
		fmt.Fprintf(w, "  = [PERSISTENT] %s (%s)\n", item.Title, item.PrimarySignal)
	}
	for _, item := range payload.InterventionTrend.Resolved {
		fmt.Fprintf(w, "  - [RESOLVED] %s (%s)\n", item.Title, item.PrimarySignal)
	}
	return nil
}

// timeLedgerTextLine renders where session time went as shares of the span,
// with waiting split by what opened the next turn, largest first.
func timeLedgerTextLine(ledger timeLedgerMetrics) string {
	if ledger.SpanSeconds <= 0 {
		return ""
	}
	share := func(seconds int64) string {
		return fmt.Sprintf("%.0f%%", 100*float64(seconds)/float64(ledger.SpanSeconds))
	}
	waiting := int64(0)
	triggers := make([]string, 0, len(ledger.WaitingSeconds))
	for trigger, seconds := range ledger.WaitingSeconds {
		waiting += seconds
		triggers = append(triggers, trigger)
	}
	sort.Slice(triggers, func(i, j int) bool {
		if ledger.WaitingSeconds[triggers[i]] != ledger.WaitingSeconds[triggers[j]] {
			return ledger.WaitingSeconds[triggers[i]] > ledger.WaitingSeconds[triggers[j]]
		}
		return triggers[i] < triggers[j]
	})
	parts := make([]string, 0, len(triggers))
	for _, trigger := range triggers {
		parts = append(parts, trigger+" "+share(ledger.WaitingSeconds[trigger]))
	}
	line := fmt.Sprintf(
		"Time: %.1fh span | model %s | tool %s | waiting %s",
		float64(ledger.SpanSeconds)/3600, share(ledger.ModelSeconds), share(ledger.ToolSeconds), share(waiting),
	)
	if len(parts) > 0 {
		line += " (" + strings.Join(parts, ", ") + ")"
	}
	if ledger.OtherRepositorySeconds > 0 {
		line += " | other repositories " + share(ledger.OtherRepositorySeconds)
	}
	return line + fmt.Sprintf(" | away %s (gaps over %s)", share(ledger.AwaySeconds), formatDurationSeconds(ledger.AwayThresholdSeconds))
}
