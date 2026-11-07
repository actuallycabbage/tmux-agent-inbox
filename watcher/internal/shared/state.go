package shared

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

type Row struct {
	ID          string `json:"id"`
	Agent       string `json:"agent,omitempty"`
	Title       string `json:"title"`
	Directory   string `json:"directory"`
	Status      string `json:"status"`
	RequestIDs  string `json:"requestIDs"`
	Updated     int64  `json:"updated"`
	LastMessage int64  `json:"lastMessage,omitempty"`
	Since       int64  `json:"since"`
	ShellCount  int    `json:"shellCount,omitempty"`
	ShellStart  int64  `json:"shellStart,omitempty"`
	Bridge      string `json:"bridge,omitempty"`
	Pane        string `json:"pane,omitempty"`
	Target      string `json:"target,omitempty"`
	Window      string `json:"window,omitempty"`
	ParentID    string `json:"parentID,omitempty"`
}

func ReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func WriteJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".notify-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	// CLI plugins and status jobs read these files concurrently. Rename keeps
	// them from seeing half a heartbeat, focus command, or snapshot.
	return os.Rename(file.Name(), path)
}

func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func Clean(value string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || (r >= 127 && r <= 159) {
			return ' '
		}
		return r
	}, value)
}

func ShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func SortRows(rows []Row) {
	priority := map[string]int{"PERMISSION": 0, "QUESTION": 1, "ERROR": 2, "REVIEW": 3, "RUNNING": 4, "SHELL": 5, "IDLE": 6, "OFFLINE": 7}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Status != b.Status {
			return priority[a.Status] < priority[b.Status]
		}
		// Source updates own recency; Since only records entry into a state.
		if a.Updated != b.Updated {
			return a.Updated > b.Updated
		}
		return a.ID < b.ID
	})
}

func Waiting(item Row) bool {
	return item.Status == "PERMISSION" || item.Status == "QUESTION"
}

func Summary(rows []Row) string {
	counts := make(map[string]int)
	for _, item := range rows {
		counts[item.Status]++
	}
	var parts []string
	for _, state := range []struct{ status, icon, colour string }{
		{"RUNNING", "", "cyan"},
		{"SHELL", "", "cyan"},
		{"QUESTION", "", "yellow"},
		{"PERMISSION", "", "yellow"},
		{"REVIEW", "", "green"},
		{"ERROR", "", "red"},
	} {
		if count := counts[state.status]; count > 0 {
			// tmux parses styles in status-command output. Reset each segment
			// so its colour cannot leak into the rest of the user's status bar.
			parts = append(parts, fmt.Sprintf("#[fg=%s]%s %d#[default]", state.colour, state.icon, count))
		}
	}
	return strings.Join(parts, "  ")
}

func NewAlerts(rows, previous []Row) []Row {
	old := make(map[string]string, len(previous))
	for _, item := range previous {
		old[item.ID] = item.RequestIDs
	}
	var alerts []Row
	for _, item := range rows {
		if Waiting(item) && item.RequestIDs != old[item.ID] {
			alerts = append(alerts, item)
		}
	}
	return alerts
}
