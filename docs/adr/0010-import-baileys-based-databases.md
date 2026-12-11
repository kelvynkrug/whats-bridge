# 10. Import Baileys-based databases

Status: Accepted

Date: 2026-12-11

## Context

An installation of an earlier Node.js bridge built on Baileys holds months of value that
WhatsApp will not send again: messages outside the history sync window, transcripts
produced by local whisper runs, aliases set by the user, the LID to phone mapping, the
audit trail and metrics. Pairing whats-bridge fresh only brings `WA_HISTORY_DAYS` of
history. Without an import, switching means losing search over old conversations and
every transcript.

The session itself cannot move: a Baileys `auth/` directory is not a whatsmeow device
([ADR 0002](0002-use-whatsmeow-instead-of-baileys.md)).

## Decision

`whats-bridge import --from <old state dir>` copies the SQLite database and media of a
Baileys-based bridge into a new whats-bridge state directory. The old state dir is the
state folder of the earlier bridge: the one holding `wa.db`, `media/` and a Baileys
`auth/` folder.

- It requires the whats-bridge daemon stopped (the `flock` guarantees it) and an empty
  target database.
- It reads the old database through a snapshot (`VACUUM INTO` a temporary file), so the
  earlier bridge can keep running during the import.
- It brings `chats`, `messages`, `contacts` (with `alias` and `phone_jid`),
  `group_participants`, `media`, `sends`, `audit` and `metrics_calls`. Pending `drafts`
  arrive as `expired`, never as live tokens.
- It converts `raw_json` into `WebMessageInfo` protojson
  ([ADR 0006](0006-store-raw-messages-as-webmessageinfo-protojson.md)), normalizing
  timestamps and byte encodings, with `DiscardUnknown`. Rows that cannot be converted are
  counted and reported, not silently dropped.
- It copies media files into the new media directory, using hard links when possible, and
  rewrites `path` and `frames_json`.
- It rebuilds the FTS indexes at the end and prints a report with counts per table and
  rejected rows.
- It never reads `auth/`, the token or any other secret from the old directory.

The importer is the only code path where the `cli` package may reach `store` directly,
which is acceptable because it only runs with the daemon stopped.

## Consequences

- Switching keeps search, transcripts, aliases and the audit trail. Old media stays
  downloadable as long as WhatsApp's servers still have it, because the raw message is
  preserved.
- The importer depends on the old schema at migration 6. Older databases must be opened
  once by the bridge that created them, so it migrates them first.
- Hard links share the file with the old installation; deleting media in one does not free
  disk space until both copies are gone. Retention in each project only removes its own
  links.
- Converting Baileys JSON needs its own codec and golden fixtures, which are also reused by
  the store tests.
