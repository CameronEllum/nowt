# FreeHand OAuth Plugins

FreeHand supports three kinds of OAuth authentication plugins out of the box:

1. **Built-in plugins**:
   - `chatgpt` — Sign in with ChatGPT (OpenAI dynamic client PKCE flow)
   - `google` — Google Cloud Application Default Credentials (`gcloud` ADC, service accounts, metadata server, or OAuth PKCE)
   - `copilot` — GitHub Copilot OAuth Device Code flow + Copilot token exchange

2. **Declarative JSON plugins** (`$FREEHAND_HOME/plugins/auth/*.json`):
   Drop a `.json` file into `~/.freehand/plugins/auth/` (or `%USERPROFILE%\.freehand\plugins\auth\` on Windows).
   Supported `flow` values:
   - `"pkce"` — Authorization Code + PKCE (`S256`) with loopback redirect on `127.0.0.1`
   - `"device_code"` — RFC 8628 Device Authorization Grant
   - `"client_credentials"` — Machine-to-machine OAuth2 client credentials

3. **Executable plugins** (`freehand-auth-<name>` / `freehand-auth-<name>.exe`):
   Place an executable in `$FREEHAND_HOME/plugins/auth/` or anywhere on `PATH`.
   FreeHand communicates via JSON on stdin/stdout with `"op": "manifest" | "login" | "refresh" | "logout"`.

## Usage

```bash
freehand auth plugins            # List all discovered plugins and sign-in status
freehand login <plugin-name>     # Sign in using any plugin
freehand logout <plugin-name>    # Sign out and revoke token if supported
```

In `config.json`, set `"auth": "oauth:<plugin-name>"` (or `"auth": "<plugin-name>"`) to use a plugin for a connection or session.
