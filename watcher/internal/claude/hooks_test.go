package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"tmux-agent-inbox/internal/shared"
)

func sendClaudeEvent(t *testing.T, directory string, event claudeEvent) {
	t.Helper()
	if event.SessionID == "" {
		event.SessionID = "session-1"
	}
	event.Directory = "/repo"
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := Hook(directory, bytes.NewReader(data), "%1", os.Getpid()); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeLifecycle(t *testing.T) {
	directory := t.TempDir()
	panes := map[string][]string{"%1": {"work:2.1", "my project"}}
	check := func(status string, visible bool) shared.Row {
		t.Helper()
		item, err := claudeRow(directory, "%1", panes, visible)
		if err != nil || item == nil || item.Status != status {
			t.Fatalf("want %s, got %+v: %v", status, item, err)
		}
		return *item
	}
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionStart"})
	check("IDLE", false)
	sendClaudeEvent(t, directory, claudeEvent{Event: "UserPromptSubmit", Prompt: "Fix the build\nMore detail"})
	item := check("RUNNING", false)
	if item.Title != "Fix the build" || item.Agent != "claude" || item.ID != "claude:session-1:%1" || item.Target != "work:2.1" {
		t.Fatalf("incorrect Claude identity: %+v", item)
	}
	sendClaudeEvent(t, directory, claudeEvent{Event: "PermissionRequest", Tool: "Bash"})
	check("PERMISSION", true)
	sendClaudeEvent(t, directory, claudeEvent{Event: "PreToolUse", Tool: "AskUserQuestion", ToolID: "question-1"})
	check("PERMISSION", false)
	// Older PermissionRequest lacks tool_use_id, but completion has it.
	sendClaudeEvent(t, directory, claudeEvent{Event: "PostToolUse", Tool: "Bash", ToolID: "bash-1"})
	question := check("QUESTION", true)
	sendClaudeEvent(t, directory, claudeEvent{Event: "PostToolUse", Tool: "Read", ToolID: "other-tool"})
	if next := check("QUESTION", true); next.RequestIDs != question.RequestIDs || next.Since != question.Since {
		t.Fatal("an unrelated parallel tool or pane focus cleared/reset the question")
	}
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionStart", Source: "compact"})
	check("QUESTION", false)
	sendClaudeEvent(t, directory, claudeEvent{Event: "PostToolUse", Tool: "AskUserQuestion", ToolID: "question-1"})
	check("RUNNING", false)
	sendClaudeEvent(t, directory, claudeEvent{Event: "Stop", AgentID: "child"})
	check("RUNNING", false)
	sendClaudeEvent(t, directory, claudeEvent{Event: "Stop"})
	check("REVIEW", false)
	check("IDLE", true)
	check("IDLE", false)
	sendClaudeEvent(t, directory, claudeEvent{Event: "StopFailure"})
	check("ERROR", false)
	check("IDLE", true)
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionEnd"})
	if item, err := claudeRow(directory, "%1", panes, false); item != nil || err != nil {
		t.Fatalf("closed session retained: %+v, %v", item, err)
	}
}

func TestClaudePendingElicitations(t *testing.T) {
	state := claudeSession{Row: shared.Row{Status: "RUNNING"}}
	state.apply(claudeEvent{Event: "Elicitation", MCPServer: "server", ElicitationID: "one"}, 1)
	state.apply(claudeEvent{Event: "Elicitation", MCPServer: "server", ElicitationID: "two"}, 2)
	state.apply(claudeEvent{Event: "ElicitationResult", MCPServer: "server", ElicitationID: "one"}, 3)
	if state.Row.Status != "QUESTION" || len(state.Pending) != 1 {
		t.Fatal("answering one elicitation must not clear another")
	}
	state.apply(claudeEvent{Event: "UserPromptSubmit"}, 4)
	if state.Row.Status != "RUNNING" || len(state.Pending) != 0 {
		t.Fatal("a new turn must clear obsolete requests")
	}
	state.apply(claudeEvent{Event: "Notification", Notification: "idle_prompt"}, 5)
	if state.Row.Status != "REVIEW" {
		t.Fatal("idle notification must reconcile a missed stop")
	}
	state.apply(claudeEvent{Event: "PermissionRequest", Tool: "Bash"}, 6)
	state.apply(claudeEvent{Event: "Notification", Notification: "idle_prompt"}, 7)
	if state.Row.Status != "REVIEW" || len(state.Pending) != 0 {
		t.Fatal("idle notification must also clear a cancelled permission prompt")
	}
}

func TestClaudeRepeatedPermissions(t *testing.T) {
	state := claudeSession{Row: shared.Row{ID: "claude:session-1:%1", Status: "RUNNING"}}
	event := claudeEvent{Event: "PermissionRequest", Tool: "Bash"}
	state.apply(event, 1)
	previous := state.Row
	state.apply(event, 2)
	if len(shared.NewAlerts([]shared.Row{state.Row}, []shared.Row{previous})) != 0 {
		t.Fatal("a duplicate hook must not alert twice")
	}
	state.apply(claudeEvent{Event: "PostToolUse", Tool: "Bash", ToolID: "first"}, 3)
	state.apply(event, 4)
	if len(shared.NewAlerts([]shared.Row{state.Row}, []shared.Row{previous})) != 1 {
		t.Fatal("a new permission for the same tool must alert even between polls")
	}
}

func TestClaudeLastMessage(t *testing.T) {
	state := claudeSession{}
	state.apply(claudeEvent{Event: "SessionStart"}, 1)
	if state.Row.LastMessage != 0 {
		t.Fatal("opening a session is not a message")
	}
	state.apply(claudeEvent{Event: "UserPromptSubmit", Prompt: "hello"}, 2)
	state.apply(claudeEvent{Event: "PreToolUse", Tool: "Read"}, 3)
	state.apply(claudeEvent{Event: "PostToolUse", Tool: "Read"}, 4)
	state.apply(claudeEvent{Event: "Notification", Notification: "idle_prompt"}, 5)
	if state.Row.LastMessage != 2 {
		t.Fatal("tools and notifications must not reset the last prompt timestamp")
	}
	state.apply(claudeEvent{Event: "Stop", LastAssistantMessage: "done"}, 6)
	state.apply(claudeEvent{Event: "SessionStart", Source: "compact"}, 7)
	state.apply(claudeEvent{Event: "StopFailure"}, 8)
	if state.Row.LastMessage != 6 {
		t.Fatal("the last reply timestamp must survive metadata-only hooks")
	}
}

func TestClaudeOwnershipAndCleanup(t *testing.T) {
	directory := t.TempDir()
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionStart"})
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionStart", SessionID: "session-2"})
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionEnd"})
	panes := map[string][]string{"%1": {"work:2.1", "window"}}
	item, err := claudeRow(directory, "%1", panes, false)
	if err != nil || item == nil || item.ID != "claude:session-2:%1" {
		t.Fatalf("old session's shutdown removed its replacement: %+v, %v", item, err)
	}
	path := filepath.Join(directory, "claude", "%1.json")
	var state claudeSession
	if err := shared.ReadJSON(path, &state); err != nil {
		t.Fatal(err)
	}
	state.Row.Status = "REVIEW"
	state.Row.Updated = time.Now().Add(-25 * time.Hour).UnixMilli()
	if err := shared.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	item, err = claudeRow(directory, "%1", panes, false)
	if err != nil || item.Status != "IDLE" {
		t.Fatal("unacknowledged review must expire after 24 hours")
	}
	state.PID = -1
	if err := shared.WriteJSON(path, state); err != nil {
		t.Fatal(err)
	}
	item, err = claudeRow(directory, "%1", panes, false)
	if err != nil || item != nil {
		t.Fatal("dead processes must disappear even without SessionEnd")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("dead registration was not removed")
	}
	if _, err := lockClaude(directory, "../escape"); err == nil {
		t.Fatal("invalid pane escaped the registration directory")
	}
}

func TestParallelClaudeHooks(t *testing.T) {
	directory := t.TempDir()
	sendClaudeEvent(t, directory, claudeEvent{Event: "SessionStart"})
	var pending sync.WaitGroup
	for i := 0; i < 12; i++ {
		pending.Add(1)
		go func(i int) {
			defer pending.Done()
			sendClaudeEvent(t, directory, claudeEvent{Event: "PreToolUse", Tool: "AskUserQuestion", ToolID: strconv.Itoa(i)})
		}(i)
	}
	pending.Wait()
	var state claudeSession
	if err := shared.ReadJSON(filepath.Join(directory, "claude", "%1.json"), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Pending) != 12 {
		t.Fatalf("parallel hook updates were lost: %+v", state.Pending)
	}
}

func TestConfigureClaudePreservesSettings(t *testing.T) {
	executable := "/path with spaces/oc-tmux"
	path := filepath.Join(t.TempDir(), "settings.json")
	settings := map[string]any{
		"model": "keep-me", "permissions": map[string]any{"allow": []string{"Read"}},
		"hooks": map[string]any{"Stop": []any{map[string]any{
			"customField": true, "hooks": []any{map[string]any{"type": "command", "command": "existing-hook", "async": true}},
		}}},
	}
	if err := shared.WriteJSON(path, settings); err != nil {
		t.Fatal(err)
	}
	if err := Configure(executable, path); err != nil {
		t.Fatal(err)
	}
	var first, second map[string]any
	if err := shared.ReadJSON(path, &first); err != nil {
		t.Fatal(err)
	}
	if err := Configure(executable, path); err != nil {
		t.Fatal(err)
	}
	if err := shared.ReadJSON(path, &second); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) || first["model"] != "keep-me" {
		t.Fatal("installation must be idempotent and preserve unrelated settings")
	}
	groups := first["hooks"].(map[string]any)["Stop"].([]any)
	if len(groups) != 2 || groups[0].(map[string]any)["customField"] != true {
		t.Fatal("existing hooks were changed")
	}
}
