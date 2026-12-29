# AGENTS.md

## Parental Guard: reglas del proyecto

Control parental sobre **AdGuard Home** (Raspberry Pi 4 en la red local): limita por tiempo y horario
el uso de servicios (YouTube, TikTok…) por equipo, con una interfaz web protegida por usuario y clave.
Se escribe en **Go** y se despliega como imagen **Docker linux/arm64** en la Pi.

- **`PLAN.md` es la fuente de verdad** de requisitos y decisiones. Léelo antes de planificar un ticket y
  actualízalo cuando se cierre una decisión.
- **Idioma:** español para el texto de la interfaz, commits, PRs, comentarios en tickets, comentarios del
  código y respuestas al usuario. Los identificadores de Go van en inglés.
- **Solo se construye desde tickets.** No escribas código fuera de un ticket salvo que el usuario lo pida.
- **Nunca toques el AdGuard real ni la Pi** (el servidor AdGuard Home configurado por entorno): nada de escribir reglas, cambiar clientes ni
  desplegar sin la autorización explícita del usuario. Los tests usan un AdGuard falso (`httptest`).
- **Stack:** biblioteca estándar (`net/http` con el ServeMux de Go 1.22+, `html/template`), SQLite sin CGO
  (`modernc.org/sqlite`), `golang.org/x/crypto/bcrypt`. Sin frameworks web. Zona horaria por defecto
  `America/Santiago`.
- **Puerto:** el programa escucha en `:8090` por defecto, pero si existe la variable `PORT` usa esa
  (cada worktree de agflow tiene su propio `PORT`).
- Antes de abrir un PR: `gofmt -w .`, `go vet ./...` y `go test ./...` en verde.
- Nunca subas `.env`, bases de datos `*.db` ni credenciales.

<!-- agflow:start -->
## Working between agents (agflow)

Several AI agents (Claude Code, Antigravity, one or more sessions of each) work on this repository. Tasks come from a ticket board and each ticket is worked in its own folder. This section is managed by agflow: don't edit it by hand, it is rewritten by `update.sh`.

**Language:** this section is in English, but the project's own rules decide the language of commits, PRs, ticket comments, UI text and your answers to the user. Follow them.

**Session name:** each session (one conversation, one ticket) has a name that marks its tickets on the board. If the user gave you one (usually the name of their terminal tab), pass it to the commands. Otherwise leave the session out: `.agflow/crew` builds `<agent>-<4 chars of the session id>-t<ticket>`, e.g. `claude-fd71-t12` (`.agflow/crew ticket whoami <n>` prints it). After `take`, tell the user the name so they can name their tab the same. Two sessions never share a name.

### Branches, PRs and deploys

- `develop` integrates, `main` is what's published. Never push straight to `main` or `develop`.
- One ticket = one new branch from `origin/develop` = one PR **against `develop`**. Prefixes: `feat/`, `fix/`, `chore/`. Changes that must ship together go in one PR.
- Before opening or updating a PR, `.agflow/crew check <n>` must pass (the stop hook runs it anyway).
- **Merge into `develop`:** with green CI, merge the PR yourself (this publishes nothing).
- **Deploy only on request:** after the merge **don't ask** whether to deploy; mark the ticket with `.agflow/crew ticket done <n> [<session>]`. The user decides when to publish and asks any session. That session checks `.agflow/crew ticket pending`, opens **one** PR `develop` → `main` with `.agflow/crew ticket publish` (it lists the `in-develop` tickets), waits for CI, merges, checks the deploy finished well and runs `.agflow/crew ticket published`.
- Never commit `.env`, keys or passwords, and never ask for them in the chat.

### Ticket board

- Board: local file board `.agflow/board/board.json` in the main folder (only this machine sees it; use `.agflow/crew ticket show <n>` to read a ticket).
- Labels: `agent:<session>` marks which session took a ticket; `blocked` means it waits for a user decision; `in-develop` means it is merged into `develop` and not yet published.
- Use `.agflow/crew ticket` instead of editing the board by hand:
  - `available`: open tickets nobody took. `mine <session>`: yours. `show <n>`: read one.
  - `take <n> [<session>] <branch>`: claims the ticket (race-safe), moves it to In Progress, comments the branch and creates the worktree. If another session has it, it fails: pick another one.
  - `release <n> [<session>]`: back to Todo (only your own tickets).
  - `done <n> [<session>]`: after the merge into `develop`, marks it `in-develop`.
  - `block <n> "<question>"`: comments the question and marks it `blocked`; then ask the user.
  - `board`: one-call summary (available, in progress, blocked, in `develop`, open PRs).
  - `new "<title>" "<body>"`, `comment <n> "<text>"`, `pending`, `publish`, `published` (the last three only when the user asks to deploy).
- Work only on tickets you took, or on what the user asks you directly. If the user asks for something without a ticket and it's more than a small tweak, create the ticket and take it, so the other agents see it.
- Coordination is written in tickets and PRs, not in chats: it's the only thing every agent reads and it survives closing sessions.

### A ticket's flow

All agents open in the main repo folder. It stays on `develop`, up to date with `.agflow/crew sync`, so it always has every merged change, the kit's included. Nobody commits there: each ticket is worked in a disposable worktree in `.worktrees/` (git-ignored), and pushing straight to `develop` or `main` is blocked.

**To bring the main folder up to date** (the user asks for it, or you merged a PR they asked you to merge), run `.agflow/crew sync` there and nothing else: it pulls when that is safe, installs, builds and does what the stack needs. Don't do those steps by hand, and don't open a worktree or a PR for them. If it stops, tell the user why. An agflow kit PR needs nothing more after its merge.

