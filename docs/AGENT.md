# Coding agent and AI providers

The coding agent is a pair programmer in the repository editor (`/console/`,
open a repository, then the ✦ icon). It explains the open file, suggests
completions while you type, rewrites a selection, and generates pipeline
files, Terraform tests and Terraform. The engagement assistant uses the same
model setting.

**The agent only suggests.** A suggestion is shown as a diff, and then either

- you **accept** it into your working edits and commit it yourself, or
- you **propose** it. A proposal is stored with a digest over the exact
  content, a person signs it off (a DSSE signature over that digest), and only
  then can it be committed to the review branch `agent/<proposal id>`. The
  commit message names the model, the signer and the digest.

Anyone signed in can sign off a proposal, including the person who made it.
The four-eyes rule applies later, to the approvals of a deployment.

## What works without a model

| | No model | With a model |
|---|---|---|
| Ask about a file | An outline: blocks, inputs, outputs, problems | A written answer |
| Generate `.oprelease.yml` | From the Terraform folders, always valid | Also adapted to a requirement; validated, retried once, otherwise the rule-based file |
| Generate a Terraform test | Plan-only test from the variables | Better assertions; a test that would apply is refused |
| Edit with agent, Terraform from a requirement, inline completions | Not available | Yes |

Generated Terraform is not checked by the agent. Run the pipeline's checks and
plan before you rely on it.

## Providers

Pick one in **Settings > AI provider**. It applies to the whole server. **Test
connection** only lists models, so it costs nothing.

| Provider | Where prompts go | Needs |
|---|---|---|
| Ollama (default) | The Ollama address you set. On this machine, nothing leaves it | Model, address |
| Claude (Anthropic) | Anthropic, under your account's terms | Model, API key |
| OpenAI | OpenAI, under your account's terms | Model, API key |
| Azure OpenAI | Your Azure OpenAI resource | Endpoint, deployment name, API key |
| Gemini (Google) | Google, under your account's terms | Model, API key |
| Amazon Bedrock | Bedrock in your AWS account, in the region you set | Region, model, access key ID, secret access key |
| Mistral | Mistral, under your account's terms | Model, API key |
| OpenAI-compatible (vLLM, LM Studio, LiteLLM) | The endpoint you set | Endpoint, model, key if it has one |

What is sent: the open file (up to 24,000 characters), the selected text, the
names of up to 200 files in the repository and the last six chat messages.
Completions send the text around the cursor: up to 4,000 characters before it
and 1,500 after it. With a cloud provider, completions are requested while you
type and are billed to your account.

## How keys are stored

- Keys are encrypted with AES-256-GCM in `$OPRELEASE_DATA_DIR/ai/providers.json`.
- Set `OPRELEASE_SECRETS_KEY` (or `OPRELEASE_SECRETS_KEY_FILE`) to 32 bytes in
  base64, for example from `openssl rand -base64 32`. Without it the server
  creates `ai/secrets.key` next to the data, so anyone who can copy the whole
  data folder can decrypt the keys.
- The API never returns a key, only whether one is stored and its last four
  characters. Changes are written to a hash-chained audit file without the key.
- A stored key is never reused for another provider or endpoint: changing
  either needs the key again.
- Every signed-in user can change the provider. Roles come with slice 9.

## Configuration

| Variable | Default | |
|---|---|---|
| `OPRELEASE_AI_URL` | `http://localhost:11434` | Ollama address of the default model |
| `OPRELEASE_AI_MODEL` | `llama3.1:8b` | Default model; `off` for none |
| `OPRELEASE_SECRETS_KEY` | generated | Encrypts stored provider keys and GitHub tokens |
| `OPRELEASE_GITHUB_CLIENT_ID` | none | Your OAuth app or GitHub App (device flow on) for "Sign in with GitHub"; without it people paste a fine-grained token |
| `OPRELEASE_GITHUB_SCOPE` | `read:user` | Scope asked by an OAuth app (a GitHub App takes none) |
| `OPRELEASE_GITHUB_URL`, `OPRELEASE_GITHUB_API` | github.com | GitHub Enterprise addresses |

A code model such as `qwen2.5-coder:7b` gives better edits and completions
than a general one of the same size.

## GitHub Copilot

Teams that already pay for GitHub Copilot can use it instead of a local
model, with no new AI bill: pick "GitHub Copilot" as the provider and run the
Copilot bridge next to the server (`bridges/copilot`, see its README). Each
person then connects their own GitHub account under Settings, Your GitHub
Copilot, and the assistant and the coding agent answer under that person's
Copilot licence. Nobody shares a key.

- Someone who has not connected GitHub gets the server's local model.
- An admin can turn Copilot off for one engagement ("Turn Copilot off here"
  on its Assistant tab); that engagement's questions then stay with the local
  model, for customers whose documents must not leave the network.
- GitHub tokens are encrypted like provider keys and never returned. Connect,
  disconnect and policy changes are in the AI audit file.
- Copilot needs internet access and GitHub; keep Ollama for offline and
  air-gapped installs.

## API

All routes need a session; writes need `Content-Type: application/json` and
`X-Requested-With: oprelease`.

- `GET /api/ai/providers`, `GET|PUT|DELETE /api/ai/settings`, `POST /api/ai/settings/test`
- `GET|DELETE /api/ai/copilot`, `POST /api/ai/copilot/token`, `POST /api/ai/copilot/device`,
  `POST /api/ai/copilot/device/poll`, `PUT /api/engagements/{id}/copilot` (admins)
- Under `/api/repos/{owner}/{name}/agent/`: `GET status`, `POST ask`,
  `POST complete`, `POST edit`, `POST generate`, `GET|POST proposals`,
  `POST proposals/{id}/signoff`, `POST proposals/{id}/apply`

Applying twice is safe. If the server stops between the commit and saving the
proposal, applying again adopts that commit only when it holds exactly the
signed change on the same base.
