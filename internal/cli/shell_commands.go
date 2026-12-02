package cli

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var codexNestedCommandStartPattern = regexp.MustCompile(`(?:^|[,{]\s*)(?:"cmd"|'cmd'|cmd)\s*:\s*`)

func codexShellCommandFamily(toolName, arguments, input string) string {
	family, _ := codexShellCommandAnalysis(toolName, arguments, input)
	return family
}

func codexShellCommandAnalysis(toolName, arguments, input string) (string, string) {
	family, shape, _, _ := codexShellCommandDetails(toolName, arguments, input)
	return family, shape
}

func codexShellCommandDetails(toolName, arguments, input string) (string, string, string, string) {
	return shellCommandDetails(codexShellCommands(toolName, arguments, input))
}

func shellCommandDetails(commands []string) (string, string, string, string) {
	if len(commands) == 0 {
		return "", "", "", ""
	}
	var sequence []string
	var transitionSequence []string
	families := make(map[string]struct{})
	for _, command := range commands {
		for _, segment := range codexShellCommandSegments(command) {
			for _, family := range codexShellSegmentFamilySequence(segment) {
				families[family] = struct{}{}
				if len(sequence) == 0 || sequence[len(sequence)-1] != family {
					sequence = append(sequence, family)
				}
			}
			for _, transition := range codexShellSegmentTransitionSequence(segment) {
				if len(transitionSequence) == 0 || transitionSequence[len(transitionSequence)-1] != transition {
					transitionSequence = append(transitionSequence, transition)
				}
			}
		}
	}
	family := codexCombinedShellFamily(families)
	first := ""
	last := ""
	if len(transitionSequence) > 0 {
		first = transitionSequence[0]
		last = transitionSequence[len(transitionSequence)-1]
	}
	if family != "mixed shell" {
		return family, "", first, last
	}
	const maxShapeFamilies = 5
	if len(sequence) > maxShapeFamilies {
		sequence = append(append([]string(nil), sequence[:maxShapeFamilies]...), "additional families")
	}
	return family, strings.Join(sequence, " -> "), first, last
}

func codexShellCommands(toolName, arguments, input string) []string {
	normalizedName := strings.ToLower(strings.TrimSpace(toolName))
	if normalizedName != "exec" && normalizedName != "exec_command" {
		return nil
	}
	var commands []string
	if normalizedName == "exec_command" {
		var decoded struct {
			Command string `json:"cmd"`
		}
		if json.Unmarshal([]byte(arguments), &decoded) == nil && decoded.Command != "" {
			commands = append(commands, decoded.Command)
		} else {
			commands = append(commands, arguments)
		}
	} else {
		commands = codexNestedCommands(input)
		if len(commands) == 0 {
			if strings.Contains(input, "tools.") {
				return nil
			}
			commands = append(commands, input)
		}
	}
	return commands
}

func codexNestedCommands(input string) []string {
	var commands []string
	for _, location := range codexNestedCommandStartPattern.FindAllStringIndex(input, -1) {
		if command, _, ok := codexJavaScriptString(input, location[1]); ok {
			commands = append(commands, command)
		}
	}
	return commands
}

func codexJavaScriptString(input string, start int) (string, int, bool) {
	if start >= len(input) || (input[start] != '"' && input[start] != '\'' && input[start] != '`') {
		return "", start, false
	}
	quote := input[start]
	var decoded strings.Builder
	for index := start + 1; index < len(input); index++ {
		current := input[index]
		if current == quote {
			return decoded.String(), index + 1, true
		}
		if current != '\\' {
			decoded.WriteByte(current)
			continue
		}
		index++
		if index >= len(input) {
			return "", start, false
		}
		escaped := input[index]
		switch escaped {
		case '\n':
			continue
		case 'n':
			decoded.WriteByte('\n')
		case 'r':
			decoded.WriteByte('\r')
		case 't':
			decoded.WriteByte('\t')
		case 'b':
			decoded.WriteByte('\b')
		case 'f':
			decoded.WriteByte('\f')
		case 'v':
			decoded.WriteByte('\v')
		case 'x', 'u':
			digits := 2
			if escaped == 'u' {
				digits = 4
			}
			if index+digits >= len(input) {
				return "", start, false
			}
			value, err := strconv.ParseUint(input[index+1:index+1+digits], 16, 32)
			if err != nil {
				return "", start, false
			}
			decoded.WriteRune(rune(value))
			index += digits
		default:
			decoded.WriteByte(escaped)
		}
	}
	return "", start, false
}

