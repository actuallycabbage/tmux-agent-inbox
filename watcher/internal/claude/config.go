package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"tmux-agent-inbox/internal/shared"
)

func Configure(executable, path string) error {
	if path == "" {
		base := os.Getenv("CLAUDE_CONFIG_DIR")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			base = filepath.Join(home, ".claude")
		}
		path = filepath.Join(base, "settings.json")
	}
	settings := make(map[string]json.RawMessage)
	if err := shared.ReadJSON(path, &settings); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if settings == nil {
		return errors.New("Claude settings must be a JSON object")
	}
	hooks := make(map[string][]json.RawMessage)
	if raw, ok := settings["hooks"]; ok {
		if err := json.Unmarshal(raw, &hooks); err != nil {
			return err
		}
	}
	if hooks == nil {
		hooks = make(map[string][]json.RawMessage)
	}
	// exec makes the CLI itself the hook's parent, so registration lifetime
	// follows Claude rather than the short-lived shell running this command.
	command := "exec " + shared.ShellQuote(executable) + " claude-hook"
	for _, event := range []string{
		"SessionStart", "SessionEnd", "CwdChanged", "UserPromptSubmit", "PreToolUse",
		"PermissionRequest", "PostToolUse", "PostToolUseFailure", "Stop",
		"StopFailure", "Notification", "Elicitation", "ElicitationResult",
	} {
		found := false
		for _, raw := range hooks[event] {
			var group struct {
				Hooks []struct {
					Command string `json:"command"`
				} `json:"hooks"`
			}
			if err := json.Unmarshal(raw, &group); err != nil {
				return err
			}
			for _, handler := range group.Hooks {
				found = found || handler.Command == command
			}
		}
		if found {
			continue
		}
		group := map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 5}}}
		if event == "Notification" {
			group["matcher"] = "permission_prompt|idle_prompt"
		}
		raw, err := json.Marshal(group)
		if err != nil {
			return err
		}
		hooks[event] = append(hooks[event], raw)
	}
	raw, err := json.Marshal(hooks)
	if err != nil {
		return err
	}
	settings["hooks"] = raw
	if err := shared.WriteJSON(path, settings); err != nil {
		return err
	}
	fmt.Printf("Claude Code hooks installed in %s. Restart existing Claude sessions to register them.\n", path)
	return nil
}
