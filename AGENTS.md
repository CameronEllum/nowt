# Rules for coding agents in this repository

nowt is a Go coding-agent harness. FreeHand and nowt load this file into the first message of a
session started here (when the folder is trusted), so it is the place for commands and rules that
every agent should know.

## Commands

```bash
# tests (run from the repository root)
go test ./internal/tui/ ./internal/backend/     # targeted packages while iterating
go test ./...                                   # full suite
go vet ./...                                    # vet

# build
.\build.ps1                                     # Windows: nowt.exe + nowt-linux-amd64 (stamped from git tag)
CGO_ENABLED=0 go build -o nowt ./cmd/nowt       # Linux/macOS
```

- `go test` and `go build` must run with `GOOS`/`GOARCH` unset on the host. `build.ps1` sets them
  globally for the process; if you ran it in your shell, clear `$env:GOOS` / `$env:GOARCH` before
  `go test` or you will get `not a valid Win32 application`.
- `gofmt -l` reports several pre-existing files as unformatted (`math.go`, `modals.go`, `tui_test.go`,
  `app.go`, ...). Do not run `gofmt -w` over a whole file you only touched one line of: it re-aligns
  unrelated struct columns and blows up the diff. Format only the lines you add, or `gofmt -w` a new file.

## Updating the running binary

If you changed Go source while a nowt session is running, the running `nowt.exe` is locked (Windows
cannot overwrite a running binary).

- **In-session:** `/rebuild` (TUI) or `nowt rebuild` - renames the running exe to
  `nowt-<YYYYMMDD-HHMMSS>.exe`, builds a new `nowt.exe` from this checkout, and the next start uses it.
  If the build fails, the original binary is restored. Requires Go and a source checkout (it finds the
  module root from `go.mod`).
- **Manual, from another shell:** build to a temp name (`go build -o nowt-new.exe ./cmd/nowt`), then
  rename the running `nowt.exe` and move the new one into place:
  ```powershell
  Rename-Item nowt.exe "nowt-$(Get-Date -Format yyyyMMdd-HHmmss).exe"
  Move-Item nowt-new.exe nowt.exe
  ```
  The running session keeps executing from the renamed file; restart nowt to pick up the new build.
- `nowt update` is different: it downloads a published GitHub release binary (`nowt update --check` to
  compare versions). Use `rebuild` for local source changes.

## Layout

- `cmd/nowt/`: entry point. `internal/cli/`: argument parsing, subcommands, headless (`-p`).
- `internal/runtime/`: the native agent loop (`agent.go`), providers (`provider_*.go`), compaction,
  transcript, call traces, self-update (`update.go`) and local rebuild (`rebuild.go`). Compaction is a port of FreeHand's `runtime/compaction.py`: keep prompts
  (SYSTEM/FORMAT/SPLIT_FORMAT), the `<conversation>`/`<previous-summary>` wrappers, the rejected-summary
  fingerprint and the same-turn retry flag in sync with upstream rather than rewording them.
- `internal/tui/`: the Bubble Tea terminal UI - composer (`input.go`), transcript document
  (`logdoc.go`), markdown/math rendering (`theme.go`, `math.go`), slash commands (`commands.go`),
  modals (`modals.go`), mouse/selection and the main model (`app.go`), OpenCode backend bridge
  (`backend_bridge.go`).
- `internal/backend/`: `Backend` interface, `Capabilities`, the OpenCode v2 HTTP+SSE client
  (`opencode.go`), and the remote/short session map (`sessionmap.go`).
- `internal/session/`: sessions, settings, trust, `ContextBlock` (the `<context>` first-message block:
  environment, instructions, skills, MCP note), command/skill discovery.
- `internal/mcp/`: stdio/HTTP/persistent MCP client; the model reaches MCP through the shell tool
  (`nowt mcp tools|call`), never as native tools - keep it that way.
- `internal/snapshots/`: per-turn file snapshots for `/undo` and rewind.
- `internal/platform/`: OS shims (clipboard, process groups, locks, IPC, private file permissions).
- `internal/acp/`, `internal/server/`, `internal/control/`, `internal/workbench/`: ACP agent,
  web API server, session controller, web workbench.

## Conventions

- **One tool is the design.** The model gets exactly one shell tool plus a model-editable
  `transcript.json`. Do not add native tools (MCP included); extend what the shell can reach instead.
- **`Capabilities` gates native-only features.** A `Backend` declares `SupportsUndo`,
  `SupportsContextEdit`, `SupportsPlanMode`, `SupportsPermissions`, `SupportsModels`, `SupportsSteer`,
  `SupportsQueue`, `SupportsDiff`. The TUI checks `m.backendCaps()` before offering `/undo`, rewind,
  `/context` and plan mode; a backend that lacks a capability gets a notice, not a silent failure.
- **Context only on the first message of a session.** `session.ContextBlock` is prepended to the first
  user message by the headless, controller, ACP and TUI (`Model.takeContextPrefix` on `ctxPending`) paths;
  resumed sessions do not repeat it. The TUI passes it via `Agent.SubmitWithPrefix` so the journal and
  transcript keep the raw prompt and the block never replays as a user band. The OpenCode backend gets
  the raw prompt only: the server owns its own instruction/skill discovery.
- **Mouse: click actions fire on release**, not press, so a drag over clickable text selects and
  copies instead. Selection covers the transcript, activity line, composer edit box, meta row and
  bottom footer.
- **Steer mode shows the prompt immediately** and dedupes the later `delivered`/`steered` agent event
  (`pendingSteer` + `consumePendingSteer`).
- **Word wrap**: use the shared wrappers (`WrapText`, the markdown post-pass in
  `RenderMarkdownWithMath`, and `wrapComposerLine`) - they keep block prefixes and never strand a
  short word on its own line. Glamour own word wrap is disabled for that reason.
- **Windows Terminal swallows Ctrl+V** and sends an empty bracketed paste when the clipboard holds an
  image. `PasteStartMsg`/`PasteEndMsg` with no text falls back to the clipboard image read; `Alt+V` and
  `/paste` are the non-intercepted bindings.
- Tests live next to the code (`*_test.go`); pre-existing tests are part of the contract - update an
  assertion when behaviour intentionally changes and say why in the commit message.