func codexShellSegmentsFamily(segments [][]string) string {
	families := make(map[string]struct{})
	for _, segment := range segments {
		if family := codexShellSegmentFamily(segment); family != "" {
			families[family] = struct{}{}
		}
	}
	return codexCombinedShellFamily(families)
}

func codexShellSegmentFamilySequence(tokens []string) []string {
	return codexShellSegmentSequence(tokens, false)
}

func codexShellSegmentTransitionSequence(tokens []string) []string {
	return codexShellSegmentSequence(tokens, true)
}

func codexShellSegmentSequence(tokens []string, detailedGit bool) []string {
	for len(tokens) > 0 && codexShellAssignment(tokens[0]) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return nil
	}
	executable := strings.ToLower(filepath.Base(tokens[0]))
	if executable == "env" || executable == "command" || executable == "time" || executable == "sudo" {
		return codexShellSegmentSequence(tokens[1:], detailedGit)
	}
	if executable == "bash" || executable == "zsh" || executable == "sh" {
		for index := 1; index < len(tokens); index++ {
			token := tokens[index]
			if token == "--" || token == "-" || !strings.HasPrefix(token, "-") {
				break
			}
			if !strings.HasPrefix(token, "--") && strings.Contains(strings.TrimPrefix(token, "-"), "c") && index+1 < len(tokens) {
				var sequence []string
				for _, segment := range codexShellCommandSegments(tokens[index+1]) {
					sequence = append(sequence, codexShellSegmentSequence(segment, detailedGit)...)
				}
				return sequence
			}
		}
		return []string{"other shell"}
	}
	if detailedGit && executable == "git" {
		lowerTokens := make([]string, len(tokens))
		for index, token := range tokens {
			lowerTokens[index] = strings.ToLower(token)
		}
		switch codexGitSubcommand(lowerTokens[1:]) {
		case "status":
			return []string{"git inspect/status"}
		case "diff":
			return []string{"git inspect/diff"}
		case "log", "show":
			return []string{"git inspect/history"}
		case "branch", "rev-parse", "rev-list", "merge-base":
			return []string{"git inspect/refs"}
		case "ls-files", "grep":
			return []string{"git inspect/search"}
		}
	}
	if family := codexShellSegmentFamily(tokens); family != "" {
		return []string{family}
	}
	return nil
}

func codexCombinedShellFamily(families map[string]struct{}) string {
	if len(families) == 0 {
		return "other shell"
	}
	if len(families) > 1 {
		return "mixed shell"
	}
	for family := range families {
		return family
	}
	return "other shell"
}

var shellHeredocStartPattern = regexp.MustCompile(`<<-?\s*(?:'([^']+)'|"([^"]+)"|([A-Za-z_][A-Za-z0-9_]*))`)

func stripShellHeredocBodies(command string) string {
	if !strings.Contains(command, "<<") || !strings.Contains(command, "\n") {
		return command
	}
	lines := strings.Split(command, "\n")
	out := make([]string, 0, len(lines))
	var pendingDelimiters []string
	for _, line := range lines {
		if len(pendingDelimiters) > 0 {
			if strings.TrimSpace(line) == pendingDelimiters[0] {
				pendingDelimiters = pendingDelimiters[1:]
			}
			continue
		}
		out = append(out, line)
		for _, match := range shellHeredocStartPattern.FindAllStringSubmatch(line, -1) {
			for _, group := range match[1:] {
				if group != "" {
					pendingDelimiters = append(pendingDelimiters, group)
					break
				}
			}
		}
	}
	return strings.Join(out, "\n")
}

