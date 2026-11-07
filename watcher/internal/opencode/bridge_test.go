package opencode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tmux-agent-inbox/internal/shared"
)

func TestWorkingDirectory(t *testing.T) {
	base, directory := t.TempDir(), t.TempDir()
	var moved, unavailable atomic.Bool
	var calls atomic.Int32
	var info serverInfo
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/info":
			json.NewEncoder(w).Encode(info)
		case "/api/session/ses_visible":
			path := "/original"
			if moved.Load() {
				path = "/worktrees/it's a different directory"
			}
			json.NewEncoder(w).Encode(envelope[session]{Data: session{ID: "ses_visible", Location: location{Directory: path}}})
		case "/api/session/ses_other_tab":
			json.NewEncoder(w).Encode(envelope[session]{Data: session{ID: "ses_other_tab", Location: location{Directory: "/other-tab"}}})
		default:
			t.Errorf("unexpected lookup: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	info = serverInfo{PID: os.Getpid(), Version: "2.1.4", URLs: []string{server.URL}}
	if err := shared.WriteJSON(filepath.Join(base, "opencode", "service.json"), registration{URL: server.URL, PID: info.PID, Version: info.Version}); err != nil {
		t.Fatal(err)
	}
	entry := bridge{Token: "visible", PID: os.Getpid(), Pane: "%1", Server: serverKey(info),
		Sessions: []string{"ses_other_tab", "ses_visible"}, Current: "ses_visible", Updated: time.Now().UnixMilli()}
	path := filepath.Join(directory, "bridges", entry.Token+".json")
	save := func() {
		t.Helper()
		if err := shared.WriteJSON(path, entry); err != nil {
			t.Fatal(err)
		}
	}
	check := func(pane, want string) {
		t.Helper()
		got, err := WorkingDirectory(context.Background(), base, directory, pane)
		if err != nil || got != want {
			t.Fatalf("directory for %s: got %q, want %q, error: %v", pane, got, want, err)
		}
	}
	save()
	check("%2", "")
	if calls.Load() != 0 {
		t.Fatal("ordinary panes should not depend on the OpenCode service")
	}
	check("%1", "/original")
	moved.Store(true)
	// Neither the bridge nor an inbox snapshot changes when this session moves.
	check("%1", "/worktrees/it's a different directory")
	entry.Current = "ses_other_tab"
	save()
	check("%1", "/other-tab")
	entry.Current = ""
	save()
	check("%1", "")
	entry.Current, entry.Server = "ses_visible", "old server"
	save()
	if _, err := WorkingDirectory(context.Background(), base, directory, "%1"); err == nil {
		t.Fatal("a stale server identity must not resolve a session on another server")
	}
	entry.Server = serverKey(info)
	save()
	unavailable.Store(true)
	if _, err := WorkingDirectory(context.Background(), base, directory, "%1"); err == nil {
		t.Fatal("API failures must not silently use the CLI's outdated directory")
	}
	entry.Updated = time.Now().Add(-bridgeTTL - time.Second).UnixMilli()
	save()
	check("%1", "")
	entry.Updated, entry.PID = time.Now().UnixMilli(), -1
	save()
	check("%1", "")
}
