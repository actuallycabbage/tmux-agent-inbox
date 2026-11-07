.PHONY: build test integration integration-claude

build:
	go -C watcher build -trimpath -o ../bin/oc-tmux ./cmd/oc-tmux

test:
	go -C watcher test -race ./...
	go -C watcher vet ./...

integration: build
	python3 tests/opencode/integration.py
	python3 tests/claude/integration.py

integration-claude: build
	python3 tests/claude/integration.py
