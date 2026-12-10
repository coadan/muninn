package cli

import (
	"fmt"
	"strings"
	"testing"
)

func claudeFixtureUserRecord(second int, content any, extra map[string]any) map[string]any {
	fields := map[string]any{"message": map[string]any{"role": "user", "content": content}}
	for key, value := range extra {
		fields[key] = value
	}
	return claudeFixtureRecord("user", second, fields)
}

func TestClaudeTurnOpenersAreLabelledWithoutKeepingPromptText(t *testing.T) {
	const secret = "SENTINEL_TURN_PROMPT_TEXT"
	records := []any{
		claudeFixtureUserRecord(0, secret, map[string]any{"origin": map[string]any{"kind": "human"}, "uuid": "u1"}),
		// A resumed transcript repeats the record that opened a turn.
		claudeFixtureUserRecord(0, secret, map[string]any{"origin": map[string]any{"kind": "human"}, "uuid": "u1"}),
		claudeFixtureUserRecord(1, "<ci-monitor-event>"+secret+"</ci-monitor-event>", nil),
		claudeFixtureUserRecord(2, "<task-notification>"+secret+"</task-notification>",
			map[string]any{"origin": map[string]any{"kind": "task-notification"}}),
		claudeFixtureUserRecord(3, secret, map[string]any{
			"isMeta": true, "origin": map[string]any{"kind": "peer", "body": secret},
		}),
		claudeFixtureUserRecord(4, "<system-reminder>"+secret+"</system-reminder>", nil),
		claudeFixtureUserRecord(5, secret, nil), // a person's prompt before origins existed
		claudeFixtureUserRecord(6, "<command-name>/"+secret+"</command-name>", nil),
		claudeFixtureUserRecord(7, "<some-new-tag>"+secret, nil),
		claudeFixtureUserRecord(8, secret, map[string]any{"origin": map[string]any{"kind": "some-new-kind"}}),
		claudeFixtureUserRecord(9, secret, map[string]any{"origin": secret}), // not an object
		// Records that open no turn.
		claudeFixtureUserRecord(10, secret, map[string]any{"isMeta": true}),
		claudeFixtureUserRecord(11, secret, map[string]any{"isCompactSummary": true}),
		claudeFixtureUserRecord(12, "<local-command-stdout>"+secret, nil),
		claudeFixtureToolResult(13, "t1", false, secret),
	}
	path := writeClaudeSessionFixture(t, t.TempDir(), "turns", records)
	session, err := parseClaudeNormalizedSession(path)
	if err != nil {
		t.Fatal(err)
	}
	var triggers []string
	for _, event := range session.Events {
		if event.Kind == sessionEventTurnStart {
			triggers = append(triggers, event.TurnTrigger)
		}
	}
	want := "person ci-event background-task peer-session harness person person unclassified harness person"
	if got := strings.Join(triggers, " "); got != want {
		t.Fatalf("triggers=%s\nwant     %s", got, want)
	}
	if strings.Contains(fmt.Sprintf("%#v", session), secret) {
		t.Fatal("normalized session kept prompt text")
	}
}

func TestClaudeSubagentPromptOpensAnAgentTurn(t *testing.T) {
	path := writeClaudeSessionFixture(t, t.TempDir(), "agent-a1", []any{
		claudeFixtureUserRecord(0, "do the work", map[string]any{"agentId": "a1", "isSidechain": true}),
	})
	session, err := parseClaudeNormalizedSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(session.Events) != 1 || session.Events[0].TurnTrigger != turnTriggerAgent {
		t.Fatalf("events=%#v", session.Events)
	}
}