func codexShellCommandSegments(command string) [][]string {
	command = stripShellHeredocBodies(command)
	var segments [][]string
	var tokens []string
	var token strings.Builder
	var quote rune
	escaped := false
	flushToken := func() {
		if token.Len() > 0 {
			tokens = append(tokens, token.String())
			token.Reset()
		}
	}
	flushSegment := func() {
		flushToken()
		if len(tokens) > 0 {
			segments = append(segments, tokens)
			tokens = nil
		}
	}
	for _, current := range command {
		if escaped {
			token.WriteRune(current)
			escaped = false
			continue
		}
		if current == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if current == quote {
				quote = 0
			} else {
				token.WriteRune(current)
			}
			continue
		}
		switch current {
		case '\'', '"', '`':
			quote = current
		case ' ', '\t', '\r':
			flushToken()
		case '\n', ';', '|', '&':
			flushSegment()
		default:
			token.WriteRune(current)
		}
	}
	if escaped {
		token.WriteByte('\\')
	}
	flushSegment()
	return segments
}

// standaloneForegroundCommandTokens rejects executable shell expressions while
// retaining punctuation and newlines inside literal quoted arguments.
func standaloneForegroundCommandTokens(command string) []string {
	command = strings.TrimSpace(command)
	var quote byte
	escaped := false
	for i := 0; i < len(command); i++ {
		current := command[i]
		if escaped {
			escaped = false
			continue
		}
		if quote == '\'' {
			if current == quote {
				quote = 0
			}
			continue
		}
		if current == '\\' {
			escaped = true
			continue
		}
		if current == '`' || current == '$' && i+1 < len(command) && command[i+1] == '(' {
			return nil
		}
		if quote == '"' {
			if current == quote {
				quote = 0
			}
			continue
		}
		if strings.ContainsRune(";&|\n\r<>()", rune(current)) {
			return nil
		}
		if current == '\'' || current == '"' {
			quote = current
		}
	}
	if quote != 0 || escaped {
		return nil
	}
	segments := codexShellCommandSegments(command)
	if len(segments) != 1 {
		return nil
	}
	return segments[0]
}

