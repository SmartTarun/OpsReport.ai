# Copilot bridge

Lets an Ops-release.ai server use **GitHub Copilot** for the engagement
assistant and the coding agent, with every person answering under their own
GitHub account and Copilot licence. Apache-2.0, like the open core.

The open core has no vendor SDKs, so the [GitHub Copilot SDK](https://github.com/microsoft/copilot-sdk)
lives here, in a separate program. The server sends each question with the
asking person's GitHub token; the bridge runs it as one short Copilot
session for that person, in the SDK's multi-user mode, with no tools, no file
access and no shell. It never uses a signed-in user or a token from its own
environment.

## Run it

You need Go 1.26 and the GitHub Copilot CLI (`npm install -g @github/copilot`,
or a copy unpacked anywhere).

```sh
cd bridges/copilot
go build -o copilot-bridge .
COPILOT_CLI_PATH=/path/to/copilot ./copilot-bridge      # listens on 127.0.0.1:4319
```

On Windows the runtime is `node_modules/@github/copilot-win32-x64/copilot.exe`.
Instead of `COPILOT_CLI_PATH` you can embed the runtime at build time with the
SDK's bundler (`go tool bundler`).

Then, in the console, Settings, pick **GitHub Copilot** (bridge URL
`http://127.0.0.1:4319`), and have each person connect GitHub under **Your
GitHub Copilot**.

| Setting | Default | |
|---|---|---|
| `-addr`, `COPILOT_BRIDGE_ADDR` | `127.0.0.1:4319` | Listen address. Anything beyond this machine needs a key. |
| `COPILOT_BRIDGE_KEY` | none | Shared secret; put the same value in the provider's key field |
| `-data`, `COPILOT_BRIDGE_DATA` | user cache folder | The runtime's session state |
| `-runtime`, `COPILOT_CLI_PATH` | embedded | The Copilot CLI |
| `GITHUB_API_URL` | `https://api.github.com` | GitHub Enterprise API |

## API

- `GET /healthz`: the Copilot runtime is up.
- `GET /v1/whoami`: whose token this is (asks GitHub; uses no Copilot request).
- `POST /v1/chat/completions`: `{model, messages}` with `Authorization: Bearer <the person's GitHub token>`; answers in the OpenAI shape. `401` when Copilot refuses the account.

## Tokens

People connect with "Sign in with GitHub" (needs your own OAuth app or GitHub
App with device flow on, set as `OPRELEASE_GITHUB_CLIENT_ID` on the server) or
by pasting a fine-grained personal access token with the **Copilot Requests**
permission. Classic tokens (`ghp_`) do not work with Copilot.
