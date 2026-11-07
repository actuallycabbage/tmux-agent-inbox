package inbox

import "testing"

func TestTmuxSocketSuffix(t *testing.T) {
	for value, want := range map[string]string{
		"/tmux/socket,42,0":      "/tmux/socket",
		"/tmux/socket,42,-1":     "/tmux/socket",
		"/tmux/with,comma,42,-1": "/tmux/with,comma",
		"":                       "",
	} {
		if got := tmuxSuffix.ReplaceAllString(value, ""); got != want {
			t.Errorf("socket from TMUX=%q: got %q, want %q", value, got, want)
		}
	}
	if stateDirectory("/state", "/one/socket") == stateDirectory("/state", "/two/socket") {
		t.Fatal("different tmux sockets need separate state")
	}
}

func TestWatcherLock(t *testing.T) {
	directory := t.TempDir()
	first, err := lockWatcher(directory)
	if err != nil || first == nil {
		t.Fatalf("first watcher failed to acquire lock: %v", err)
	}
	defer first.Close()
	second, err := lockWatcher(directory)
	if err != nil || second != nil {
		t.Fatalf("another watcher acquired the same socket's lock: %v", err)
	}
	first.Close()
	third, err := lockWatcher(directory)
	if err != nil || third == nil {
		t.Fatalf("released lock was not reusable: %v", err)
	}
	third.Close()
}
