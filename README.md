# workshop

A terminal-based coding assistant built on [`ore`](https://github.com/andrewhowdencom/ore).

This project demonstrates how to build a fully fledged agentic application outside the `ore` examples directory. It wires together the TUI conduit, system prompt transforms, guardrails, filesystem tools, and a bash execution tool to create an interactive coding agent that can read, write, edit, search, and execute shell commands.

## Prerequisites

- [Go](https://go.dev/) 1.26+
- An API key for [OpenAI](https://platform.openai.com/), [Anthropic](https://console.anthropic.com/), or a compatible endpoint (e.g. [OpenRouter](https://openrouter.ai/)); alternatively, a ChatGPT account with Codex access
- [Task](https://taskfile.dev/) (optional, for development tasks)

## Install

```bash
go install github.com/andrewhowdencom/workshop/cmd/workshop@latest
```

The binary lands in `$GOBIN` (default `$(go env GOPATH)/bin`). Add that to your `PATH` if it isn't already.

## Commands

| Command | Description |
|---|---|
| `workshop` | Open the interactive TUI (default) |
| `workshop http` | Run the web UI HTTP server |
| `workshop config init` | Initialize a configuration file from current settings |
| `workshop auth login` | Authenticate the selected provider |
| `workshop auth status` | Show authentication status for the selected provider |
| `workshop auth logout` | Remove authentication for the selected provider |
| `workshop version` | Print the build version |
| `workshop thread list` | List persistent threads (paginated, sorted by recency) |
| `workshop thread export <id>` | Export a thread to stdout or a file (--format text, json, html; --output file) |

> **Note on the on-disk thread format (post-`drop-junk-package` migration):**
> Threads are persisted as append-only JSONL journals at
> `$XDG_DATA_HOME/workshop/threads/<uuid>.jsonl` (one entry per line,
> four transaction types: `add_turn`, `update_tip`, `update_control`,
> `update_parent`). The previous whole-thread snapshot format
> (`<uuid>.json`) is no longer used for transcript storage. Pre-migration
> snapshots cannot be resumed by the current binary.

[Thread token accounting](docs/thread-usage.md) explains the separate usage
ledger, what to back up, and what can be recovered from older records.

## Usage

### TUI (default)

```bash
export WORKSHOP_PROVIDER_DEFAULT_API_KEY=sk-...
export WORKSHOP_PROVIDER_DEFAULT_MODEL=gpt-4o   # optional; defaults to gpt-4o
go run ./cmd/workshop --provider default
```

(Per-named-provider env vars follow the pattern
`WORKSHOP_PROVIDER_<UPPER_NAME>_<FIELD>`, where `<UPPER_NAME>` is the
provider name in upper case. The example above uses `default` as the
name, but any name you declare in `config.yaml` works.)

The equivalent in `config.yaml`:

```yaml
provider: default
providers:
  default:
    kind: openai
    api-key: sk-...
    model: gpt-4o
```

### Ollama (local)

Workshop can use Ollama through its [OpenAI-compatible Chat Completions
endpoint](https://docs.ollama.com/api/openai-compatibility). Check that Ollama
is running and pull a model that supports tool calling:

```bash
ollama list
ollama pull qwen3:8b
```

If `ollama list` cannot connect, run `ollama serve` in a separate terminal and
leave it running. If it reports that port 11434 is already in use, Ollama is
already serving requests.

Add the `ollama` entry **inside the existing `providers:` map** in
`~/.config/workshop/config.yaml` (or the equivalent XDG config path). Keep any
providers already in that map. The `--provider ollama` flag selects the entry;
it does not create one:

```yaml
providers:
  ollama:
    kind: openai
    base-url: http://localhost:11434/v1
    api-key: ollama
    model: qwen3:8b
    thinking-level: "off"
```

```bash
go run ./cmd/workshop --provider ollama
```

Alternatively, set `provider: ollama` at the top level to use Ollama by
default. Keep only one top-level `providers:` map in the file.

The local Ollama server ignores the API key value, but Workshop's OpenAI
provider requires a nonempty one. Use the exact model name shown by
`ollama list`; tool-capable models are needed for the agent's file and shell
actions. The `base-url` is the API root ending in `/v1`, not the full
`/v1/chat/completions` path. If Ollama runs on another machine, replace
`localhost` with its reachable host address.

To inspect actual request prefixes and local cache reuse, see [Check prompt
cache behavior with Ollama](docs/how-to/check-prompt-cache.md).

### Codex with a ChatGPT subscription

First configure and select a provider without an API key:

```yaml
provider: codex
providers:
  codex:
    kind: codex
    model: gpt-5.3-codex
    thinking-level: high
```

Then complete device-code authentication for the selected provider:

```bash
workshop auth login
```

Open the displayed URL, enter the one-time code, and return to the terminal.
Device-code login must be enabled in your ChatGPT security settings or by your
workspace administrator. The auth commands use the provider selected by
`provider:` or `--provider`; API-key providers report their configured status
and direct login/logout changes back to their configuration source.

Codex credentials are managed by ore in the user configuration directory at
`ore/codex-credentials.json`, separately from the Codex CLI's `auth.json`.
They are refreshed automatically before expiry. With the Codex provider
selected, run `workshop auth status` to check whether credentials are present
and `workshop auth logout` to revoke and remove them.

### Anthropic (native)

```bash
export WORKSHOP_PROVIDER_SONNET_API_KEY=sk-ant-...
export WORKSHOP_PROVIDER_SONNET_MODEL=claude-sonnet-4-5   # any Anthropic model name
go run ./cmd/workshop --provider sonnet
```

The Anthropic provider requires a per-request `max_tokens`. When unset,
workshop applies a default of 32000 (overridable via
`providers.<name>.max-tokens`). To enable Anthropic's extended thinking,
set `providers.<name>.thinking-level` to one of `minimal`, `low`,
`medium`, `high`, or `max`; the level is translated at request time to
a percentage of `max_tokens` for `thinking.budget_tokens` (with a
1024-token floor and a `(max_tokens - 1024)` ceiling so the visible
response always has room). The level is also settable at runtime via
the `/thinking` slash command; see "Slash commands" below.

To opt into Anthropic's prompt caching, set
`providers.<name>.cache-control` to a Go duration string (e.g. `5m`,
the default ephemeral TTL, or `1h` when the same system prompt and
tool set are reused across many sessions within an hour). The value
is parsed via `time.ParseDuration` and forwarded into
`models.Spec.CacheControl.TTL`; the wire stamps Anthropic-style
`cache_control:{type:"ephemeral",ttl:?}` blocks at the system
message, the last tool definition, and the last user/assistant text
content part. Durations not in Anthropic's enumerated vocabulary
(e.g. `30m`) are forwarded verbatim via `time.Duration.String()` and
will be rejected by the upstream API at request time. The field is
silently ignored on OpenAI-compatible providers. The TUI shows the thread's
reported cache reads (`Σ↻`); `/analytics` shows reads and writes for the
latest conversation request.

### OpenRouter (via the Anthropic Messages mirror)

OpenRouter exposes an Anthropic-compatible endpoint at
`https://openrouter.ai/api/v1`. Workshop selects the right auth header
automatically when the base URL contains `openrouter`, so no separate
provider kind is needed:

```bash
export WORKSHOP_PROVIDER_OPENROUTER_API_KEY=sk-or-...                  # OpenRouter key
export WORKSHOP_PROVIDER_OPENROUTER_BASE_URL=https://openrouter.ai/api/v1
export WORKSHOP_PROVIDER_OPENROUTER_MODEL=anthropic/claude-sonnet-4-5  # OpenRouter model id
go run ./cmd/workshop --provider openrouter
```

The `Authorization: Bearer <key>` header is sent in place of
Anthropic's `x-api-key`; everything else behaves identically to the
native flow.

### Web UI (HTTP server)

```bash
go run ./cmd/workshop http
```

With custom port:

```bash
go run ./cmd/workshop http --http.addr :7654
```

The web chat UI is available at `http://localhost:8080/` (or the configured address).

### Inspect provider HTTPS traffic

To decrypt provider requests and streamed responses in Wireshark, run workshop
with a TLS key log file and capture the matching network traffic:

```bash
workshop --tls.key-log-file /private/path/workshop.keys
# or: workshop http --tls.key-log-file /private/path/workshop.keys
```

The same setting can be supplied as `WORKSHOP_TLS_KEY_LOG_FILE` or as
`tls.key-log-file` in `config.yaml`. It applies to all named OpenAI,
Anthropic, and Codex providers, including a separate compaction provider.
Key logging is disabled by default. Workshop creates the file with owner-only
permissions and refuses an existing file accessible by other users. Set
Wireshark's TLS `(Pre)-Master-Secret log filename` to the key log path.

**Treat the key log and capture as credentials.** Together they reveal request
and response bodies, API keys, and authorization headers. Store them privately
and delete them after debugging.

### Resume an existing thread

```bash
go run ./cmd/workshop --thread <uuid>
```

### Resume the most recent session in the current directory

```bash
go run ./cmd/workshop --resume
```

`--resume` reads a per-directory pointer file (under
`$XDG_DATA_HOME/workshop/by-cwd/`) and attaches to the most recent
session that ran in the current working directory. The pointer is
written automatically each time the TUI exits cleanly, so after one
`workshop` run in a given directory, subsequent invocations from
that directory can be resumed with `--resume`.

`--resume` and `--thread` are mutually exclusive. To bypass
directory scoping (e.g. resume a session started in a different
directory), use `--thread <uuid>` directly. If the pointer file
references a thread whose JSON has been deleted, `--resume` errors
with a message pointing at the pointer path so the file can be
removed with `rm`.

On TUI exit, a copy-pasteable hint is printed to stderr so the
next `workshop` invocation can pick up where the previous one
left off:

```
To resume this session:
  workshop --resume
```

### `workshop thread export`

```bash
go run ./cmd/workshop thread export <uuid>
```

Print plain text to stdout (default):

```bash
go run ./cmd/workshop thread export <uuid> --format html
```

With output to a file:

```bash
go run ./cmd/workshop thread export <uuid> --format json --output thread.json
```

Supported formats are `text` (default), `json`, and `html`.

> **Note:** Exporting very large threads may generate substantial output.
> The HTML format includes minimal styling; you may wish to redirect it to a file and open it in a browser.

See also: [Persistent JSON store](#persistent-json-store) for the default storage location of thread data.

### `workshop thread list`

```bash
go run ./cmd/workshop thread list                 # first page (default limit 20)
go run ./cmd/workshop thread list --limit 2      # first 2 threads
go run ./cmd/workshop thread list --cursor <opaque>   # next page
go run ./cmd/workshop thread list --all          # walk all pages in one call
```

Threads are sorted by `updated_at` descending, with `id` ascending as the
deterministic tiebreaker for shared timestamps. The first page of a
multi-page result ends with:

```
-- next: --cursor <opaque>
```

Copy that cursor into `--cursor` to continue, or pass `--all` to walk
every page in a single call (no hint line is emitted in `--all` mode).
The cursor format is opaque base64; treat it as a string. `--limit` is
silently clamped to `[1, 100]`.

> **Note:** The previous `--days` flag on `thread list` is removed;
> recency is now implicit in the sort order. The lookback filter
> remains on `workshop thread analytics --days N`.

### Persistent JSON store

Thread history is persisted by default to `$XDG_DATA_HOME/workshop/threads/`
(fallback: `~/.local/share/workshop/threads/`). To use a custom storage
location, set `--store.dir` or `WORKSHOP_STORE_DIR`:

```bash
WORKSHOP_STORE_DIR=/tmp/ore-store go run ./cmd/workshop
```

### Adjust log level

```bash
go run ./cmd/workshop --log-level debug
```

### Configuration file

Workshop supports an optional YAML configuration file stored in the XDG config directory.

**Quick start**

1. Generate the file from your current environment:

   ```bash
   go run ./cmd/workshop config init
   ```

2. Open the generated file and replace the placeholder API key:

   ```bash
   # Linux / macOS
   $EDITOR ~/.config/workshop/config.yaml

   # Windows
   notepad %APPDATA%\workshop\config.yaml
   ```

3. Secure the file:

   ```bash
   chmod 600 ~/.config/workshop/config.yaml
   ```

4. Verify by running with a different log level:

   ```bash
   go run ./cmd/workshop --log-level debug
   ```

**Default path**

- Linux / macOS: `$XDG_CONFIG_HOME/workshop/config.yaml` (fallback: `~/.config/workshop/config.yaml`)
- Windows: `%APPDATA%\workshop\config.yaml`

**Precedence**

| Source | Priority | Example |
|---|---|---|
| Flag | 1 (highest) | `--provider=sonnet` |
| Environment | 2 | `WORKSHOP_PROVIDER_SONNET_API_KEY=sk-...` |
| Config file | 3 | `providers.sonnet.api-key: sk-...` |
| Default | 4 | Built-in defaults |

Per-named-provider fields (api-key, model, base-url, etc.) are not
exposed as cobra flags because the names are dynamic. Use the config
file or `WORKSHOP_PROVIDER_<UPPER_NAME>_<FIELD>` env vars to set
them. The single `--provider` flag selects which named entry is the
default (inference) provider.

For example, setting `WORKSHOP_LOG_LEVEL=debug` overrides `log-level: info` in the config file, unless `--log-level` is also supplied.

> **Security notice:** `config init` writes `providers.<name>.api-key` in plaintext for every defined named provider. Ensure the generated file is stored securely and never committed to a public repository.

Example `config.yaml`:

```yaml
log-level: info

# The default (inference) provider; must be a key in `providers:`.
provider: sonnet

providers:
  sonnet:
    kind: anthropic
    api-key: sk-ant-...
    model: claude-sonnet-4-5
    base-url: ""
    temperature: 0
    max-tokens: 0           # hard cap on output tokens; 0 = workshop default (anthropic only)
    thinking-level: "off"   # off, minimal, low, medium, high, max (shared by every backend)
    cache-control: "5m"     # Anthropic prompt caching TTL; Go duration string ("5m", "1h", ...)
  haiku:
    kind: anthropic
    api-key: sk-ant-...
    model: claude-haiku-3-5
    base-url: ""
    temperature: 0
    max-tokens: 0
    thinking-level: "off"

# Compaction reuses the default provider by default; set `provider:`
# here to send compaction to a different named entry.
compaction:
  provider: haiku
  max-tokens: 100000       # per-invocation output budget; 0 = use framework default (8192)

store:
  dir: ""              # empty = use $XDG_DATA_HOME/workshop/threads
http:
  addr: ":8080"
telemetry:
  traces:
    endpoint: ""         # OTLP/HTTP collector URL for traces (e.g. http://localhost:4318); empty = disabled
  metrics:
    endpoint: ""         # OTLP/HTTP collector URL for metrics (e.g. http://localhost:4318); empty = disabled
```

### Deprecated variables

The previous `ORE_*` and `STORE_DIR` environment variables are no longer supported. Use the `WORKSHOP_` prefix instead.

## Compaction

`/compact` is an explicit slash command (see [Slash commands](#slash-commands)) that
forces an immediate LLM-summarization of the active thread. The summarization
synthesises a single system turn that captures the gist of the conversation up to
that point, and the original turns remain in the buffer. Compaction is the
*only* way to shrink the conversation history — there is no automatic
pre-turn trigger in ore v0.12.

The summarization call is sent to `compaction.provider` (a name in the
`providers:` map) when set, otherwise to the default inference provider.
`compaction.max-tokens` is the per-invocation output budget forwarded to
`compaction.Summarize` via `models.Spec.MaxOutputTokens`. A value of `0`
means "use the ore/compaction framework default" (8192). `/compact` is
always available when a provider is configured; if you don't want to compact,
don't run the command.

By default, compaction reuses the default (inference) provider. To send
compaction to a different model — typically a cheaper or faster one — set
`compaction.provider: <name>` to a different key in the `providers:` map:

```yaml
provider: sonnet
providers:
  sonnet:
    kind: anthropic
    api-key: sk-ant-...
    model: claude-sonnet-4-5
  haiku:
    kind: anthropic
    api-key: sk-ant-...
    model: claude-haiku-3-5
compaction:
  provider: haiku    # summarization calls go to the cheap model
  max-tokens: 100000
```

You can also force compaction at any time by typing `/compact` in the TUI or
stdio interface. This immediately compacts the conversation history regardless
of the current token count. The per-call output budget is configurable via
`compaction.max-tokens` (see [Compaction](#compaction)).

### Slash commands

Workshop exposes a small set of in-conversation slash commands that mutate
thread state without triggering an LLM turn. They are entered as the first
text of a user message and processed by the slash interceptor before the
provider is invoked. The auto-generated `/help` lists every bound command.

- `/compact` — force compaction of the conversation history (see Compaction).
- `/model` — report the model used by the active thread.
- `/model <name>` — use `<name>` for subsequent turns in the active thread. This
  keeps the configured provider and other model settings unchanged and updates
  the TUI status bar immediately.
- `/thinking` — report the current thinking level and the available levels.
- `/thinking <level>` — set the thinking level for this thread, where
  `<level>` is `off`, `minimal`, `low`, `medium`, `high`, or `max`. The
  change is persisted in stream metadata, so it survives across turns and
  across thread resume, and is reflected in the TUI's status bar
  immediately. The level is per-thread; different threads can run at
  different levels simultaneously.
- `/analytics` — show the active thread's exact model token counts, usage by
  call type and provider/model, and the latest conversation request's cache
  reads and writes, followed by the artifact breakdown. The command is
  read-only and makes no model calls. See [thread token accounting](docs/thread-usage.md)
  for the status bar symbols and how missing usage is shown.

When running in TUI mode, the conversation history is automatically reloaded
after compaction so the display reflects the newly compacted state.

Only `SummarizeStrategy` is active; it internally handles preserving the last N turns, so no separate truncation strategy is needed.

## Debugging

### pprof

Workshop can expose Go's `net/http/pprof` debug endpoints on a separate
HTTP listener. Enable it with the `--pprof` flag (or `WORKSHOP_PPROF`
environment variable):

```bash
# TUI / stdio mode
go run ./cmd/workshop --pprof

# HTTP server mode
go run ./cmd/workshop http --pprof
```

The default address is `localhost:0` (a random unused port). Use `--pprof.addr` (or
`WORKSHOP_PPROF_ADDR`) to set a fixed address:

```bash
go run ./cmd/workshop --pprof --pprof.addr localhost:9999
```

When enabled, the profile index is available at
`http://<addr>/debug/pprof/`.

## Flags

The single provider-related flag is `--provider`, which selects the
name of the default (inference) provider. Per-named-provider fields
(api-key, model, base-url, etc.) are configured in `config.yaml` or
via the `WORKSHOP_PROVIDER_<UPPER_NAME>_<FIELD>` env vars, not via
cobra flags, because the names are dynamic.

| Flag | Environment Variable | Default | Description |
|---|---|---|---|
| `--provider` | — | — | Name of the default (inference) provider. Must be a key in the `providers:` map (required). |
| `--compaction.max-tokens` | `WORKSHOP_COMPACTION_MAX_TOKENS` | `100000` | Per-invocation output budget for /compact (0 = use framework default, 8192) |
| `--store.dir` | `WORKSHOP_STORE_DIR` | `$XDG_DATA_HOME/workshop/threads` | Directory for persistent JSON thread storage |
| `--format` | — | `text` | Export format (text, json, html) (thread export command only) |
| `--output` | — | — | Export file path (default: stdout) (thread export command only) |
| `--limit` | — | `20` | Page size for `workshop thread list` (max 100, clamped to [1, 100]) |
| `--cursor` | — | — | Opaque pagination cursor for `workshop thread list` (from a previous `--next: --cursor …` line) |
| `--all` | — | `false` | Walk all pages of `workshop thread list` in a single call; suppress the `--next` hint |
| `--days` | — | `30` | Lookback period in days for `workshop thread analytics` (store-wide form) |
| `--thread` | `WORKSHOP_THREAD` | — | Existing thread UUID to resume |
| `--resume` | — | `false` | Resume the most recent session for the current working directory. Mutually exclusive with `--thread`. The pointer file is written automatically on TUI exit and lives at `$XDG_DATA_HOME/workshop/by-cwd/<sha256hex(cwd)>`. |
| `--log-level` | `WORKSHOP_LOG_LEVEL` | `info` | Log level (`debug`, `info`, `warn`, `error`) |
| `--http.addr` | `WORKSHOP_HTTP_ADDR` | `:8080` | TCP address for the HTTP server (http command only) |
| `--pprof` | `WORKSHOP_PPROF` | `false` | Enable the pprof debug server |
| `--pprof.addr` | `WORKSHOP_PPROF_ADDR` | `localhost:0` | TCP address for the pprof server |
| `--compaction.max-tokens` | `WORKSHOP_COMPACTION_MAX_TOKENS` | `100000` | Per-invocation output budget for /compact (0 = use framework default, 8192) |
| `--telemetry.traces.endpoint` | `WORKSHOP_TELEMETRY_TRACES_ENDPOINT` | — | OpenTelemetry OTLP/HTTP endpoint URL for traces (e.g. `http://localhost:4318`); empty = disabled |
| `--telemetry.metrics.endpoint` | `WORKSHOP_TELEMETRY_METRICS_ENDPOINT` | — | OpenTelemetry OTLP/HTTP endpoint URL for metrics (e.g. `http://localhost:4318`); empty = disabled |

> **Note:** Environment variables use the `WORKSHOP_` prefix. Configuration file keys mirror the flag names (e.g., `provider.api-key`, `log-level`).

`--thread` is a per-invocation flag. It is never persisted to the config file and must be supplied on each run that resumes an existing thread.

## System prompt

**Runtime context**

The system prompt automatically includes the current working directory so
the AI knows which project directory it is operating in. This helps the
assistant resolve relative paths correctly and proactively explore the
codebase.

### Project-level instructions

Workshop automatically discovers `AGENTS.md` and `CLAUDE.md` instruction
files in the working directory and its ancestors, injecting their contents
into the system prompt on every turn. Files are discovered nearest-first
(child directories before parent directories) and concatenated with blank
lines between them. If no files are found, no extra content is injected.

This lets you commit repository-wide guidance alongside your code. Create
an `AGENTS.md` or `CLAUDE.md` in your project root:

```markdown
# Project Conventions

- Use table-driven tests with sub-tests.
- Prefer `fmt.Errorf("...: %w", err)` for error wrapping.
- Run `go test -race ./...` before committing.
```

Or place one in a subdirectory for package-specific rules:

```bash
# API package conventions
cat > api/CLAUDE.md << 'EOF'
- All handlers must implement the HandlerFunc type.
- Use structured logging via slog.
EOF
```

## Sub-agents

Workshop exposes **sub-agents** as declarative agent definitions that the
parent agent can call mid-turn as tools. Each invocation runs a fresh
`*agent.Agent` against an isolated conversation thread and returns a
structured JSON result.

**Sub-agent directory**

- Linux / macOS: `$XDG_DATA_HOME/workshop/subagents/`
  (fallback: `~/.local/share/workshop/subagents/`)
- Windows: `%LOCALAPPDATA%\workshop\subagents\`

**File format**

Each sub-agent is a `.md` file with YAML frontmatter delimited by
`---`. The filename (without `.md`) becomes the tool name:

```markdown
---
description: A research-focused sub-agent that finds and cites references.
---
You are a research sub-agent. When invoked with a question, find
relevant references in the codebase or via the `bash` tool, and
return a JSON object matching the workshop sub-agent result schema.
```

> The example above is illustrative. Create your own sub-agent
> files in the XDG data directory to add delegation capabilities.

The frontmatter fields are:

- `description` — Tool description shown to the model (recommended;
  the model uses it to decide whether to call the sub-agent). Falls
  back to an empty string if absent.

Everything after the closing `---` becomes the sub-agent's spec —
the system prompt it runs against.

**Invocation**

Sub-agents are not user-invoked. The model calls a sub-agent by
emitting a tool call with a `prompt` string; the workshop
constructs a fresh agent, runs it against an isolated conversation
thread, and returns a structured `{status, summary, findings}`
JSON object as the tool result.

> **State isolation is hard.** Every sub-agent invocation starts
> from a fresh conversation thread. Sub-agents do not see the
> parent's history, and they cannot mutate the parent's state.

**Capabilities**

Sub-agents at v1 run with:

- The parent's provider and default model spec (no per-sub-agent
  model override yet).
- The `ReAct` cognitive pattern (no per-sub-agent pattern choice
  yet).
- The workshop's full tool set: `read_file`, `write_file`,
  `edit_file`, `list_directory`, `search_files`, `bash`,
  `workspace_create`, `workspace_destroy`, `git_commit`,
  `set_title`, `read_skill`. Tool calls operate against the
  parent's active worktree.

**Name collisions**

A sub-agent filename that matches an already-registered tool
(`read_file`, `bash`, `read_skill`, etc.) causes the workshop
session to fail to start with a descriptive error. Namespace
your sub-agent filenames (e.g., `my-team.researcher`, not
`researcher`) to avoid collisions.

## Available tools

| Tool | Description |
|---|---|
| `read_file` | Read file contents with optional offset/limit |
| `write_file` | Write or overwrite a file |
| `edit_file` | Replace text in a file using exact old/new string matching |
| `list_directory` | List files in a directory |
| `search_files` | Search file contents with a query string |
| `bash` | Execute shell commands with optional working directory and timeout |
| `workspace_create` | Create a new git worktree for isolated development |
| `workspace_destroy` | Remove the git worktree created in this session |
| `git_commit` | Commit staged changes with automatic co-author attribution |

## Security notice

Workshop uses an **unsafe sandbox** by default, which means the `bash` tool can
execute arbitrary shell commands on the host without isolation. This is
convenient for local development but must not be used where untrusted code
could be executed. Replace the default sandbox with a secure implementation
(e.g., container-based) before running in any production or multi-tenant
environment.

## Built with

- [`ore`](https://github.com/andrewhowdencom/ore) — A Go-native framework for building agentic applications
- [`cobra`](https://github.com/spf13/cobra) — CLI framework
- [`viper`](https://github.com/spf13/viper) — Configuration management

## Development

Run all validation checks (lint, test, build) before committing:

```bash
task validate
```

Available tasks:

```bash
task --list
```
