package opencode

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"tmux-agent-inbox/internal/shared"
)

const (
	bridgeTTL  = 20 * time.Second
	shellDelay = 30 * time.Second
)

type location struct {
	Directory string `json:"directory"`
}

type session struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	ParentID string   `json:"parentID"`
	Outcome  string   `json:"outcome"`
	Location location `json:"location"`
	Time     struct {
		Updated int64 `json:"updated"`
		Idle    int64 `json:"idle"`
		Viewed  int64 `json:"viewed"`
	} `json:"time"`
}

type request struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
}

type shell struct {
	Status   string `json:"status"`
	Metadata struct {
		SessionID string `json:"sessionID"`
	} `json:"metadata"`
	Time struct {
		Started int64 `json:"started"`
	} `json:"time"`
}

type bridge struct {
	Token    string   `json:"token"`
	PID      int      `json:"pid"`
	Pane     string   `json:"pane"`
	Server   string   `json:"server"`
	Sessions []string `json:"sessions"`
	Current  string   `json:"current"`
	Updated  int64    `json:"updated"`
	Target   string   `json:"target,omitempty"`
	Window   string   `json:"window,omitempty"`
}

func serverKey(info serverInfo) string {
	urls := append([]string{}, info.URLs...)
	sort.Strings(urls)
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	// Match JSON.stringify in the embedded plugin, including URLs with '&'.
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode([]any{info.PID, urls})
	return strings.TrimSuffix(buffer.String(), "\n")
}

func ownerFor(item session, sessions map[string]session, bridges []bridge) *bridge {
	visited := make(map[string]bool)
	for current := item; current.ID != "" && !visited[current.ID]; current = sessions[current.ParentID] {
		visited[current.ID] = true
		var first, visible *bridge
		for i := range bridges {
			candidate := &bridges[i]
			for _, id := range candidate.Sessions {
				if id != current.ID {
					continue
				}
				if candidate.Current == item.ID {
					return candidate
				}
				if first == nil {
					first = candidate
				}
				if visible == nil && candidate.Current == current.ID {
					visible = candidate
				}
			}
		}
		if visible != nil {
			return visible
		}
		if first != nil {
			return first
		}
	}
	return nil
}

func makeRows(sessions map[string]session, active map[string]json.RawMessage, forms, permissions []request, shells []shell, bridges []bridge, previous []shared.Row, now int64) []shared.Row {
	old := make(map[string]shared.Row, len(previous))
	for _, item := range previous {
		old[item.ID] = item
	}
	questions := make(map[string][]string)
	approvals := make(map[string][]string)
	for _, item := range forms {
		questions[item.SessionID] = append(questions[item.SessionID], item.ID)
	}
	for _, item := range permissions {
		approvals[item.SessionID] = append(approvals[item.SessionID], item.ID)
	}
	commands := make(map[string][]shell)
	for _, command := range shells {
		if command.Status != "running" || command.Metadata.SessionID == "" {
			continue
		}
		// Suppress brief commands using each command's actual start time, so
		// rapid successive commands never accumulate into long-running activity.
		if command.Time.Started <= 0 || now-command.Time.Started < shellDelay.Milliseconds() {
			continue
		}
		commands[command.Metadata.SessionID] = append(commands[command.Metadata.SessionID], command)
	}
	rows := make([]shared.Row, 0, len(sessions))
	for _, item := range sessions {
		owner := ownerFor(item, sessions, bridges)
		_, running := active[item.ID]
		// OpenCode retains unread timestamps after a tab or CLI closes. Only
		// live pane registrations keep completed runs in this tmux inbox.
		unread := owner != nil && item.ParentID == "" && item.Time.Idle > item.Time.Viewed && now-item.Time.Idle < (24*time.Hour).Milliseconds()
		status := "IDLE"
		// A pending question/permission can block a still-running drain. It
		// takes priority over active; ordinary idle history is not attention.
		switch {
		case len(approvals[item.ID]) > 0:
			status = "PERMISSION"
		case len(questions[item.ID]) > 0:
			status = "QUESTION"
		case running:
			status = "RUNNING"
		case len(commands[item.ID]) > 0:
			// Background commands outlive the foreground drain reported by
			// /session/active. An idle agent may still be awaiting their results.
			status = "SHELL"
		case unread && item.Outcome == "failed":
			status = "ERROR"
		case unread:
			status = "REVIEW"
		}
		if status == "IDLE" && (owner == nil || item.ParentID != "") {
			continue
		}
		ids := append(append([]string{}, approvals[item.ID]...), questions[item.ID]...)
		sort.Strings(ids)
		entry := shared.Row{
			ID: item.ID, Title: shared.Clean(item.Title), Directory: item.Location.Directory,
			Status: status, RequestIDs: strings.Join(ids, ","), Updated: item.Time.Updated,
			Since: now, ParentID: item.ParentID,
		}
		for _, command := range commands[item.ID] {
			if entry.ShellCount == 0 || command.Time.Started < entry.ShellStart {
				entry.ShellStart = command.Time.Started
			}
			entry.ShellCount++
		}
		if entry.Title == "" {
			entry.Title = item.ID
		}
		if before, ok := old[item.ID]; ok && before.Status == status && before.RequestIDs == entry.RequestIDs {
			entry.Since = before.Since
		}
		if owner != nil {
			entry.Bridge, entry.Pane, entry.Target, entry.Window = owner.Token, owner.Pane, owner.Target, owner.Window
		}
		rows = append(rows, entry)
	}
	shared.SortRows(rows)
	return rows
}
