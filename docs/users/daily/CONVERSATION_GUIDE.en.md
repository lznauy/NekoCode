# Conversation and keyboard shortcuts

[简体中文](CONVERSATION_GUIDE.md)

## Input and queues

| Key | Action |
| --- | --- |
| Enter, Ctrl+J / Alt+Enter | Send or insert a newline. During a Standard run, Enter adds instructions to the current task. Super Agent treats the message as a new request. |
| Tab, Shift+Tab | During a run, queue a draft or pause dispatch to manage queued messages. When idle, cycle through suggestions. |
| Esc, Ctrl+C | Esc stops the foreground task or goes back one menu. Ctrl+C clears the draft and exits if the input is empty. |
| ↑ / ↓, Space, Enter | Browse history or menu items, select answers and submit. Use y / n to approve or deny. |
| PgUp / PgDown, End | Scroll history or jump to the latest message. In panels, press c to copy. |
| Alt+T, Ctrl+G, Alt+P, Ctrl+O | Open turn history, subtasks, todo list, or the mode picker. |
| Ctrl+Y | Copy the path, authorization URL, or cross-project `cd` command shown in the top notice bar. |

In the queue manager, press Enter to edit, Ctrl+S to save, Delete to remove and Ctrl+Z to undo removal. Esc resumes dispatch. Switching sessions or exiting clears the TUI queue. Single-line feedback from permission, mode, language switches and lightweight control commands (such as `/sessions`, `/model`, `/effort`) appears inline on the input top divider. Type `/help` to browse commands or type a prefix to filter them. Common entries include `/model`, `/effort`, `/permission`, `/context` and `/workspace`. [Task and background controls](../tasks/TASK_GUIDE.en.md)

## Images and equations

For screenshot shortcuts and limits, see [Images](IMAGES.en.md). Use `$…$` or `\(…\)` for inline math and `$$…$$` or `\[…\]` for display math. Put LaTeX inside Markdown code to show the source.

## Search and read web pages

`web_search` defaults to Exa’s public MCP service. Set `EXA_API_KEY` or `TAVILY_API_KEY` to filter by 1–20 domains and their subdomains with `domains`. With `provider=auto`, search can switch providers after an outage or rate limit and reports the source. Explicit provider and domain constraints stay in effect.

Read the source page with `web_fetch`. For article extraction on public pages, `web_extract` tries Jina Reader, Defuddle and direct retrieval in order. Keep private and credential-bearing URLs out of these services. `keywords` matches any space-separated literal term, ignoring case. `maxChars` defaults to 12000 and accepts 256–30000. For filtered or truncated previews, use `read` to page through the saved text.

## Check that input files stayed intact

Put `Preserve files: a.json, b.json` on its own line in the first message. The main agent compares digests at the start and before delivery. Paths are relative to the main workspace. Each regular file may be up to 16 MiB. Symlinks and paths that require approval or deny reading are marked unverifiable. The agent gets one chance to correct a mismatch and lists any remaining discrepancies. Restoring an original requires a backup.
