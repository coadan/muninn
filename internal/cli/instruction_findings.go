package cli

import "fmt"

const largeGuidanceArtifactBytes = 16 * 1024
const largeGuidanceArtifactTokens = largeGuidanceArtifactBytes / 4

func buildInstructionFindings(report codexSessionInsightsReport) []sessionFinding {
	var findings []sessionFinding
	if report.Instructions.RootEstimatedTokens >= largeGuidanceArtifactTokens {
		findings = append(findings, sessionFinding{
			Category: "instruction-footprint",
			Control:  "repository",
			Title:    "large always-on repository instruction footprint",
			Evidence: fmt.Sprintf("%s root instruction files total %s bytes (~%s tokens per session before provider/system context)",
				formatCodexCount(int64(report.Instructions.RootFiles)),
				formatCodexCount(report.Instructions.RootBytes),
				formatCodexCount(report.Instructions.RootEstimatedTokens),
			),
			Action:     "Keep behavioral and safety rules injected, but move stable command syntax and long reference examples behind repository help or bounded documentation surfaces.",
			Count:      report.Instructions.RootFiles,
			LastSeen:   report.GeneratedAt,
			Lever:      "instructions/docs",
			Confidence: "high",
			score:      620 + int(report.Instructions.RootEstimatedTokens/100),
		})
	}
	for _, file := range report.Instructions.Files {
		if file.Scope != "scoped" || file.EstimatedTokens < largeGuidanceArtifactTokens {
			continue
		}
		findings = append(findings, sessionFinding{
			Category:   "instruction-footprint",
			Control:    "repository",
			Title:      "large scoped repository instruction file: " + file.Path,
			Evidence:   fmt.Sprintf("this scoped instruction is %s bytes (~%s tokens whenever its scope applies)", formatCodexCount(file.Bytes), formatCodexCount(file.EstimatedTokens)),
			Action:     "Keep the scoped trigger, behavioral rules, and local invariants concise; move stable reference material and long examples behind exact documentation or skill routes.",
			Count:      int(file.EstimatedTokens),
			Target:     file.Path,
			LastSeen:   report.GeneratedAt,
			Lever:      "instructions/docs",
			Confidence: "high",
			Why:        "Scoped instructions are injected for every task in their subtree, whether or not each section is relevant.",
			score:      610 + int(file.EstimatedTokens/100),
		})
	}
	findings = append(findings, buildSkillFootprintFindings(report)...)
	findings = append(findings, buildSkillReloadFindings(report)...)
	return findings
}

func buildSkillFootprintFindings(report codexSessionInsightsReport) []sessionFinding {
	var findings []sessionFinding
	for id, metrics := range report.Summary.SkillLoads {
		if metrics.EstimatedTokens < largeGuidanceArtifactTokens {
			continue
		}
		findings = append(findings, sessionFinding{
			Category: "skill-footprint",
			Control:  "instructions",
			Title:    "large loaded skill instruction: " + id,
			Evidence: fmt.Sprintf(
				"the skill is ~%s tokens at analysis time and was loaded %s across %s",
				formatCodexCount(metrics.EstimatedTokens),
				formatCodexCountNoun(int64(metrics.Loads), "time"),
				formatCodexCountNoun(int64(metrics.Tasks), "task"),
			),
			Action:     "Keep the skill entry workflow and decision rules concise; move stable reference detail and long examples into focused files that the skill routes to only when needed.",
			Count:      int(metrics.EstimatedTokens),
			Sessions:   metrics.Tasks,
			Target:     id,
			LastSeen:   sessionFindingLastSeen(report, "skill-load", id),
			Lever:      "instructions/docs",
			Confidence: "high",
			Why:        "Conditional guidance avoids always-on cost, but a large skill still consumes substantial context on every matching task.",
			score:      610 + int(metrics.EstimatedTokens/100) + metrics.Tasks*10,
		})
	}
	return findings
}

func buildSkillReloadFindings(report codexSessionInsightsReport) []sessionFinding {
	var findings []sessionFinding
	for id, metrics := range report.Summary.SkillLoads {
		if metrics.Reloads < 3 || metrics.ReloadTasks < 3 {
			continue
		}
		confidence := "medium"
		if metrics.ReloadTasks >= 5 && metrics.ReloadTasks*2 >= metrics.Tasks {
			confidence = "high"
		}
		findings = append(findings, sessionFinding{
			Category: "skill-reload",
			Control:  "instructions",
			Title:    "skill instructions are repeatedly reloaded: " + id,
			Evidence: fmt.Sprintf(
				"%s loads across %s included %s redundant same-context reloads in %s (%d%% of loads, ~%s estimated tokens)",
				formatCodexCount(int64(metrics.Loads)),
				formatCodexCountNoun(int64(metrics.Tasks), "task"),
				formatCodexCount(int64(metrics.Reloads)),
				formatCodexCountNoun(int64(metrics.ReloadTasks), "task"),
				metrics.RedundantLoadPercent,
				formatCodexCount(metrics.EstimatedRedundantTokens),
			),
			Action:     "Keep the skill trigger concise and load this skill once per uninterrupted task context; remove guidance that causes agents to reopen SKILL.md before compaction, and route stable reference detail through focused follow-ups.",
			Count:      metrics.Reloads,
			Sessions:   metrics.ReloadTasks,
			Target:     id,
			LastSeen:   sessionFindingLastSeen(report, "skill-load", id),
			Lever:      "instructions/docs",
			Confidence: confidence,
			Why:        "Repeatedly loading the same conditional instructions adds context without changing the selected procedure.",
			score:      600 + metrics.ReloadTasks*20 + metrics.Reloads*5,
		})
	}
	return findings
}
