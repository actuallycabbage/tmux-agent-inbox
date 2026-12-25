package inbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tmux-agent-inbox/internal/claude"
	"tmux-agent-inbox/internal/opencode"
	"tmux-agent-inbox/internal/shared"
)

type application struct {
	socket     string
	directory  string
	base       string
	executable string
}

func (app *application) tmux(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-S", app.socket}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("tmux: %s: %w", shared.Clean(strings.TrimSpace(string(output))), err)
	}
	return strings.TrimRight(string(output), "\r\n"), nil
}

func (app *application) load() (snapshot, error) {
	var state snapshot
	if err := app.start(); err != nil {
		return state, err
	}
	for attempt := 0; attempt < 30; attempt++ {
		err := shared.ReadJSON(filepath.Join(app.directory, "snapshot.json"), &state)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return state, err
		}
		if err == nil && time.Now().UnixMilli()-state.Updated < (4*pollInterval).Milliseconds() {
			if state.Error != "" && len(state.Rows) == 0 {
				return state, errors.New(state.Error)
			}
			return state, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return state, errors.New("session status is not available yet; try again shortly")
}

const rowFormat = "%-10s\t %-4s\t %-8s\t %-14s\t %-22s\t %s"

func lines(rows []shared.Row) string {
	var output strings.Builder
	for _, item := range rows {
		title, target, window := item.Title, item.Target, item.Window
		agent := "OpenCode"
		if item.Agent == "claude" {
			agent = "Claude"
		}
		if item.ParentID != "" {
			title = "↳ " + title
		}
		if target == "" {
			target = "new window"
		} else {
			target, _, _ = strings.Cut(target, ":")
		}
		if window == "" {
			window = "—"
		}
		activity := ""
		if shared.Waiting(item) {
			minutes := (time.Now().UnixMilli() - item.Since) / 60_000
			activity = "waiting now"
			if minutes > 0 {
				activity = fmt.Sprintf("waiting %dm", minutes)
			}
		}
		if item.ShellCount > 0 {
			if activity != "" {
				activity += " · "
			}
			label := "shell"
			if item.ShellCount > 1 {
				label = "shells"
			}
			elapsed := max(time.Duration(0), time.Since(time.UnixMilli(item.ShellStart)).Truncate(time.Second))
			activity += fmt.Sprintf("%d %s · %s", item.ShellCount, label, elapsed)
		}
		if activity != "" {
			title += " · " + activity
		}
		fmt.Fprintf(&output, "%s\t"+rowFormat+"\n", item.ID, item.Status, messageAge(item.LastMessage, time.Now()), agent, shared.Clean(target), shared.Clean(window), shared.Clean(title))
	}
	return output.String()
}

func messageAge(timestamp int64, now time.Time) string {
	if timestamp <= 0 {
		return "—"
	}
	age := now.Sub(time.UnixMilli(timestamp))
	switch {
	case age < time.Minute:
		return "now"
	case age < time.Hour:
		return fmt.Sprintf("%dm", int64(age/time.Minute))
	case age < 24*time.Hour:
		return fmt.Sprintf("%dh", int64(age/time.Hour))
	default:
		return fmt.Sprintf("%dd", int64(age/(24*time.Hour)))
	}
}

func (app *application) jump(item shared.Row, server, client string) error {
	if client == "" {
		return errors.New("a target tmux client is required")
	}
	if item.Status == "OFFLINE" {
		return errors.New("this session's status is offline; refresh the inbox and try again")
	}
	if item.Agent == "claude" {
		return claude.Jump(app.directory, app.tmux, item, client)
	}
	return opencode.Jump(app.directory, app.tmux, item, server, client)
}

func (app *application) configure() error {
	// Status jobs may inherit another server's TMUX from the environment
	// which launched tmux. Pin every invocation to this server explicitly.
	run := "env OC_TMUX_SOCKET=" + shared.ShellQuote(app.socket) + " " + shared.ShellQuote(app.executable)
	bindings := [][]string{
		{"bind-key", "-T", "prefix", "o", "switch-client", "-T", "opencode"},
		// display-popup does not expand formats in its command; run-shell
		// captures the invoking client before the helper opens the popup.
		{"bind-key", "-T", "opencode", "c", "run-shell", "-b", run + " popup #{q:client_name}"},
		{"bind-key", "-T", "opencode", "n", "run-shell", "-b", run + " next #{q:client_name}"},
		{"bind-key", "-T", "opencode", "o", "select-pane", "-t", ":.+"},
		{"bind-key", "-T", "opencode", "Escape", "switch-client", "-T", "root"},
	}
	for _, binding := range bindings {
		if _, err := app.tmux(binding...); err != nil {
			return err
		}
	}
	status, err := app.tmux("show-options", "-gqv", "status-right")
	if err != nil {
		return err
	}
	previous, err := app.tmux("show-options", "-gqv", "@opencode-notify-format")
	if err != nil {
		return err
	}
	if previous != "" {
		status = strings.ReplaceAll(status, previous, "")
	}
	// Remove the exact leading fragment installed by the Node version;
	// preserve the user's theme and the rest of their status-right format.
	const end = ") #[default]"
	if strings.HasPrefix(status, "#[fg=yellow]#(") {
		if index := strings.Index(status, end); index >= 0 && strings.Contains(status[:index], "/oc-tmux.mjs") {
			status = status[index+len(end):]
		}
	}
	fragment := "#(" + run + " status) #[default]"
	for _, args := range [][]string{
		{"set-option", "-g", "status-right", fragment + status},
		{"set-option", "-g", "@opencode-notify-format", fragment},
	} {
		if _, err := app.tmux(args...); err != nil {
			return err
		}
	}
	length, err := app.tmux("show-options", "-gqv", "status-right-length")
	if err != nil {
		return err
	}
	width, err := strconv.Atoi(length)
	if err != nil {
		return err
	}
	if width < 160 {
		if _, err := app.tmux("set-option", "-g", "status-right-length", "160"); err != nil {
			return err
		}
	}
	if err := app.start(); err != nil {
		return err
	}
	fmt.Println("Agent Inbox enabled. Prefix o c: inbox · Prefix o n: next waiting · Prefix o o: next pane")
	return nil
}

func (app *application) pick(state snapshot, client string) error {
	reload := shared.ShellQuote(app.executable) + " list"
	columns := fmt.Sprintf(rowFormat, "STATE", "AGE", "AGENT", "TMUX", "WINDOW", "SESSION")
	// reload-sync keeps the old list usable during the delay. fzf owns the
	// reload child and cancels it when the popup closes; no timer daemon.
	// Fields are already padded. Eight-column tab stops would add another gap
	// after each field, taking width away from conversation titles.
	cmd := exec.Command("fzf", "--layout=reverse", "--info=inline-right", "--no-sort", "--track", "--wrap", "--tabstop=1", "--delimiter=\t", "--with-nth=2..", "--nth=2..",
		"--prompt=Search sessions > ", "--header=Enter open · Ctrl-R refresh · Esc close\n"+columns,
		"--bind", "load:reload-sync(sleep 2; "+reload+"),ctrl-r:reload-sync("+reload+")")
	cmd.Env = append(os.Environ(), "FZF_DEFAULT_OPTS=", "FZF_DEFAULT_OPTS_FILE=", "OC_TMUX_SOCKET="+app.socket)
	cmd.Stdin = strings.NewReader(lines(state.Rows))
	cmd.Stderr = os.Stderr
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && (exit.ExitCode() == 1 || exit.ExitCode() == 130) {
			return nil
		}
		return err
	}
	id, _, _ := strings.Cut(output.String(), "\t")
	current, err := app.load()
	if err != nil {
		return err
	}
	for _, item := range current.Rows {
		if item.ID == id {
			return app.jump(item, current.Server, client)
		}
	}
	return errors.New("the session is no longer available; reopen the inbox")
}

