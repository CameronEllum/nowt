# nowt

```text
 ╭───╮
 │ ╱ │  n o w t
 ╰───╯
```

Minimalist Go coding agent harness: **nowt** but a ~1 KB system prompt, a single shell tool, and a model-editable `transcript.json`. Built as a fast, zero-dependency static binary (`CGO_ENABLED=0`) for Linux (`amd64`) and Windows (`amd64`).

> `nowt` began as a Go port of **[FreeHand](https://github.com/microsoft/FreeHand)**, preserving FreeHand's core philosophy of radical harness simplicity—a minimal ~1 KB system prompt, one shell tool, and a model-editable `transcript.json`. Much of `nowt`'s terminal UI layout and visual design was copied and adapted from **[OpenCode](https://github.com/anomalyco/opencode)**.

---

## Core Design

- **Minimal prompt & tool surface:** One agent loop, one shell tool (`bash` on Linux/macOS, `pwsh`/`powershell`/`cmd` on Windows), and a live-editable `transcript.json`.
- **Single binary, zero runtime dependencies:** No Node, Python, or external daemon required.
- **Session safety & portability:** Per-session YAML configs, workspace trust gates, file snapshots (`/diff` / `/undo` / rewind), OSC 52 clipboard over SSH, and native OSC 7501 status reporting for terminal multiplexers like Herdr.

---

## Installation

### Linux / EC2 (`amd64`)

**Public repository:**
```bash
mkdir -p ~/.local/bin
curl -fsSL https://github.com/CameronEllum/nowt/releases/latest/download/nowt-linux-amd64 -o ~/.local/bin/nowt
chmod +x ~/.local/bin/nowt
```

**Private repository (using GitHub CLI):**
```bash
mkdir -p ~/.local/bin
gh release download -R CameronEllum/nowt -p nowt-linux-amd64 -O ~/.local/bin/nowt --clobber
chmod +x ~/.local/bin/nowt
```

Ensure `~/.local/bin` is on your `PATH`, then verify the install:
```bash
nowt --version
nowt doctor
```

### Windows (`amd64`)

Download `nowt-windows-amd64.exe` from the [GitHub Releases](https://github.com/CameronEllum/nowt/releases) page (or build locally with `.\build.ps1`).

### Build from Source

Requires Go `1.26.0+` (see `go.mod`):

```bash
# Linux / macOS
CGO_ENABLED=0 go build -o nowt ./cmd/nowt

# Windows (builds both nowt.exe and nowt-linux-amd64)
.\build.ps1
```

---

## Authentication & Provider Setup

Nowt supports OAuth plugins (`chatgpt`, `copilot`, `google`) and 20+ API-key / cloud services (`openai`, `anthropic`, `opencode-go`, `openrouter`, `gemini`, `deepseek`, `kimi`, `qwen`, `zai`, `minimax`, `xai`, `groq`, `mistral`, `bedrock`, `bedrock-openai`, `azure`, `azure-claude`, `vertex`, `vertex-claude`).

### Interactive / EC2 SSH Login
```bash
# Interactive setup (pass --default to make this provider the default)
nowt login opencode-go --default
nowt login openai --default
nowt login anthropic --default

# Headless / SSH OAuth (prints auth URL/device code instead of opening a browser)
nowt login chatgpt --no-browser --default
nowt login copilot --no-browser --default
```

### Environment Variables (Zero Interactive Prompting)
Set the provider's key env var directly and override flags on launch if desired:

```bash
export OPENCODE_API_KEY="..."
nowt --provider openai-chat --api-base https://opencode.ai/zen/go/v1 --api-key-env OPENCODE_API_KEY --model deepseek-v4.1-flash
```

Common env vars: `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `OPENCODE_API_KEY`, `OPENROUTER_API_KEY`, `GEMINI_API_KEY`, `DEEPSEEK_API_KEY`, `AWS_BEARER_TOKEN_BEDROCK`.

Verify credentials and environment health anytime:
```bash
nowt status
nowt doctor
```

---

## Configuration

- **Global config:** `~/.nowt/config.yaml` (or `$NOWT_HOME/config.yaml`; falls back to legacy `config.json` if present)
- **Per-session config:** `~/.nowt/sessions/<session-id>/config.yaml`

### Locating, Viewing & Editing Config

| Environment | View Config & Paths | Path Only | Open in `$EDITOR` |
| --- | --- | --- | --- |
| **CLI** | `nowt config` | `nowt config path` | `nowt config edit` |
| **TUI** | `/config` | `/config path` | `/config edit` |

`nowt config path` is handy in scripts or shell pipelines, e.g.:
```bash
$EDITOR "$(nowt config path)"
```

### Key Settings (`~/.nowt/config.yaml`)

| Key | Default | Description |
| --- | --- | --- |
| `provider` | `openai-responses` | `openai-responses`, `openai-chat`, `anthropic`, or `copilot` |
| `model` | `gpt-6.1-sol` | Default model ID |
| `reasoning_effort` | `high` | `none`, `low`, `medium`, `high`, `xhigh`, `max` |
| `max_line_width` | `120` | Max wrapped text width in conversation & composer (`0` = full terminal width); panels still stretch edge-to-edge |
| `theme` | `auto` | `auto`, `grit`, `moor`, `dark`, `light` |
| `busy_submit_mode` | `queue` | Action when pressing `Enter` while busy: `queue` (run after turn) or `steer` (redirect mid-turn) |
| `plan_mode` | `false` | Per-session read-only Plan Mode flag |
| `plan_file` | `""` | Custom plan markdown path (default `<session>/plan.md`) |
| `notify_sound` | `false` | Audio chime on completed turn (terminal `\a` over SSH) |
| `notify_sound_volume` | `50` | Chime volume (`0`–`100`) |
| `notify_sound_style` | `still` | Chime preset: `still` (single settled tone), `settle` (E4→C4), `tap` (wood knock) |
| `bash_timeout_s` | `120` | Shell tool command timeout (seconds) |
| `max_turns` | `null` | Optional per-turn step limit |
| `max_cost_usd` | `null` | Optional USD spend cap per turn |

---

## Usage

### Interactive TUI
```bash
nowt                      # Continue latest unlocked session in cwd (or start a fresh one)
nowt --no-continue        # Always start a new session
nowt --resume [ID]        # Resume latest or ID-prefix session
nowt --fork --resume ID   # Fork a saved session into a new one
nowt "inspect this repo"  # Launch TUI and submit an initial prompt
```

Exit retains the last 10 non-blank lines on screen followed by the session ID and `nowt --resume <id>` command.

### Headless / Scripted CLI
```bash
nowt -p "summarize failed tests"
echo "explain main.go" | nowt -p -
nowt -p "fix lint errors" --json   # Emits NDJSON progress/result events
```

Other useful CLI subcommands: `nowt sessions [list|export|rm]`, `nowt trace [ID]`, `nowt models [--sync]`, `nowt stats [--days N]`, `nowt mcp [list|add|remove|tools|call]`, `nowt gc [--days N] [--dry-run]`, `nowt acp`, `nowt web [--port N]`.

### Local rebuild (`nowt rebuild` / `/rebuild`)
Rebuild the binary from the current source tree while nowt is running:

```bash
nowt rebuild      # CLI
/rebuild          # TUI slash command (also listed in /help)
```

- **Windows:** the running `nowt.exe` cannot be overwritten, so it is first renamed to `nowt-<date-time>.exe` (e.g. `nowt-20260101-120000.exe`) and the new build takes the original `nowt.exe` name. The running process keeps executing from the renamed file; the next start uses the new binary.
- **Linux/macOS:** the binary is replaced in place via rename.
- If the build fails, the original binary is restored from the backup.
- The module root is found by walking up from the executable (or cwd) to a `go.mod` declaring `module nowt`, so it must be run from a checkout of this repository with Go available.
- Commands that reference the binary (e.g. `nowt mcp ...` in the model's shell) keep using the canonical `nowt.exe`, even after the running exe was renamed.
### Plan Mode (`Shift+Tab`, `/plan`, `/build`)
Stop eager models from editing files before a design is ready—without adding extra tools or heavy workflows:
- Press **`Shift+Tab`** (or run `/plan` / `/build`) to toggle between **`Plan`** (amber indicator) and **`Do`** (build mode).
- While in `Plan` mode:
  - Nowt injects a short read-only instruction and blocks mutating shell commands (`rm`, `mv`, `cp`, `sed -i`, redirections, `git commit`/`checkout`/`reset`, package installs, etc.).
  - The model can still write long, detailed plans to **`$NOWT_PLAN_FILE`** (default `<sessionDir>/plan.md`) using standalone `cat <<'EOF' > "$NOWT_PLAN_FILE"` writes without cluttering `git status`.
  - Use `/plan open` to edit the plan in `$EDITOR`, or `/plan path <file>` to point `$NOWT_PLAN_FILE` at a specific file.
  - Press **`Shift+Tab`** to switch back to Build mode and tell the model to implement the plan.

### Queue vs. Steer (`Alt+S`, `/queue`, `/steer`)
- **`queue` (default):** Pressing `Enter` while the model is working stacks follow-up prompts cleanly until the current turn finishes, then dispatches them in order (`/queue clear` drops pending prompts; errors/`Esc` pause the queue).
- **`steer`:** Redirects the active turn right away (via WebSocket `response.steer` where supported, or at the next model loop step).
- Press **`Alt+S`** or run `/steer [msg]` / `/queue [msg|clear]` to switch modes or send a one-off command.

### Audio Notifications (`/sound`)
- Off by default; enable with `/sound on`, `/sound <1-100>` (sets volume and previews), or pick a calm non-rising preset:
  - `/sound still` — single settled D4 tone *(default)*
  - `/sound settle` — gentle E4→C4 downward cadence
  - `/sound tap` — brief damped wooden knock
- Combine options cleanly (e.g. `/sound settle 35`). Over SSH, Nowt emits terminal `BEL` (`\a`).

### Keyboard Shortcuts & Slash Commands

| Shortcut | Action |
| --- | --- |
| `Shift+Tab` | Toggle `Plan` (read-only) / `Build` mode |
| `Alt+S` | Toggle busy submit mode (`queue` / `steer`) |
| `Alt+P` | Switch model / reasoning effort |
| `Ctrl+P` | Open command palette |
| `Ctrl+O` | Cycle command output view (summary → expanded → hidden) |
| `Ctrl+F` / `Ctrl+R` | Search transcript / reverse search input history |
| `Ctrl+G` / `Ctrl+V` | Edit draft in `$EDITOR` / attach an image from the clipboard |
| `Ctrl+J` / `Alt+Enter` | Insert newline in composer |
| `Ctrl+Z` / `Ctrl+Shift+Z` (or `Ctrl+Y`) | Undo / redo edit in the composer |

| `Esc Esc` | Rewind workspace files or conversation to a checkpoint |
| `Esc` / `Ctrl+C` ×2 | Stop current turn / exit |
| `?` (empty input) | Show shortcut sheet |

### Attaching images

- `Ctrl+V` / `Alt+V` (or `/paste`) attaches an image from the OS clipboard (PNG, JPEG, GIF or WebP). In Windows Terminal, Ctrl+V is intercepted as a terminal paste; if the clipboard holds an image the empty bracketed paste is detected and the image is attached automatically.
- Pasting or dropping a file path (or a `file://` URI) that points at an image attaches it instead of inserting the path as text.
- Each attachment becomes an `[Image #N]` token in the composer and is sent with the turn. The same image pasted twice is de-duplicated, and at most 8 images ride on one prompt.
- Each image is validated and downscaled to fit `image_max_bytes` (default 4 MB, minimum 1 KB; see `/config`).
- Images are forwarded to external backends too, including OpenCode (`files` parts with data URIs).
Common slash commands: `/plan`, `/build`, `/config`, `/status`, `/model`, `/effort`, `/diff`, `/undo`, `/copy`, `/fork`, `/new`, `/resume`, `/rename`, `/context`, `/thinking`, `/skills`, `/mcp`, `/theme`, `/width`, `/sound`, `/usage`, `/export`, `/help`, `/quit`. Prefix `!cmd` to run a shell command and share its output with the model, `!!cmd` to run privately, and `@file` to fuzzy-complete workspace paths.

---

## EC2 & Herdr Multi-Pane Workflow

Nowt works out of the box inside **Herdr** (and `tmux` / SSH terminals) with no plugin required:

- **Native Herdr Sidebar Status (OSC 7501):** Bubble Tea `ProgramStatus` reports `idle`, `working`, `done`, and `error` (`app=nowt`) directly through the PTY stream alongside terminal window titles (`nowt`, `nowt · plan`, `● nowt · working`).
- **Safe Parallel Panes (`tui.lock`):** Each open TUI pane holds `.state/tui.lock` on its session. Opening a second Herdr pane in the same directory checks `session.IsActive` and starts a fresh session automatically instead of colliding on `--continue`. Use `nowt --resume` to reattach intentionally.
- **SSH Clipboard (OSC 52):** `/copy` and mouse drag-selection copy over SSH to your local clipboard when `SSH_CONNECTION` or `SSH_TTY` is set.
- **Selection & Copy:** drag-select copies from the transcript, activity line, composer edit box, the model/effort/mode meta row, and the bottom footer. Clickable items fire on click (press+release without a drag); dragging over them selects their text instead. In the composer meta row the model, effort, queue/steer mode and the trailing **FreeHand / OpenCode** agent-loop label are clickable; the mode label opens a dialog to switch backends. `Ctrl+C` copies the active selection and `Esc` clears it. Dragging inside the composer selects composer text (highlighted); `Ctrl+C` copies it, `Ctrl+X` cuts it (one undo step).

---

## Backends (Native / OpenCode)

Nowt's terminal UI can drive either its own **native** agent loop (the FreeHand-style one-shell-tool loop) or an **OpenCode v2 server** over HTTP + SSE.

| | Native | OpenCode |
| --- | --- | --- |
| Agent loop | `nowt` (`internal/runtime`) | the OpenCode server process |
| Transcript file, prompt, shell tool | owned by nowt | owned by OpenCode |
| `/undo`, rewind, context edit | yes | no (capability-gated with a notice) |
| Plan mode | yes | when the backend advertises plan mode |
| Models / sessions / permissions / diff | yes | yes (via the backend) |

Select it with flags, the slash command, or persisted settings:

```bash
nowt --backend opencode            # attach to a running OpenCode server (auto-discovered)
nowt --opencode http://127.0.0.1:PORT   # or point at an explicit server URL
```

```
/backend                           # show the active backend
/backend opencode [url]            # switch to the OpenCode server
/backend native                    # switch back to the native loop
```

The bottom footer shows the backend name when it is not native. Native-only commands refuse cleanly on a backend that does not declare the capability, instead of failing silently.

See **Backends** in [`internal/backend/backend.go`](internal/backend/backend.go) for the interface and `Capabilities` contract.

---

## Instructions, Skills, Custom Commands & MCP

On first launch in a directory, Nowt prompts once to trust the workspace (`Y/n`). When trusted, project instructions, project skills, and project commands are loaded. The block below is prepended to the **first message of a fresh session** as `<context>` in every native path (interactive TUI, headless, control server, ACP); resumed sessions do not repeat it, and in OpenCode backend mode the server does its own discovery from the session directory:

- **`AGENTS.md` (with `CLAUDE.md` fallback):** Loads `~/.nowt/AGENTS.md` globally, plus every directory from the git root down to `cwd`.
- **Skills (`SKILL.md`):** Discovered in:
  1. `~/.agents/skills/<name>/SKILL.md`
  2. `~/.nowt/skills/<name>/SKILL.md` *(overrides global `.agents` on matching names)*
  3. `<gitRoot>/.agents/skills/<name>/SKILL.md` and `.nowt/skills/<name>/SKILL.md`
  4. `<cwd>/.agents/skills/<name>/SKILL.md` and `.nowt/skills/<name>/SKILL.md`
  - Discovered skills are listed inside `<skills>` with an instruction telling the model to read matching `SKILL.md` files automatically, and are also callable directly as `/<skill-name> [args]`. List them with `/skills` or `nowt skills`.
- **Custom Markdown Slash Commands:** Place `.md` files in `~/.nowt/commands/` or `.nowt/commands/` (built-in prompts also include `/init` and `/review`).
- **MCP Servers:** Manage stdio/HTTP MCP servers with `nowt mcp [list|add|remove|tools|call]` and inspect them in the TUI with `/mcp`.

---

## Origins & Credits

- **FreeHand** (Microsoft Research) — the original harness this project ports: <https://github.com/microsoft/FreeHand>
- **OpenCode** — terminal UI layout and visual design adapted from: <https://github.com/anomalyco/opencode>

---

## Releases (Maintainers)

Tagging `v*` triggers [`.github/workflows/release.yml`](.github/workflows/release.yml) to run `go test -count=1 -p 4 ./...`, stamp `nowt --version` via `-ldflags`, cross-compile `nowt-linux-amd64` and `nowt-windows-amd64.exe` with `checksums.txt`, and publish a GitHub Release:

```bash
git tag v0.2.1
git push local v0.2.1
```
