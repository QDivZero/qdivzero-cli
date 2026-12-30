<p align="center"><img src="assets/qdiv0-mark.png" alt="QDivZero" width="256"></p>

# qdivzero-cli

Command-line client for the QDivZero API (https://api.qdiv0.com), built on the qdivzero-go SDK.

[![CI](https://github.com/QDivZero/qdivzero-cli/actions/workflows/ci.yml/badge.svg)](https://github.com/QDivZero/qdivzero-cli/actions/workflows/ci.yml)
[![Releases](https://img.shields.io/github/v/release/QDivZero/qdivzero-cli)](https://github.com/QDivZero/qdivzero-cli/releases)

## Install

- **Install script**: installs the latest release to `~/.local/bin`:

  ```sh
  curl -fsSL https://raw.githubusercontent.com/QDivZero/qdivzero-cli/main/scripts/install.sh | sh
  ```

- **Homebrew** (macOS/Linux): `brew install QDivZero/tap/qdivzero`
- **Binaries**: download directly from [GitHub Releases](https://github.com/QDivZero/qdivzero-cli/releases)

## Configure

Configure authentication before using the CLI:

- **API key (recommended)**: `qdivzero configure --api-key <key>` — switches to API-key auth (clears the token); sent as `Authorization: Bearer <key>` on every request
- **Sign in**: `qdivzero login --email <email>` — prompts for a password and, when required, a TOTP code. Successful login stores the session cookies.
- **Interactive**:

  ```sh
  qdivzero configure
  ```

- **Non-interactive**:

  ```sh
  qdivzero configure --token <token>
  qdivzero configure --email <e> --password <p>
  ```

Use `--force` to overwrite an existing credentials file. The CLI writes `~/.qdivzero/credentials`, shared with all qdivzero SDKs.
The `--token` value is a session access-cookie value. When the API rotates a
session during a command, the CLI saves the updated cookies for later invocations.

## Usage

| Command | Description |
| --- | --- |
| `qdivzero me` | Show the authenticated user |
| `qdivzero accounts list` | List accounts |
| `qdivzero instances list\|show\|start\|stop\|delete\|create` | Manage GPU instances; `create` deploys models and requires `--huggingface-repo-id` |
| `qdivzero serving-endpoints list\|create` | Manage serving endpoints |
| `qdivzero models list` | List models |
| `qdivzero api-keys list\|create\|revoke` | Manage API keys |
| `qdivzero chat [prompt]` | Chat with a model; interactive REPL without a prompt, one-shot with one; SSE streaming with `--model`/`--max-tokens`/`--temperature`/`--no-stream`/`--list-models` |
| `qdivzero custom dev <deployment-id> [file]` | Sync local edits with a running Custom Dev deployment |
| `qdivzero version` | Print CLI and SDK versions |

The global flag `--json` produces machine-readable output for any command.

## Examples

```sh
# Configure with an access token
qdivzero configure --token <token>

# List instances
qdivzero instances list

# Deploy a model on a GPU instance
qdivzero instances create --name my-gpu \
  --huggingface-repo-id TheBloke/Mixtral-8x7B-Instruct-v0.1-GGUF --serverless

# Start an instance
qdivzero instances start <id>

# List models
qdivzero models list

# One-shot chat
qdivzero chat --model <model-id> "explain HTTP"

# Interactive REPL
qdivzero chat --model <model-id>

# Machine-readable output
qdivzero instances list --json
```

### Custom Dev

Start a Custom Python deployment in **Dev mode**. In the console, use
**Connect agent** to get the deployment ID and its Dev token. The CLI
prompts for the token without echoing it, or reads `QDIV0_DEV_TOKEN` for
non-interactive use. The Dev token grants permission to replace and run the
deployment's source; keep it private.

```sh
# Set DEPLOYMENT_ID to the ID from the console.
qdivzero custom dev "$DEPLOYMENT_ID"           # watch ./app.py
qdivzero custom dev "$DEPLOYMENT_ID" local.py  # watch a different local path
```

If the file is missing, the CLI downloads the active source. If an existing
file differs, it uploads the local version as soon as the watch starts. Save
edits to reload the application without rerunning model setup. A rejected
edit leaves the last working source active; fix the local file and save
again. If a save conflicts with another client's edit, the watch stops so
you can reconcile the edits before reconnecting.

To rerun setup on the active remote source, run this in a separate terminal
after your edits have synced:

```sh
qdivzero custom dev "$DEPLOYMENT_ID" --force-reload
```

Forced reload interrupts inference while setup runs. Ctrl+C stops the local
watch or status polling; the deployment stays running. Interrupting a forced
reload exits with an error because setup has not been confirmed. Use `--json`
for newline-delimited JSON progress events.

## Development

```sh
go build ./...
go test ./...
go vet ./...
gofmt -l .
```

Build a single binary:

```sh
go build -o qdivzero main.go
```

### Release

Tag a release with `v*` and goreleaser builds binaries and updates the Homebrew tap. Publishing the Homebrew formula requires the `GORELEASER_TOKEN` secret.

## License

[MIT](LICENSE)