func codexShellSegmentFamily(tokens []string) string {
	for len(tokens) > 0 && codexShellAssignment(tokens[0]) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 {
		return ""
	}
	executable := strings.ToLower(filepath.Base(tokens[0]))
	if executable == "env" || executable == "command" || executable == "time" || executable == "sudo" {
		return codexShellSegmentFamily(tokens[1:])
	}
	if executable == "bash" || executable == "zsh" || executable == "sh" {
		for index := 1; index < len(tokens); index++ {
			token := tokens[index]
			if token == "--" || token == "-" || !strings.HasPrefix(token, "-") {
				break
			}
			if !strings.HasPrefix(token, "--") && strings.Contains(strings.TrimPrefix(token, "-"), "c") && index+1 < len(tokens) {
				return codexShellSegmentsFamily(codexShellCommandSegments(tokens[index+1]))
			}
		}
		return "other shell"
	}
	lowerTokens := make([]string, len(tokens))
	for index, token := range tokens {
		lowerTokens[index] = strings.ToLower(token)
	}
	switch executable {
	case "rg", "grep", "egrep", "fgrep":
		if executable == "rg" && len(lowerTokens) > 1 && lowerTokens[1] == "--files" {
			return "file reads"
		}
		return "search"
	case "sed", "head", "tail", "cat", "find", "tree", "wc", "ls":
		return "file reads"
	case "git":
		subcommand := codexGitSubcommand(lowerTokens[1:])
		switch subcommand {
		case "push":
			return "delivery"
		case "revert":
			return "revert"
		case "diff", "status", "log", "show", "branch", "rev-parse", "rev-list", "merge-base", "ls-files", "grep":
			return "git inspect"
		}
	case "go":
		if len(lowerTokens) > 1 {
			if lowerTokens[1] == "test" {
				return "tests"
			}
			if lowerTokens[1] == "vet" || lowerTokens[1] == "build" {
				return "build, lint, or install"
			}
		}
	case "clj", "clojure", "lein", "bb":
		for _, token := range lowerTokens[1:] {
			if strings.Contains(token, "test") {
				return "tests"
			}
		}
	case "pytest":
		return "tests"
	case "node", "deno", "bun":
		for _, token := range lowerTokens[1:] {
			if token == "-e" || token == "--eval" || token == "-p" || token == "--print" || token == "-" || strings.HasPrefix(token, "<<") {
				return "inline runtime"
			}
		}
		if len(lowerTokens) >= 3 && filepath.Base(lowerTokens[1]) == "workbench.mjs" && lowerTokens[2] == "review" {
			return "review"
		}
	case "python", "python3", "ruby":
		for _, token := range lowerTokens[1:] {
			if token == "-c" || token == "-e" || token == "-" || strings.HasPrefix(token, "<<") {
				return "inline runtime"
			}
		}
	case "sqlite3", "psql", "duckdb":
		return "database query CLI"
	case "spacetime":
		for _, token := range lowerTokens[1:] {
			if token == "sql" {
				return "database query CLI"
			}
		}
	case "cargo":
		if len(lowerTokens) > 1 && lowerTokens[1] == "test" {
			return "tests"
		}
		if len(lowerTokens) > 1 && (lowerTokens[1] == "build" || lowerTokens[1] == "clippy") {
			return "build, lint, or install"
		}
	case "npm":
		if len(lowerTokens) > 1 && lowerTokens[1] == "test" {
			return "tests"
		}
		if len(lowerTokens) > 2 && lowerTokens[1] == "run" && (lowerTokens[2] == "build" || lowerTokens[2] == "lint") {
			return "build, lint, or install"
		}
	case "make":
		if len(lowerTokens) > 1 && (lowerTokens[1] == "install" || lowerTokens[1] == "build") {
			return "build, lint, or install"
		}
	case "codex":
		if len(lowerTokens) > 1 && lowerTokens[1] == "review" {
			return "review"
		}
	case "clj-kondo", "golangci-lint":
		return "build, lint, or install"
	case "heimdal", "playwright", "playwright-cli":
		if len(lowerTokens) > 1 && executable == "heimdal" && lowerTokens[1] == "run" {
			return "tests"
		}
		return "browser QA"
	case "bwb":
		for index, token := range lowerTokens {
			if token == "inspect" && index > 0 {
				return "bounded task inspect"
			}
			if token == "test" || token == "integration" {
				return "tests"
			}
		}
		return "other bwb task"
	}
	return "other shell"
}

func codexShellAssignment(token string) bool {
	name, _, found := strings.Cut(token, "=")
	if !found || name == "" {
		return false
	}
	for index, current := range name {
		if !(current == '_' || current >= 'a' && current <= 'z' || current >= 'A' && current <= 'Z' || index > 0 && current >= '0' && current <= '9') {
			return false
		}
	}
	return true
}

func codexGitSubcommand(tokens []string) string {
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		if token == "-c" || token == "-C" {
			index++
			continue
		}
		if strings.HasPrefix(token, "-") {
			continue
		}
		return token
	}
	return ""
}

// codexShellCommandReadsOrSearches reports whether any step of a shell call
// reads files or searches, independent of the bounded Shape label.
func codexShellCommandReadsOrSearches(toolName, arguments, input string) bool {
	for _, command := range codexShellCommands(toolName, arguments, input) {
		for _, segment := range codexShellCommandSegments(command) {
			for _, family := range codexShellSegmentFamilySequence(segment) {
				if family == "search" || family == "file reads" {
					return true
				}
			}
		}
	}
	return false
}
