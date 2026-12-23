#!/usr/bin/env bash
# agflow 2.1: forwards to the stop hook of the kit installed on this machine. Kept during 2.1.x
# for worktrees opened before 2.1, whose settings still call this path.
h="${AGFLOW_KIT:-${XDG_DATA_HOME:-$HOME/.local/share}/agflow/kit/current}/hooks/on-stop.sh"
if [ -f "$h" ]; then
    exec bash "$h" "$@"
elif [ "${1:-}" = antigravity ]; then
    printf '{"decision":"stop"}\n'
fi
