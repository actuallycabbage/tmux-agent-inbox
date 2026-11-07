package inbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"tmux-agent-inbox/internal/claude"
	"tmux-agent-inbox/internal/opencode"
	"tmux-agent-inbox/internal/shared"
)

func (app *application) collect(ctx context.Context, client *http.Client, previous snapshot) (snapshot, error) {
	state := snapshot{Server: previous.Server, Rows: []shared.Row{}}
	panes, err := app.panes()
	if err != nil {
		return state, err
	}
	claudeRows, err := claude.Rows(app.directory, app.tmux, panes)
	if err != nil {
		return state, fmt.Errorf("Claude Code: %w", err)
	}
	var old []shared.Row
	for _, item := range previous.Rows {
		// Never send Claude IDs to the OpenCode API, including on recovery
		// from a saved snapshot written by a previous watcher process.
		if item.Agent != "claude" {
			old = append(old, item)
		}
	}
	rows, server, err := opencode.Collect(ctx, app.base, app.directory, client, panes, old)
	if server != "" {
		state.Server = server
	}
	if err != nil {
		// No registration is normal on Claude-only installations. Once an
		// OpenCode service was observed, disappearance is an outage instead.
		if !errors.Is(err, os.ErrNotExist) || previous.Server != "" || len(old) > 0 {
			state.Error = "OpenCode: " + shared.Clean(err.Error())
		}
		rows = old
		for i := range rows {
			// Keep cached entries identifiable, but never count stale requests
			// as live or let one offline provider block the other's navigation.
			rows[i].Status = "OFFLINE"
		}
	}
	state.Rows = append(state.Rows, rows...)
	state.Rows = append(state.Rows, claudeRows...)
	shared.SortRows(state.Rows)
	return state, nil
}