1. `.agflow/crew ticket available` and look at the open PRs. If you'd touch the same files as another agent's open PR, pick another ticket or tell the user.
2. `.agflow/crew ticket take <n> [<session>] <branch>`, with branch `feat/<n>-short-description` (or `fix/`, `chore/`). It creates `.worktrees/t<n>` from `origin/develop`, ready to work (see the stack notes below).
3. **Plan before coding** with the `agflow-plan` skill: write the plan on the ticket (approach, design, files, risks, verification). If the ticket is **Sensitive**, mark it blocked and wait for the user's approval of the plan before editing anything; otherwise start right away.
4. Go into the folder (`cd .worktrees/t<n>`) and edit, commit and test **only there**: the stop hook recognizes the ticket by that folder. Tests: `.agflow/crew wt test <n> [args]`; other commands in the worktree's environment: `.agflow/crew wt run <n> <cmd…>`.
   **Keep the design simple:** the simplest solution that meets the ticket, in the project's style; reuse what exists; one responsibility per piece; a pattern, layer or dependency only for a need the ticket has now. If you need a piece the plan did not have, comment why on the ticket.
5. If the ticket touches the UI, use the `agflow-verify` skill. Commit, then open the PR with `.agflow/crew pr open <n> --title '<title>' --body '<what changed, why and how it was verified>'`: it pushes the branch and opens it **against `develop`**, tied to the ticket. Write both texts in single quotes. After more commits, run `.agflow/crew pr open <n>` again to push them. That's the handover to the other agents: don't leave context only in your chat.
6. Wait for CI (`.agflow/crew pr checks <n> --wait`) and run `.agflow/crew wt smoke <n>`: it starts the app with your code and checks its site answers. If it fails, fix it, push, and run it again. Then merge into `develop` (`.agflow/crew pr merge <n>`) and `.agflow/crew ticket done <n> [<session>]`. The ticket stays open until the change reaches `main`.
7. After the merge: `.agflow/crew ticket finish <n>` deletes the worktree and everything it created. If the ticket is abandoned: `release`, then `finish`.

### Check on stop, blocks and coordination

- **Automatic check:** `.agflow/crew check <n>` checks what the ticket changed against `develop` (tests, formatter, build, `bash -n`, depending on the files). The Stop hook runs it every time you're about to finish (Claude Code: `.claude/settings.json`; Antigravity: `.agents/hooks.json`). If it fails, keep working and fix it. After 3 attempts it lets you finish: comment on the ticket what fails and tell the user. Don't edit the hooks, `.agflow/` or `.agflow.json` to make it pass; if they're wrong, tell the user.
- **Blocks:** reading `.env`, `git reset --hard`, `git clean`, `git stash drop/clear`, `push --force` and pushing straight to `main` or `develop` are blocked (Claude Code: permissions; Antigravity: a PreToolUse hook). Don't work around them.
- **Plans are written on the ticket:** what you decided before coding is part of the handover, like the PR. Sensitive tickets need the user's approval of the plan.
- **Coordinate:** with the `agflow-coordinate` skill, on the user's request, one session reviews the board, turns requests into well-defined tickets and publishes when asked. It doesn't code tickets.
- **One session per ticket:** when the ticket is finished, close the session. Long conversations cost more tokens on every message.

### Antigravity's terminal sandbox

In Antigravity's auto mode your commands run in a sandbox that sees only the workspace (plus the main checkout and the kit agflow adds) and has no network, no Docker and no programs from `~/.local/bin`. This project's rules tell you to run these **outside the sandbox** (`BypassSandbox: true`), because they need those things:

- `.agflow/crew …` (every subcommand: it reads the board, runs the stack's tools and the checks);
- `gh …`, and git commands that reach the remote: `git fetch`, `git pull`, `git push`;
- the stack's own host tools named in the stack notes below.

Run each of them as its own command, not chained with `&&` or `;` to other steps, so only that step leaves the sandbox. Everything else (reading and editing files, local git such as `status`, `diff`, `add`, `commit`) stays in the sandbox. If a command fails with a sandbox error (a path that exists is missing, no network, command not found), run that one step again outside the sandbox. The command guard and the blocks above apply the same inside and outside the sandbox. In Claude Code this section does not apply.

### Rules to not step on each other

- Don't switch branches or run `git stash`, `reset` or `checkout` in the main folder or in a worktree that isn't yours (`.agflow/crew wt list` shows them).
- A branch can be checked out in only one worktree at a time.

### Stack notes: Go on PHP DevForge

- Go is **not on the host PATH**: it runs in DevForge's Go container. For a ticket, always go through its worktree: `.agflow/crew wt run <n> <cmd…>` (it runs `forge run --go -C <worktree>` for you, with `PORT` set to the worktree's own port), e.g. `.agflow/crew wt run <n> go mod tidy`.
- Tests: `.agflow/crew wt test <n> [args]` runs `go vet ./... && go test ./...`; extra args go to `go test` (e.g. `-run TestName -v`).
- Format with `.agflow/crew wt run <n> gofmt -w .` before committing: the check fails on any changed `.go` file that `gofmt -l` lists.
- The program must listen on the port in `PORT`.

**Checking in the browser** (agflow-verify skill):
- Each worktree's program runs as a forge app at `https://parental-guard-t<n>.phpforge.dev`, started when the worktree was made. It does not reload by itself: after changing code, run `.agflow/crew wt setup <n>` (it rebuilds and restarts the app; when the build fails the old one keeps serving and the error is printed).
- If the page does not answer, read the app's log: `forge app logs <app>`, where `<app>` is the first part of the site's host (`.agflow/crew wt url <n>`).
<!-- agflow:end -->
