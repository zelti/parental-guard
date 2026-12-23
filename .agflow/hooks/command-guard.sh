#!/usr/bin/env bash
# agflow 2.1: forwards to the command guard of the kit installed on this machine. Kept during 2.1.x
# for worktrees opened before 2.1, whose .agents/hooks.json still calls this path.
g="${AGFLOW_KIT:-${XDG_DATA_HOME:-$HOME/.local/share}/agflow/kit/current}/hooks/command-guard.sh"
if [ -f "$g" ]; then
    exec bash "$g" "$@"
else
    printf '{"decision": "deny", "reason": "Blocked: the agflow kit is not installed on this machine (%s). Tell the user."}\n' "$g"
fi
