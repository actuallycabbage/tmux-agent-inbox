package opencode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tmux-agent-inbox/internal/shared"
)

func Collect(ctx context.Context, base, directory string, client *http.Client, panes map[string][]string, previous []shared.Row) ([]shared.Row, string, error) {
	service, info, err := discover(ctx, base, client)
	if err != nil {
		return nil, "", err
	}
	server := serverKey(info)
	registered, err := readBridges(directory)
	if err != nil {
		return nil, server, err
	}
	var bridges []bridge
	for _, entry := range registered {
		if pane, exists := panes[entry.Pane]; exists && entry.Server == server {
			entry.Target, entry.Window = pane[0], pane[1]
			bridges = append(bridges, entry)
		}
	}
	rows, err := service.snapshot(ctx, bridges, previous)
	return rows, server, err
}

func readBridges(directory string) ([]bridge, error) {
	files, err := os.ReadDir(filepath.Join(directory, "bridges"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var bridges []bridge
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		var entry bridge
		if err := shared.ReadJSON(filepath.Join(directory, "bridges", file.Name()), &entry); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // The CLI may have exited since ReadDir.
			}
			return nil, err
		}
		if shared.Alive(entry.PID) && time.Now().UnixMilli()-entry.Updated < bridgeTTL.Milliseconds() {
			bridges = append(bridges, entry)
		}
	}
	return bridges, nil
}

func WorkingDirectory(ctx context.Context, base, directory, pane string) (string, error) {
	bridges, err := readBridges(directory)
	if err != nil {
		return "", err
	}
	var current *bridge
	for i := range bridges {
		entry := &bridges[i]
		if entry.Pane == pane && (current == nil || entry.Updated > current.Updated) {
			current = entry
		}
	}
	if current == nil || current.Current == "" {
		return "", nil
	}
	client := NewHTTPClient()
	defer client.CloseIdleConnections()
	service, info, err := discover(ctx, base, client)
	if err != nil {
		return "", err
	}
	if current.Server != serverKey(info) {
		return "", errors.New("the OpenCode pane registration is out of date; try again shortly")
	}
	// Session moves do not change the CLI process's cwd. The service's current
	// location is authoritative; the watcher's snapshot can lag by a full poll.
	var result envelope[session]
	if err := service.get(ctx, "/api/session/"+url.PathEscape(current.Current), &result); err != nil {
		return "", err
	}
	if result.Data.ID != current.Current || !filepath.IsAbs(result.Data.Location.Directory) {
		return "", errors.New("OpenCode returned an invalid session working directory")
	}
	return result.Data.Location.Directory, nil
}

func Jump(directory string, tmux func(...string) (string, error), item shared.Row, server, client string) error {
	if item.Bridge != "" {
		if strings.ContainsAny(item.Bridge, `/\`) || item.Bridge == "." || item.Bridge == ".." {
			return errors.New("invalid pane registration")
		}
		var owner bridge
		if err := shared.ReadJSON(filepath.Join(directory, "bridges", item.Bridge+".json"), &owner); err != nil {
			return err
		}
		if owner.Token != item.Bridge || !shared.Alive(owner.PID) || time.Now().UnixMilli()-owner.Updated >= bridgeTTL.Milliseconds() || owner.Server != server {
			return errors.New("the selected pane is unavailable; refresh the inbox and try again")
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		id := hex.EncodeToString(random[:])
		request := filepath.Join(directory, "focus-"+owner.Token+".json")
		acknowledgement := filepath.Join(directory, "ack-"+owner.Token+".json")
		if err := shared.WriteJSON(request, map[string]any{"id": id, "server": server, "sessionID": item.ID, "created": time.Now().UnixMilli()}); err != nil {
			return err
		}
		defer os.Remove(request)
		defer os.Remove(acknowledgement)
		// A pane can contain several OpenCode tabs. Wait for the embedded
		// plugin to navigate before moving the invoking tmux client there.
		for attempt := 0; attempt < 30; attempt++ {
			var ack struct {
				ID    string `json:"id"`
				Error string `json:"error"`
			}
			if err := shared.ReadJSON(acknowledgement, &ack); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if ack.ID == id {
				if ack.Error != "" {
					return errors.New(ack.Error)
				}
				_, err := tmux("switch-client", "-c", client, "-t", owner.Pane)
				return err
			}
			time.Sleep(100 * time.Millisecond)
		}
		return errors.New("OpenCode did not respond to the selection; reopen the inbox and try again")
	}
	// Sessions outlive their CLIs. Resume the exact ID rather than guessing
	// from a directory which several agents may share.
	session, err := tmux("display-message", "-p", "-c", client, "#{session_id}")
	if err != nil {
		return err
	}
	pane, err := tmux("new-window", "-d", "-P", "-F", "#{pane_id}", "-t", session+":", "-n", "OpenCode", "-c", item.Directory, "opencode2 --session "+shared.ShellQuote(item.ID))
	if err != nil {
		return err
	}
	_, err = tmux("switch-client", "-c", client, "-t", pane)
	return err
}
