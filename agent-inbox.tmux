#!/bin/sh
set -eu

CURRENT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
exec "$CURRENT_DIR/bin/oc-tmux" configure
