# tmux-agent-inbox

Find OpenCode and Claude Code sessions that need you in one searchable tmux popup. Jump to their pane, even across tmux sessions, with a status-bar count of pending input and activity.

Use either agent or both. OpenCode requires its **V2 local shared service** and full terminal UI; Claude Code uses local CLI hooks. Remote sessions are unsupported.

## Install

You’ll need **Go 1.23+**, **make**, **tmux 3.2+**, and **fzf 0.65+** on your `PATH`, plus a [Nerd Font](https://www.nerdfonts.com/) for the icons.

Build from this directory:

```sh
make build
```

**OpenCode:** add to `plugins` in `~/.config/opencode/cli.json`, keeping any existing entries. Use `opencode2` on your `PATH`.

```json
{"plugins": ["/absolute/path/to/tmux-agent-inbox/plugin/opencode"]}
```

**Claude Code:** install hooks in `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`), preserving existing settings:

```sh
./bin/oc-tmux configure-claude
```

Restart existing agent clients, then enable the inbox inside tmux:

```sh
./agent-inbox.tmux
```

For future tmux servers, add this **after your theme and status-bar settings** in `~/.tmux.conf`:

```tmux
run-shell '/absolute/path/to/tmux-agent-inbox/agent-inbox.tmux'
```

If TPM loads your theme, run TPM without `-b` before this line. When installing the inbox through TPM, list it after your theme and build the helper in its checkout.

## Use

| Keys | Action |
| --- | --- |
| Prefix o c | Open the inbox |
| Prefix o n | Next session waiting for input |
| Prefix o o | Next tmux pane |
| Enter | Open the selected session |
| Ctrl-R | Refresh the inbox |
| Escape | Close the inbox or shortcut menu |

Search by agent, title, state, tmux session, or window name. **Age** shows the time since the latest prompt or reply, independently of viewing or renaming a session. OpenCode uses message timestamps; Claude uses prompt/reply hooks, with `—` until one is observed. OpenCode's **new window** entries resume the session in a new tmux window. The inbox refreshes automatically, preserving your search.

Sessions are grouped by state, newest first within each group:

| State | Icon | Meaning |
| --- | --- | --- |
| `PERMISSION` | `` | Needs approval |
| `QUESTION` | `` | Needs an answer |
| `ERROR` | `` | Unviewed failed run |
| `REVIEW` | `` | Unviewed completed or interrupted run |
| `RUNNING` | `` | Working |
| `SHELL` | `` | Background command running |
| `IDLE` | None | Inactive |
| `OFFLINE` | None | Cached session from an unavailable source |

Opening a question or permission request doesn’t resolve it. Review indicators clear when viewed (for Claude, when you select its pane), when the client closes, or after 24 hours.

### Session working directory

`./bin/oc-tmux cwd [pane]` defaults to `$TMUX_PANE`. It checks the visible OpenCode session first, then the live Claude Code session's last reported directory, then the pane's normal directory. OpenCode API failures return an error.

If you already installed Claude hooks, rerun `./bin/oc-tmux configure-claude` after rebuilding and restart Claude Code to pick up `CwdChanged`.

For a Lazygit popup, use this binding in `~/.tmux.conf`:

```tmux
bind-key -T goto g run-shell -b 'workdir=$(env OC_TMUX_SOCKET=#{q:socket_path} /absolute/path/to/tmux-agent-inbox/bin/oc-tmux cwd #{pane_id}) && tmux -S #{q:socket_path} display-popup -c #{q:client_name} -E -w 90% -h 90% -d "$workdir" lazygit'
```

## Troubleshooting

Inspect status inside tmux:

```sh
./bin/oc-tmux status
./bin/oc-tmux list
```

- **` offline`:** check `opencode2 service status` and `watcher.log`.
- **Existing pane shown as `new window`:** check the plugin is loaded and restart that OpenCode client.
- **Stale status:** allow five seconds for the next poll.
- **Claude status lag:** accepted permissions clear when the tool finishes. Interrupts recover on the next hook or idle notification, since Claude doesn't emit `Stop` for them.

Logs and snapshots live under `~/.local/state/tmux-opencode-notify/` (or `$XDG_STATE_HOME/tmux-opencode-notify/`), grouped by tmux socket.
