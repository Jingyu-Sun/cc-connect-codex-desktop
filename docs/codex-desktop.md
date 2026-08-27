# Codex Desktop Integration

This fork adds a macOS-only `desktop` backend for the Codex agent. It lets a cc-connect platform browse the projects and chats shown by Codex Desktop, continue an existing chat, create a new chat, and read chat history without automating the Desktop composer.

The integration is experimental. It reads Codex Desktop's local state and uses a Desktop-local IPC method that is not part of cc-connect's upstream compatibility contract. A future Codex Desktop update may require corresponding changes in this backend.

For a complete Feishu/Lark setup and the card-based workflow, see [Codex Desktop + Feishu/Lark](feishu-codex-desktop.md).

## Capabilities

- Lists the projects represented in the Codex Desktop sidebar, including projects with more than one root directory.
- Lists all user-created, non-archived Desktop chats for the selected project, newest first.
- Continues an existing chat through Codex Desktop's local owner IPC.
- Creates a new chat through the Codex App Server and binds the exact returned chat ID.
- Reads visible user and Codex messages from the local rollout log with incremental, pull-based refresh.
- Keeps the selected project, bound chat, history page, and pending-new-chat state in cc-connect's normal session storage.
- Stages image and file attachments with user-only permissions and removes temporary files when the session closes.

## How it works

### Project and chat index

The backend reads Codex state from the configured Codex home directory, normally `~/.codex`:

1. It first reads the Desktop sidebar state from `.codex-global-state.json` and preserves the sidebar's project IDs, display names, root paths, and ordering.
2. If that state is unavailable, it uses the persisted `projects` and `project_roots` tables in `sqlite/state_*.sqlite`.
3. For compatibility with older schemas, it can group Desktop-owned user chats by working directory as a final fallback.

Chat metadata and rollout paths come from the `threads` table. The backend selects Desktop-owned (`source = 'vscode'`), non-archived user chats whose working directory belongs to the selected project's root paths.

### Existing chats

For a bound chat, cc-connect sends the prompt with Desktop's `thread-follower-start-turn` IPC method. Desktop returns the exact turn ID. cc-connect then watches only that turn in the rollout file and emits its visible progress and final answer.

If no Desktop owner is mounted for the chat, the backend opens the chat with a Codex deep link once and retries the same request ID. It does not find, clear, or submit the Desktop text area.

### New chats

A new chat is created lazily when its first message is sent. cc-connect starts a local Codex App Server session, receives the exact thread ID, sends the first turn, and then transitions the session to the Desktop backend after the rollout record becomes available. This avoids guessing the new chat from timestamps or Desktop UI state.

### History

History is pull-based. A refresh incrementally reads the bound chat's rollout JSONL file and rebuilds the visible message list. cc-connect does not keep a permanent IPC connection or watcher for every bound chat; the turn watcher runs only while a cc-connect-submitted turn is active.

History caches are bounded and expire when idle. Commentary may be shown while a turn is running, then omitted after the turn completes so the durable history emphasizes user messages and final Codex answers.

## Requirements

- macOS
- Codex Desktop installed, signed in, and running
- cc-connect running under the same macOS user as Codex Desktop
- Go 1.25 or newer when building from source
- A cc-connect project configured in `multi-workspace` mode

The backend does not require macOS Accessibility or Automation permissions.

## Build

Build a no-Web binary containing the Codex agent:

```bash
make build-noweb AGENTS=codex NO_WEB=1
```

To build only one messaging platform as well, add `PLATFORMS_INCLUDE`, for example:

```bash
make build-noweb AGENTS=codex PLATFORMS_INCLUDE=feishu NO_WEB=1
```

## Configuration

Add a multi-workspace project and select the Desktop backend:

```toml
[[projects]]
name = "codex"
mode = "multi-workspace"
base_dir = "/Users/you/Workspace"
reset_on_idle_mins = 0

[projects.agent]
type = "codex"

[projects.agent.options]
backend = "desktop"
mode = "suggest"
# codex_home = "/Users/you/.codex"
```

`base_dir` supplies cc-connect's multi-workspace boundary and default route. Project selection itself uses Codex Desktop's project index. Set `codex_home` only when Desktop uses a non-default Codex home directory.

Model, reasoning effort, and approval behavior for an existing Desktop chat remain owned by Codex Desktop. The `mode` option is used by the App Server while creating and running the first turn of a new chat.

## Project and chat commands

| Command | Description |
| --- | --- |
| `/project list [page]` | List Desktop projects, 10 per page. |
| `/project select <number\|name\|project-id>` | Select a project. |
| `/project current` | Show the selected project. |
| `/chat list [page]` | List the selected project's chats, 10 per page. |
| `/chat bind <number\|chat-id\|title>` | Bind an existing chat. |
| `/chat new [title]` | Prepare a new chat; its first message creates it. |
| `/chat current` | Show the cached current history page without rereading the rollout. |
| `/chat history [page\|latest]` | Show a cached history page; the default is the latest page. |
| `/chat refresh` | Reread new history and stay on the current page. |
| `/chat latest` | Reread new history and jump to the latest page. |

The project/chat commands are separate from cc-connect's original `/list`, `/switch`, `/new`, and `/history` commands, which manage cc-connect agent sessions rather than the Codex Desktop project index.

## Operational notes

- Keep Codex Desktop open. Existing-chat IPC requires a running Desktop instance, and cc-connect may open a deep link to remount an unowned chat.
- Desktop-side activity is not pushed continuously to a bound platform. Use `/chat refresh`, `/chat latest`, or the platform's refresh controls.
- A prepared new chat has no placeholder row or fake ID. If the user leaves it before sending the first message, cc-connect discards the pending state.
- Rollout logs are the source of visible history. Tool-internal events and completed-turn commentary are intentionally not presented as durable chat messages.
- Run one cc-connect instance against a given messaging account configuration to avoid duplicate platform event handling.

## Troubleshooting

### `/project list` is empty

Open Codex Desktop and confirm that the projects appear in its sidebar. Verify that cc-connect and Desktop run as the same macOS user and that `codex_home` points to the correct directory.

### `/chat list` is empty

Select a project first. Confirm that the Desktop project has user-created, non-archived chats and that its root directory still exists in Desktop's project state.

### An existing chat cannot receive a message

Confirm that Desktop is running and signed in. Open the target chat once in Desktop, then retry. Inspect cc-connect logs for an IPC initialization or owner-mount error.

### A new chat cannot send its first message

Confirm that the Codex Desktop application bundle is installed and signed in. The backend resolves Desktop's bundled Codex executable to start the local App Server.

### History does not contain recent Desktop messages

Use `/chat refresh` to retain the current page or `/chat latest` to reload and jump to the newest page. History is intentionally refreshed on demand.

## Security

- Protect any platform credentials in `config.toml`; `0600` is recommended.
- Restrict each messaging platform to trusted user and chat IDs.
- Avoid broad administrator access because cc-connect administrator commands can expose local files and shell execution.
- Codex Desktop state, IPC sockets, and rollout logs are local to the macOS user. Do not run cc-connect under a shared or less-trusted account.
