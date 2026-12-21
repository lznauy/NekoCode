# Recovering sessions and files

[简体中文](SESSION_GUIDE.md)

## Resume or fork a session

Start in the original project directory and enter `/sessions [id]`. If a session belongs to another project, the inline notice bar shows its path and lets you press `Ctrl+Y` to copy the `cd` command. In the list, press r to edit a tag (up to 80 characters) or d to confirm deletion. `/new` starts a fresh session. v4 sessions restore against their saved absolute `cwd`. When moving a project, check its path and version on a copy first. Use offline export for the public conversation in a v3 session.

Use `/fork` on an idle, nonempty session. The fork copies conversation history, active context, skills, session-owned images and outputs, and starts a new usage counter. Both sessions share project files. Subtasks, processes, temporary grants, worktrees and file checkpoints stay with the original.

## Usage and compaction

`/context` shows usage and cache hit rates. `/compact` replaces the model’s active context with a summary while preserving full history. Compaction first backs up the manifest and its active message slot. Restore both from the same backup and keep the original `transcript.jsonl`.

## Rewind changed files

Stop active writes and save any current changes you need. Select a checkpoint in the menu or enter `/rewind <checkpoint-id>`. Submitting the bare command can apply the default target. Rewind checks the v2 signature, digests and target versions. External changes and unverifiable older records need manual review. For multiple changes in a deleted directory, select the final target on the first rewind.

Rewind covers recorded file operations. Shell commands, remote requests and database writes may have had other effects. A rewind event is appended to the conversation. Reread files before editing. If rewind reports partial success, inspect the files before retrying.

## Export and backup

Export a conversation with `/export` to `~/.nekocode/exports/nekocode-context.json` by default. Save successive exports under distinct names. Read a session offline with `nekocode-headless session export SESSION_ID > conversation.json`. For a restorable backup, close the app, archive the user directory privately and separately back up the workspace, including untracked files. On Linux or macOS:

```bash
set -eu
umask 077
backup_dir="$HOME/nekocode-backups"
mkdir -p "$backup_dir"
backup_file="$backup_dir/nekocode-$(date +%Y%m%d-%H%M%S).tar.gz"
tar -czf "$backup_file" -C "$HOME" .nekocode
tar -tzf "$backup_file" > /dev/null
printf 'Backup: %s\n' "$backup_file"
```

Offline export reads committed public user and assistant text from v3/v4, retaining sequence numbers and omitting raw tool results and private reasoning. Treat an export with a nonzero exit status as incomplete.

To restore, extract a trusted archive into a temporary directory and inspect it. Keep a copy of the current user directory before restoring the backup at its original path. Check sessions, roles, credentials and grants with a compatible version before deleting old data. [Data directories and deletion effects](../support/DATA_DIRECTORY.en.md)
