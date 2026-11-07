package inbox

import (
	"strings"
	"testing"
	"time"

	"tmux-agent-inbox/internal/shared"
)

func TestLastMessageDisplay(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	for _, test := range []struct {
		age  time.Duration
		want string
	}{
		{-time.Minute, "now"},
		{59 * time.Second, "now"},
		{time.Minute, "1m"},
		{2 * time.Hour, "2h"},
		{48 * time.Hour, "2d"},
	} {
		if got := messageAge(now.Add(-test.age).UnixMilli(), now); got != test.want {
			t.Errorf("age %s: got %q, want %q", test.age, got, test.want)
		}
	}
	if messageAge(0, now) != "—" {
		t.Fatal("missing message timestamps must not look recent")
	}
	item := shared.Row{ID: "ses_test", Target: "liq:6.2", Pane: "%42", Updated: time.Now().UnixMilli()}
	fields := strings.Split(strings.TrimSuffix(lines([]shared.Row{item}), "\n"), "\t")
	if strings.TrimSpace(fields[4]) != "liq" || strings.TrimSpace(fields[2]) != "—" || fields[0] != item.ID {
		t.Fatalf("expected session name and unknown message age, retaining selection ID: %q", fields)
	}
}