func (app *application) run(command, client string) error {
	switch command {
	case "configure":
		return app.configure()
	case "configure-claude":
		return claude.Configure(app.executable, client)
	case "claude-hook":
		return claude.Hook(app.directory, os.Stdin, os.Getenv("TMUX_PANE"), os.Getppid())
	case "cwd":
		pane := client
		if pane == "" {
			pane = os.Getenv("TMUX_PANE")
		}
		if pane == "" {
			return errors.New("a target tmux pane is required")
		}
		// Resolve the target first so an absent pane cannot select another CLI's
		// registration, even when this command runs outside the invoking pane.
		location, err := app.tmux("display-message", "-p", "-t", pane, "#{pane_id}\n#{pane_current_path}")
		if err != nil {
			return err
		}
		pane, fallback, _ := strings.Cut(location, "\n")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		directory, err := opencode.WorkingDirectory(ctx, app.base, app.directory, pane)
		if err == nil && directory == "" {
			directory, err = claude.WorkingDirectory(app.directory, pane)
		}
		if err != nil {
			return err
		}
		if directory == "" {
			directory = fallback
		}
		fmt.Println(directory)
		return nil
	case "watch":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return app.watch(ctx)
	case "status":
		if err := app.start(); err != nil {
			return err
		}
		var state snapshot
		if err := shared.ReadJSON(filepath.Join(app.directory, "snapshot.json"), &state); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Println("#[fg=cyan] starting#[default]")
				return nil
			}
			return err
		}
		if time.Now().UnixMilli()-state.Updated > (4 * pollInterval).Milliseconds() {
			fmt.Println("#[fg=red] offline#[default]")
		} else {
			text := shared.Summary(state.Rows)
			if state.Error != "" {
				text = strings.TrimSpace(text + "  #[fg=red] offline#[default]")
			}
			fmt.Println(text)
		}
		return nil
	case "popup":
		if client == "" {
			return errors.New("a target tmux client is required")
		}
		run := "env OC_TMUX_SOCKET=" + shared.ShellQuote(app.socket) + " " + shared.ShellQuote(app.executable) + " pick " + shared.ShellQuote(client)
		cmd := exec.Command("tmux", "-S", app.socket, "display-popup", "-c", client, "-E", "-w", "90%", "-h", "70%", "-T", " Agent Inbox ", run)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	case "list", "pick", "next":
		state, err := app.load()
		if err != nil {
			return err
		}
		if command == "list" {
			fmt.Print(lines(state.Rows))
			return nil
		}
		if client == "" {
			return errors.New("a target tmux client is required")
		}
		if command == "pick" {
			return app.pick(state, client)
		}
		var rows []shared.Row
		for _, item := range state.Rows {
			if shared.Waiting(item) {
				rows = append(rows, item)
			}
		}
		if len(rows) == 0 {
			if state.Error != "" {
				return errors.New(state.Error)
			}
			_, err := app.tmux("display-message", "-c", client, "-l", "Agent Inbox: no sessions are waiting for input")
			return err
		}
		positions := make(map[string]string)
		path := filepath.Join(app.directory, "position.json")
		if err := shared.ReadJSON(path, &positions); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		next := 0
		for i, item := range rows {
			if item.ID == positions[client] {
				next = (i + 1) % len(rows)
				break
			}
		}
		if err := app.jump(rows[next], state.Server, client); err != nil {
			return err
		}
		positions[client] = rows[next].ID
		return shared.WriteJSON(path, positions)
	default:
		return fmt.Errorf("unknown command: %s", command)
	}
}

