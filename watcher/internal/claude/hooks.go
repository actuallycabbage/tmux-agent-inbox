package claude

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tmux-agent-inbox/internal/shared"
)

type claudeEvent struct {
	SessionID            string `json:"session_id"`
	Event                string `json:"hook_event_name"`
	Directory            string `json:"cwd"`
	NewDirectory         string `json:"new_cwd"`
	Source               string `json:"source"`
	Prompt               string `json:"prompt"`
	LastAssistantMessage string `json:"last_assistant_message"`
	Tool                 string `json:"tool_name"`
	ToolID               string `json:"tool_use_id"`
	Notification         string `json:"notification_type"`
	AgentID              string `json:"agent_id"`
	MCPServer            string `json:"mcp_server_name"`
	ElicitationID        string `json:"elicitation_id"`
}

type claudeSession struct {
	SessionID string                   `json:"sessionID"`
	PID       int                      `json:"pid"`
	Row       shared.Row               `json:"row"`
	Pending   map[string]claudeRequest `json:"pending,omitempty"`
}

type claudeRequest struct {
	Status  string `json:"status"`
	Created int64  `json:"created"`
}

var claudeID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var paneID = regexp.MustCompile(`^%[0-9]+$`)

// Hooks for parallel tool calls and the watcher's read acknowledgement all
// update the same registration. Keep the flock inode even after SessionEnd.
func lockClaude(directory, pane string) (*os.File, error) {
	if !paneID.MatchString(pane) {
		return nil, errors.New("invalid Claude tmux pane")
	}
	directory = filepath.Join(directory, "claude")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(directory, pane+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func Hook(directory string, input io.Reader, pane string, pid int) error {
	var event claudeEvent
	if err := json.NewDecoder(input).Decode(&event); err != nil {
		return err
	}
	if event.Event == "CwdChanged" {
		event.Directory = event.NewDirectory
	}
	if !claudeID.MatchString(event.SessionID) || !filepath.IsAbs(event.Directory) {
		return errors.New("invalid Claude session ID or directory")
	}
	switch event.Event {
	case "SessionStart", "SessionEnd", "CwdChanged", "UserPromptSubmit", "Stop", "StopFailure":
		// Subagent completion must not mark the main conversation as finished.
		if event.AgentID != "" {
			return nil
		}
	case "PreToolUse", "PermissionRequest", "PostToolUse", "PostToolUseFailure", "Notification", "Elicitation", "ElicitationResult":
	default:
		return nil
	}
	lock, err := lockClaude(directory, pane)
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(directory, "claude", pane+".json")
	var state claudeSession
	if err := shared.ReadJSON(path, &state); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A late shutdown/tool hook from an older CLI must not replace a newer
	// session in the same pane. The installer uses exec so PPID is the CLI.
	if state.PID != 0 && (state.PID != pid || state.SessionID != event.SessionID) && event.Event != "SessionStart" {
		return nil
	}
	if event.Event == "SessionEnd" {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	now := time.Now().UnixMilli()
	if state.PID != pid || state.SessionID != event.SessionID {
		state = claudeSession{
			SessionID: event.SessionID, PID: pid,
			Row: shared.Row{ID: "claude:" + event.SessionID + ":" + pane, Agent: "claude", Pane: pane,
				Title: filepath.Base(event.Directory), Status: "IDLE", Since: now},
		}
	}
	state.apply(event, now)
	return shared.WriteJSON(path, state)
}

func (state *claudeSession) apply(event claudeEvent, now int64) {
	before := state.Row
	// A subagent may be working in its own isolated worktree.
	if event.AgentID == "" {
		state.Row.Directory = event.Directory
	}
	if event.Event == "CwdChanged" {
		return
	}
	if state.Pending == nil {
		state.Pending = make(map[string]claudeRequest)
	}
	key := event.ToolID
	if key == "" {
		// Older PermissionRequest events omit tool_use_id. PostToolUse still
		// carries the tool name, which is the best available correlation key.
		key = event.Tool
	}
	switch event.Event {
	case "SessionStart":
		if event.Source != "compact" {
			clear(state.Pending)
			state.Row.Status = "IDLE"
		}
	case "UserPromptSubmit":
		clear(state.Pending)
		state.Row.Status = "RUNNING"
		state.Row.LastMessage = now
		if title, _, _ := strings.Cut(strings.TrimSpace(event.Prompt), "\n"); title != "" {
			runes := []rune(shared.Clean(title))
			state.Row.Title = string(runes[:min(100, len(runes))])
		}
	case "PreToolUse", "PermissionRequest":
		delete(state.Pending, "notification")
		state.Row.Status = "RUNNING"
		if event.Tool == "AskUserQuestion" {
			state.waitFor(key, "QUESTION")
		} else if event.Event == "PermissionRequest" || event.Tool == "ExitPlanMode" {
			state.waitFor(key, "PERMISSION")
		}
	case "PostToolUse", "PostToolUseFailure":
		delete(state.Pending, event.ToolID)
		delete(state.Pending, event.Tool)
		delete(state.Pending, "notification")
		state.Row.Status = "RUNNING"
	case "Elicitation", "ElicitationResult":
		key = "mcp:" + event.MCPServer + ":" + event.ElicitationID
		state.Row.Status = "RUNNING"
		if event.Event == "Elicitation" {
			state.waitFor(key, "QUESTION")
		} else {
			delete(state.Pending, key)
		}
	case "Stop", "StopFailure":
		clear(state.Pending)
		state.Row.Status = "REVIEW"
		// Claude's hooks have no message timestamp. Record prompt/reply delivery,
		// rather than tool activity, notifications or review acknowledgement.
		if event.LastAssistantMessage != "" {
			state.Row.LastMessage = now
		}
		if event.Event == "StopFailure" {
			state.Row.Status = "ERROR"
		}
	case "Notification":
		switch event.Notification {
		case "permission_prompt":
			if len(state.Pending) == 0 {
				state.waitFor("notification", "PERMISSION")
			}
		case "idle_prompt":
			// This notification means Claude has finished and is waiting for a
			// new prompt, so it also reconciles a cancelled question/approval.
			if state.Row.Status == "RUNNING" || shared.Waiting(state.Row) {
				clear(state.Pending)
				state.Row.Status = "REVIEW"
			}
		}
	}
	var requests []string
	for id, request := range state.Pending {
		requests = append(requests, id+":"+strconv.FormatInt(request.Created, 10))
		if request.Status == "PERMISSION" || state.Row.Status != "PERMISSION" {
			state.Row.Status = request.Status
		}
	}
	sort.Strings(requests)
	state.Row.RequestIDs = strings.Join(requests, ",")
	state.Row.Updated = now
	if state.Row.Status != before.Status || state.Row.RequestIDs != before.RequestIDs {
		state.Row.Since = now
	}
}

func (state *claudeSession) waitFor(key, status string) {
	request, exists := state.Pending[key]
	if !exists {
		// PermissionRequest may have only a tool name, which repeats across
		// requests. Distinguish a new approval even if it arrives between polls.
		request.Created = time.Now().UnixNano()
	}
	request.Status = status
	state.Pending[key] = request
}

func WorkingDirectory(directory, pane string) (string, error) {
	if !paneID.MatchString(pane) {
		return "", errors.New("invalid Claude tmux pane")
	}
	var state claudeSession
	if err := shared.ReadJSON(filepath.Join(directory, "claude", pane+".json"), &state); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	if !shared.Alive(state.PID) {
		return "", nil
	}
	return state.Row.Directory, nil
}

func Rows(directory string, tmux func(...string) (string, error), panes map[string][]string) ([]shared.Row, error) {
	files, err := os.ReadDir(filepath.Join(directory, "claude"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	clients, err := tmux("list-clients", "-F", "#{pane_id}")
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool)
	for _, pane := range strings.Split(clients, "\n") {
		visible[pane] = true
	}
	var rows []shared.Row
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		pane := strings.TrimSuffix(file.Name(), ".json")
		entry, err := claudeRow(directory, pane, panes, visible[pane])
		if err != nil {
			return nil, err
		}
		if entry != nil {
			rows = append(rows, *entry)
		}
	}
	return rows, nil
}

func claudeRow(directory, pane string, panes map[string][]string, visible bool) (*shared.Row, error) {
	lock, err := lockClaude(directory, pane)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	path := filepath.Join(directory, "claude", pane+".json")
	var state claudeSession
	if err := shared.ReadJSON(path, &state); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	location, exists := panes[pane]
	// Hooks do not heartbeat, and SessionEnd cannot run after SIGKILL. Process
	// liveness plus tmux's non-reused pane IDs keep crashed CLIs out of the inbox.
	if !exists || !shared.Alive(state.PID) {
		return nil, os.Remove(path)
	}
	if state.Row.Status == "REVIEW" || state.Row.Status == "ERROR" {
		now := time.Now().UnixMilli()
		// Claude has no viewed timestamp. An attached client's selected pane
		// acknowledges completion; it never acknowledges pending user input.
		if visible || now-state.Row.Updated >= (24*time.Hour).Milliseconds() {
			state.Row.Status, state.Row.Since = "IDLE", now
			if err := shared.WriteJSON(path, state); err != nil {
				return nil, err
			}
		}
	}
	state.Row.Target, state.Row.Window = location[0], location[1]
	return &state.Row, nil
}

func Jump(directory string, tmux func(...string) (string, error), item shared.Row, client string) error {
	if !paneID.MatchString(item.Pane) {
		return errors.New("invalid Claude tmux pane")
	}
	var state claudeSession
	if err := shared.ReadJSON(filepath.Join(directory, "claude", item.Pane+".json"), &state); err != nil {
		return err
	}
	if state.Row.ID != item.ID || !shared.Alive(state.PID) {
		return errors.New("the Claude session has closed; refresh the inbox")
	}
	_, err := tmux("switch-client", "-c", client, "-t", item.Pane)
	return err
}
