package cli

import (
	"bytes"
	"encoding/json"
)

// Claude Code writes every prompt that opens a turn as a user record: a
// person's message, a background task's notification, another session's
// message, a CI event from the desktop app, or a subagent's instructions.
// Newer transcripts label most of them with a structured origin kind; the
// rest are recognized by meta flags, the subagent marker, or the harness tag
// a string opens with. Prompt text is never decoded or kept.

var claudeHarnessTagOpeners = [][]byte{[]byte(`"<`), []byte(`"\u003c`)}

// claudeTurnTrigger returns the trigger label of a user record that opens a
// turn, or false when the record opens none (tool results, injected context,
// compaction summaries, local command echoes).
func claudeTurnTrigger(record claudeRecord) (string, bool) {
	if record.IsCompactSummary {
		return "", false
	}
	content := bytes.TrimSpace(record.Message.Content)
	if len(content) == 0 {
		return "", false
	}
	if content[0] == '[' {
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(content, &blocks) != nil {
			return "", false
		}
		for _, block := range blocks {
			if block.Type == "tool_result" {
				return "", false
			}
		}
	}
	switch claudeOriginKind(record.Origin) {
	case "human":
		return turnTriggerPerson, true
	case "task-notification":
		return turnTriggerBackgroundTask, true
	case "peer":
		// Claude Code marks every peer message isMeta, so origin is read
		// before the meta exclusion below, which covers origin-less records.
		return turnTriggerPeerSession, true
	case "":
		// Older transcripts and harness-injected records carry no origin.
	default:
		return turnTriggerHarness, true
	}
	if record.IsMeta {
		return "", false
	}
	switch claudeLeadingTag(content) {
	case "":
		if record.AgentID != "" {
			return turnTriggerAgent, true
		}
		return turnTriggerPerson, true
	case "ci-monitor-event":
		return turnTriggerCIEvent, true
	case "task-notification":
		return turnTriggerBackgroundTask, true
	case "command-name", "bash-input":
		return turnTriggerPerson, true
	case "system-reminder":
		return turnTriggerHarness, true
	case "local-command-caveat", "local-command-stdout":
		return "", false
	default:
		return turnTriggerUnclassified, true
	}
}

// claudeOriginKind reads only the kind of a record's origin object; any other
// field, such as a message body, is skipped by the decoder.
func claudeOriginKind(raw json.RawMessage) string {
	if len(raw) == 0 || raw[0] != '{' {
		return ""
	}
	var origin struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(raw, &origin) != nil {
		return ""
	}
	return origin.Kind
}

// claudeLeadingTag returns the name of the tag a JSON string value opens
// with, read from the raw bytes, or "" when it opens with anything else.
func claudeLeadingTag(content []byte) string {
	for _, opener := range claudeHarnessTagOpeners {
		rest, ok := bytes.CutPrefix(content, opener)
		if !ok {
			continue
		}
		end := 0
		for end < len(rest) && end < 64 && claudeTagNameByte(rest[end]) {
			end++
		}
		if end == 0 {
			return ""
		}
		return string(rest[:end])
	}
	return ""
}

func claudeTagNameByte(b byte) bool {
	return b == '-' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
