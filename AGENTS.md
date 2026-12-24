# AGENTS.md

`ach` is a macOS-only Go CLI for people who keep several Claude Code and Codex subscription accounts. It launches any registered account per process without touching the global login, continues a conversation on another account (or the other tool) by writing a read-only snapshot of it (the handoff artifact) and launching the target account on that snapshot, shares settings between accounts, and shows Claude usage. The menu UI is Traditional Chinese; see `README.md` for user-facing behavior, which calls the action 接續對話 and the data 對話快照. Command names and internal identifiers keep `handoff`.

Implementation, testing, release and install conventions live in `skills/development-guide`, `skills/release` and `skills/install`. Read the matching one before working; this file does not repeat them.

## Commands

- Build: `go build ./...`; release binaries: `make build` (writes `dist/ach-darwin-{arm64,amd64}`).
- Test everything: `go test ./...` (`make test` is the same).
- One test: `go test ./internal/menu/ -run TestChatEscStepsBackOneLevelAtATime -v`.
- Format changed files with `gofmt`; `go vet ./...` is clean.
- Run a local build against a throwaway registry: `go build -o /tmp/ach ./cmd/ach && /tmp/ach menu --registry <tmp>/accounts.json` (also `--usage-dir`; `ACH_CONFIG_DIR` moves the whole config dir).
- A release is only a pushed `vX.Y.Z` tag; `.github/workflows/release.yml` builds and publishes. Pushing `main` releases nothing.

## Architecture

`cmd/ach/main.go` parses subcommands (`menu` is the default, plus `h`/`quick-handoff`, `create`, `handoff`, `launch`, `usage`, `accounts`, `uninstall`) and calls into `internal/`:

- `registry`: `accounts.json` with schema validation, a cross-process `flock` plus atomic writes, and account CRUD. A corrupt file is backed up and the run stops, never rewritten. Also owns shared-settings symlinks (`settings.go`) and the Claude `.claude.json` project-trust merge (`trust.go`). `DisplayOrder`/`Rows` define the one account order every list uses.
- `session`: finds Claude (`<home>/projects/<project-id>/*.jsonl`) and Codex (`<home>/sessions/**`, matched by recorded cwd) conversations for a project, and looks a conversation up by id fragment across an account. `ErrNoSessions` separates "nothing to list" from "could not read".
- `handoff`: snapshots a source JSONL into `<project>/.agent-handoffs/<id>/` (`source.jsonl`, `transcript.md`, `manifest.json`), built in a private temp dir and published atomically. The source session is only read.
- `provider`: `syscall.Exec`s into `claude`/`codex` with the account's `CLAUDE_CONFIG_DIR`/`CODEX_HOME`, through the user's shell so project wrappers still apply; also cached auth checks. Launching never returns on success. `LaunchNew` is the strict variant behind `ach launch` (`cmd/ach/launch.go`), the non-interactive entry for automation: a fresh conversation on one named account, with an allowlist of permission flags per provider and no fallback directory. `ach launch` reads no conversation and writes no file, so it uses `registry.Peek` and an uncached login check; exit 2 is a wrong call, exit 1 anything else. The new entry must end on the named account or not start: `newSessionEnvironment` drops inherited credential and provider variables (`claudeIdentityEnv`, `codexIdentityEnv`) for both `NewSessionAuthStatus` and the launch, and `newSessionShellArgs` repeats that after the startup files, then stops if the provider command is a shell function of any shape: helpers, `local -x` and `env` defeat every lock the script could take, so only an external command is launched (an alias is never applied). A wrapper script on `PATH` is not detectable; `TestLaunchNewCannotSeeInsideAWrapperScriptOnPath` pins that limit. Not covered by tests: `apiKeyHelper`, profiles outside the account home, a `DEBUG` trap or `hash` entry from a startup file. The other entries keep `environment` and `shellLaunchArgs` unchanged. Each caller resolves its own directory before `launchThroughShell`: only `ResumeSession` uses `launchDir`'s fallback. `--prompt-file` content still becomes a provider argv element visible in `ps`; the 64 KiB limit counts raw bytes and bounds the read.
- `menu`: every interactive flow, driven by `fzf` subprocesses (`pickKey`, `pickSession`, `readLine`). Flows are step loops where `errCancelled` (ESC) steps back one level: a sub-flow returns it and its caller re-opens its own picker, so a new flow does the same rather than exiting. `warn` reports a correctable failure and keeps the current picker open. Every picker goes through `fzfArgs`; the path bar comes from `breadcrumb` and its ESC hint from `escHint`, so a new level adds a crumb constant instead of literal text. Paths shown on screen go through `displayPath` (`~/...`); the registry keeps full paths.
- `usage`: reads quota snapshot files written by `ach usage record` (run from a status line) and renders the 查看用量 table. It never calls an API.
- `uninstall`: removes only what ach created.

## Testing the menu

`internal/menu/menu_test.go` drives whole flows with a fake `fzf` script (`fakeFzf` with `key`, `typed`, `cancel`, and `row` for picking a conversation row) that records each call's rows and argv as `rows-N`/`argv-N`. Because a successful flow execs into a provider CLI, `runMenu` runs `menu.Run` in a child test process (`TestHelperRunMenu`). `runWithFakePath` only prepends the fake `bin` to `PATH`, so a real `claude` or `codex` on the machine still counts as installed. To test "CLI not installed", set `PATH` to the fake `bin` plus `/usr/bin:/bin`. Indexes in `rows-N`/`argv-N` count every fzf call from 0, including text input, so inserting a level shifts later indexes. Run a new test against the previous `menu.go` once to see it fail.
