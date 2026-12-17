# Nowt OAuth Plugins

Nowt supports three kinds of OAuth authentication plugins out of the box:

1. **Built-in plugins**:
   - `chatgpt` — Sign in with ChatGPT (OpenAI dynamic client PKCE flow)
   - `google` — Google Cloud Application Default Credentials (`gcloud` ADC, service accounts, metadata server, or OAuth PKCE)
   - `copilot` — GitHub Copilot OAuth Device Code flow + Copilot token exchange

2. **Declarative JSON plugins** (`$NOWT_HOME/plugins/auth/*.json`):
   Drop a `.json` file into `~/.nowt/plugins/auth/` (or `%USERPROFILE%\.nowt\plugins\auth\` on Windows).
   Supported `flow` values:
   - `"pkce"` — Authorization Code + PKCE (`S256`) with loopback redirect on `127.0.0.1`
   - `"device_code"` — RFC 8628 Device Authorization Grant
   - `"client_credentials"` — Machine-to-machine OAuth2 client credentials

3. **Executable plugins** (`nowt-auth-<name>` / `nowt-auth-<name>.exe`):
   Place an executable in `$NOWT_HOME/plugins/auth/` or anywhere on `PATH`.
   Nowt communicates via JSON on stdin/stdout with `"op": "manifest" | "login" | "refresh" | "logout"`.

## Usage

```bash
nowt auth plugins            # List all discovered plugins and sign-in status
nowt login <plugin-name>     # Sign in using any plugin
nowt logout <plugin-name>    # Sign out and revoke token if supported
```

In `config.json`, set `"auth": "oauth:<plugin-name>"` (or `"auth": "<plugin-name>"`) to use a plugin for a connection or session.
