package inbox

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"tmux-agent-inbox/internal/shared"
)

const pollInterval = 5 * time.Second

type snapshot struct {
	Updated int64        `json:"updated"`
	Server  string       `json:"server,omitempty"`
	Error   string       `json:"error,omitempty"`
	Rows    []shared.Row `json:"rows"`
}

type watcherOwner struct {
	PID int `json:"pid"`
}

// run-shell jobs use session ID -1 while tmux loads its startup configuration.
var tmuxSuffix = regexp.MustCompile(`,\d+,-?\d+$`)

func stateBase() (string, error) {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return base, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "state"), err
}

func stateDirectory(base, socket string) string {
	// Pane IDs are unique within a tmux server, not across tmux sockets.
	digest := sha256.Sum256([]byte(socket))
	// This wire-protocol directory predates the project rename. Keep it stable
	// so running CLIs and upgraded helpers share their existing registrations.
	return filepath.Join(base, "tmux-opencode-notify", fmt.Sprintf("%x", digest[:8]))
}
