# TODO

Native-parity work against upstream FreeHand (https://github.com/microsoft/FreeHand,
`src/freehand/`). An audit of nowt's native implementation against FreeHand's tree
found items 1-5 fixed in v0.2.12 (message parity, hooks, withdraw/can_resume,
mid-turn persistence, max_turns default). The items below are real FreeHand features
that nowt does not have yet; each has background (what FreeHand does), why we want it,
and a rough plan.

Not porting (intentional divergences - do not re-flag in audits): FreeHand's Python
packaging plumbing (`managed.py`, `pip_updates.py`, `tool_updates.py`, `daemon.py`),
`terminal_theme.py`, `copilot_bridge.py`, `web/` JS bundle (nowt has its own server
and HTML export), `session_search.py` (web search box only), `rewinds.py` (nowt's
control server has rewinds), `style.py`/`meter.py` (nowt has its own theme/slam),
`model-icons.json`/`model-metadata.json` (nowt has `internal/models`), and the
richer `gitflow.py`/`workbench.py`/`connections.py` (nowt's simpler versions).

## 6. `request_user_input` tool (FreeHand `questions.py`)

Status: DONE (v0.2.13). `internal/runtime/questions.go` (spec + Questions store), `internal/tui/questions.go` (modal chain host), Agent.UserInput wiring (prompt line `Tools: bash, request_user_input.`, tool spec, dispatch, finish_turn expiry), `request_user_input` config flag (default true). Control-server/web question UI is not wired yet.

Background. FreeHand offers the model a `request_user_input` function (Responses
function schema, `strict: false`). The model sends one to three short questions in
one call; each accepts one option or free text. `wait=true` waits for the reply now,
`wait=false` (default) returns a `request_id` so the model keeps working on
independent steps while replies arrive. Answers arrive later as **user messages**,
not as a second tool result. Unanswered requests without a draft expire when the turn
ends; while a request is pending the model may only `append` new, independent
questions. The tool description tells the model to ask only when missing
information, preferences or genuine ambiguity cannot be resolved by exploration.

Plan.
- `internal/runtime/questions.go`: the tool schema, a `Questions` store (validate
  args, pending map keyed by request id, receipts, `pending_id`, `answered`,
  `finish_turn`, reopen/drafts).
- Offer it in `Agent.Tools` only for interactive sessions (FreeHand appends the spec
  only when a host answers questions).
- Host side: TUI asks with the existing `NewAskModal`/`NewSelectModal` chain;
  answers appended as user messages (reuse `AddUserContext`, which journals
  `context_only`).
- Control server: expose pending questions over the existing hub so the web UI can
  answer them.

## 7. `btw` side question (FreeHand `btw.py`)

Status: not started.

Background. One disposable read-only continuation: copy the transcript, append a
"separate, read-only side question ... tools are unavailable" prompt, call the model
with no tools, 120 s timeout. Only the provider's prompt cache is shared with the
main turn. Distinct messages for: not supported, timed out (2 min), cut off, the
model tried to call a tool, empty answer, refusal.

Plan.
- `internal/runtime/btw.go`: build an isolated agent (same pattern as compaction's
  summary call) with the copied transcript, `Tools: []`, the btw prompt, and the
  timeout; validate the reply (no tool calls, not refused, not empty).
- TUI: `/btw <question>` slash command; show the answer as a notice (not the
  transcript).
- Test: fake provider asserting the request carries no tools and what the reply
  mapping returns.

## 8. MCP OAuth + `mcp login` / `mcp logout` (FreeHand `mcp_oauth.py`)

Status: not started; defer until an OAuth-protected HTTP MCP server is in use.

Background. An HTTP MCP server that wants OAuth answers 401 with
`WWW-Authenticate: Bearer resource_metadata="..."`. FreeHand signs in on that first
401, stores the token per server, and renews it on expiry; `mcp login NAME` and
`mcp logout NAME` manage the sign-in. nowt has `mcp list/add/remove/tools/call` and
no `login`/`logout`, and the HTTP client always sends whatever headers were
configured at add time.

Plan.
- `internal/mcp/oauth.go`: challenge parsing, metadata fetch, token store (in the
  existing `~/.nowt/auth.json` or a sibling), refresh on expiry.
- `internal/mcp/mcp.go` `Http`: inject the bearer token; on 401 run the sign-in flow
  if a host callback is set.
- `internal/cli/cli.go`: `mcp login NAME` / `mcp logout NAME`.
- Test: httptest server answering 401 once then 200.

## 9. Config: cache keepalive + `status_line_command`

Status: not started; low priority.

Background. FreeHand's `cache_keepalive_s` (default 240) sends a cheap keepalive
request on the idle connection so the provider's prompt cache stays warm, up to
`cache_keepalive_max` times (unset = unlimited). `status_line_command` is a
user-configured shell command (with `timeout_s` and `refresh_s`) whose stdout becomes
the terminal footer status. nowt has neither key.

Plan.
- Keepalive: a goroutine in `Agent` while a session is idle between turns (only
  when `prompt_cache_key` is enabled), config keys `cache_keepalive_s`,
  `cache_keepalive_max`; must not touch `last_context_tokens` or journal entries.
- Status line: `hooks.StatusLineCommand()` in `internal/hooks/hooks.go` (reuse the
  `_clamp_timeout` logic); the TUI footer renders its stdout, cached for
  `refresh_s`; disabled when unset.
- Tests: keepalive fires N times then stops; status line command timeout clamps.