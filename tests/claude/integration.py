"""Exercise Claude hooks, mixed sources and navigation without a model request."""

import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import pty
import signal
import subprocess
import tempfile
import threading
import time


root = Path(__file__).resolve().parents[2]
binary = str(root / "bin/oc-tmux")
unavailable = threading.Event()
requests = []


class Service(BaseHTTPRequestHandler):
    def do_GET(self):
        requests.append(self.path)
        if unavailable.is_set():
            self.send_error(503)
            return
        data = {
            "/api/info": {"pid": os.getpid(), "version": "2.0.11", "urls": [url]},
            "/api/session/active": {"data": {"ses_opencode": {}}},
            "/api/debug/location": [],
            "/api/session/ses_opencode/message?limit=1&order=desc&type=user": {"data": []},
            "/api/session/ses_opencode/message?limit=1&order=desc&type=assistant": {"data": []},
            "/api/session/ses_opencode": {"data": {
                "id": "ses_opencode", "title": "OpenCode fixture",
                "location": {"directory": str(root)}, "time": {"updated": 1},
            }},
        }.get(self.path)
        if data is None:
            self.send_error(404)
            return
        self.send_response(200)
        self.end_headers()
        self.wfile.write(json.dumps(data).encode())

    def log_message(self, *_):
        pass


def wait_for(label, predicate, seconds=20):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = predicate()
        if result:
            return result
        time.sleep(0.1)
    raise AssertionError("Timed out: " + label)


base = Path(tempfile.gettempdir()) / "opencode"
base.mkdir(exist_ok=True)
with tempfile.TemporaryDirectory(prefix="cc-", dir=base) as directory:
    temporary = Path(directory)
    socket = str(temporary / "s")
    env = dict(os.environ, XDG_STATE_HOME=str(temporary / "state"), OC_TMUX_SOCKET=socket)
    env.pop("TMUX", None)
    state = temporary / "state/tmux-opencode-notify" / hashlib.sha256(socket.encode()).hexdigest()[:16]
    server = ThreadingHTTPServer(("127.0.0.1", 0), Service)
    url = "http://127.0.0.1:" + str(server.server_port)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    watcher = attach_pid = master = None

    def tmux(*args):
        return subprocess.check_output(["tmux", "-S", socket, *args], env=env, text=True).strip()

    def helper(*args):
        return subprocess.check_output([binary, *args], env=env, text=True)

    def snapshot():
        return json.loads((state / "snapshot.json").read_text())

    def claude_row(status):
        return next((row for row in snapshot()["rows"] if row.get("agent") == "claude" and row["status"] == status), None)

    def hook(event, **fields):
        data = dict(session_id="claude-fixture", cwd=str(root), hook_event_name=event, **fields)
        hook_env = dict(env, TMUX=socket + ",1,0", TMUX_PANE=pane)
        result = subprocess.run([binary, "claude-hook"], input=json.dumps(data), env=hook_env, text=True, capture_output=True, check=True)
        assert not result.stdout and not result.stderr, result

    try:
        tmux("-f", "/dev/null", "new-session", "-d", "-s", "home", "-x", "140", "-y", "40")
        pane = tmux("new-session", "-d", "-P", "-F", "#{pane_id}", "-s", "claude", "-c", str(root), "sleep 180")
        hook("SessionStart")
        hook("CwdChanged", old_cwd=str(root), new_cwd=str(temporary))
        hook("PostToolUse", agent_id="subagent", tool_name="Read")
        assert helper("cwd", pane).strip() == str(temporary)
        hook("UserPromptSubmit", prompt="Claude fixture")
        helper("configure")
        wait_for("first snapshot", lambda: (state / "snapshot.json").exists())
        watcher = json.loads((state / "watcher.lock/owner.json").read_text())["pid"]
        prompt_time = wait_for("Claude-only running session", lambda: claude_row("RUNNING"))["lastMessage"]
        assert not snapshot().get("error")
        assert "Claude fixture" in helper("list") and " 1" in helper("status")
        print("PASS: Claude works without an OpenCode service.")

        hook("PermissionRequest", tool_name="Bash")
        wait_for("permission request", lambda: claude_row("PERMISSION"))
        assert claude_row("PERMISSION")["lastMessage"] == prompt_time
        registration = temporary / "state/opencode/service.json"
        registration.parent.mkdir()
        registration.write_text(json.dumps({"url": url, "pid": os.getpid(), "version": "2.0.11"}))
        wait_for("mixed sources", lambda: len(snapshot()["rows"]) == 2)
        assert snapshot()["rows"][0]["agent"] == "claude"
        assert not any("claude:" in path for path in requests)
        unavailable.set()
        wait_for("OpenCode outage", lambda: snapshot().get("error"))
        assert claude_row("PERMISSION") and "Claude fixture" in helper("list")
        assert " 1" in helper("status") and "offline" in helper("status")
        assert next(row for row in snapshot()["rows"] if row["id"] == "ses_opencode")["status"] == "OFFLINE"
        print("PASS: mixed sorting and an offline OpenCode service preserve live Claude input.")

        attach_pid, master = pty.fork()
        if attach_pid == 0:
            os.environ.pop("TMUX", None)
            os.environ["TERM"] = "xterm-256color"
            os.execvp("tmux", ["tmux", "-S", socket, "attach-session", "-t", "home"])

        def drain():
            try:
                while os.read(master, 65536):
                    pass
            except OSError:
                pass

        threading.Thread(target=drain, daemon=True).start()
        client = wait_for("attached client", lambda: tmux("list-clients", "-F", "#{client_name}"))
        helper("next", client)
        assert tmux("display-message", "-p", "-c", client, "#{pane_id}") == pane
        jumped = int(time.time() * 1000)
        wait_for("poll after jump", lambda: snapshot()["updated"] > jumped)
        assert claude_row("PERMISSION"), "visiting a pane must not answer its request"
        tmux("switch-client", "-c", client, "-t", "home")
        hook("PostToolUse", tool_name="Bash", tool_use_id="bash-1")
        hook("Stop", last_assistant_message="Finished")
        wait_for("completion", lambda: claude_row("REVIEW"))
        reply_time = claude_row("REVIEW")["lastMessage"]
        assert reply_time > prompt_time
        tmux("switch-client", "-c", client, "-t", pane)
        wait_for("review acknowledged by visiting", lambda: claude_row("IDLE"))
        assert claude_row("IDLE")["lastMessage"] == reply_time
        hook("SessionEnd")
        wait_for("session removed", lambda: all(row.get("agent") != "claude" for row in snapshot()["rows"]))
        print("PASS: next waiting jumps across sessions; pane visits acknowledge review but not permissions; exit removes the session.")
    finally:
        subprocess.run(["tmux", "-S", socket, "kill-server"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        if watcher:
            try:
                os.kill(watcher, signal.SIGTERM)
            except ProcessLookupError:
                pass
            wait_for("watcher shutdown", lambda: not (state / "watcher.lock").exists())
        if master is not None:
            os.close(master)
        if attach_pid:
            os.waitpid(attach_pid, 0)
        server.shutdown()
        server.server_close()