// Run executes an inbox command and returns its process exit code.
func Run(args []string) int {
	command, client := "help", ""
	if len(args) > 0 {
		command = args[0]
	}
	if len(args) > 1 {
		client = args[1]
	}
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Print(`Agent Inbox — find and open OpenCode and Claude Code sessions across tmux panes.

Usage: oc-tmux <command> [client]

Commands:
  configure       Set up the status indicator and keyboard shortcuts
  configure-claude [settings-file]
                  Install Claude Code hooks, preserving existing settings
  status          Print the status-bar summary
  list            Print sessions grouped by state, newest first
  popup <client>  Open the inbox for a tmux client
  next <client>   Go to the next session waiting for input
  pick <client>   Run the session picker in the current terminal
  watch           Monitor session state until stopped
  claude-hook     Receive a Claude Code hook on stdin
  cwd [pane]      Print the OpenCode or Claude session's directory, or pane cwd

Run commands inside tmux. The watcher normally starts automatically.
See README.md for installation and keyboard shortcuts.
`)
		return 0
	}
	app := &application{socket: os.Getenv("OC_TMUX_SOCKET")}
	if app.socket == "" {
		app.socket = tmuxSuffix.ReplaceAllString(os.Getenv("TMUX"), "")
	}
	if command == "claude-hook" {
		// Hook identity comes from the CLI's pane, never a socket override
		// inherited from a status job. Non-tmux Claude sessions are a no-op.
		app.socket = tmuxSuffix.ReplaceAllString(os.Getenv("TMUX"), "")
		if app.socket == "" || os.Getenv("TMUX_PANE") == "" {
			return 0
		}
	}
	var err error
	app.base, err = stateBase()
	if err == nil {
		app.executable, err = os.Executable()
	}
	if err == nil && app.socket == "" && command != "configure-claude" {
		err = errors.New("run this command inside tmux")
	}
	if err == nil {
		app.directory = stateDirectory(app.base, app.socket)
		err = app.run(command, client)
	}
	if err != nil {
		if command == "status" {
			fmt.Println("#[fg=red] offline#[default]")
			return 0
		}
		message := shared.Clean(err.Error())
		fmt.Fprintln(os.Stderr, message)
		// Observational hooks must never block Claude or return a permission
		// decision, even when the inbox's state directory is unavailable.
		if command == "claude-hook" {
			return 0
		}
		if client != "" && app.socket != "" && command != "configure-claude" && command != "cwd" {
			_, _ = app.tmux("display-message", "-c", client, "-d", "5000", "-l", "Agent Inbox: "+message)
		}
		return 1
	}
	return 0
}
