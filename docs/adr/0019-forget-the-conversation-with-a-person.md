# 19. Forget the conversation with a person

Status: Accepted

Date: 2026-12-23

## Context

`wa.db` is a copy of conversations with real people. Retention removes what is old, for
everybody at once. Nothing removed what is about one person, and a program that answers
customers through the daemon has to do it when one of them closes the account or asks for
their data to be deleted.

Deleting by hand misses parts of it. The same conversation can be under a phone and a LID,
and its words are also in drafts, in the search index, in what the autoreply mode asked the
owner ([ADR 0013](0013-autoreply-mode-for-a-trusted-executor.md)), in the
contact names and in files on disk. Even after a `DELETE`, the text stays in the free pages
of the database file.

## Decision

- `POST /chats/:jid/forget`, with the API token. It takes the phone JID or the LID of a person
  and covers every address known for them. Groups, status and channels are refused, and so is
  the owner's chat, where the questions about other people are.
- **It deletes** the messages with their media, receipts and transcripts, the media folder and
  the profile photo, the drafts, and the chat and contact rows. In the owner's chat it deletes
  the questions about the person, their drafts, the `/admin` messages that answered them and
  the messages that quote them, because a quote repeats the question.
- **The names leave the session store too**, because every connection copies them back into
  `contacts`. It goes through whatsmeow, never through SQL on `session.db`, so the old pages
  of that file keep them until SQLite reuses the space.
- **It keeps** what has addresses and times but no text, because a rule still reads it: `sends`,
  follow-ups and used approvals (limits, single use), the pause of the chat, the marks and
  the timer mirrored from WhatsApp, and the audit, which is append only. Groups in common keep
  their messages.
- **It cannot tell** what the owner wrote about the person without quoting a question, nor an
  error in the metrics that repeats a name somebody searched for. The error leaves with the
  metrics, the message only when `WA_RETENTION_MESSAGES_DAYS` is set.
- **The text leaves the file.** The writer uses `secure_delete`, the parts of the search index
  are merged, and the write-ahead log is truncated. While something reads that log the call
  fails, and repeating it finishes the job. Retention merges the index as well.
- **Media never outlives its message**: a download that ends after the delete stores nothing
  and removes its file.
- `409 SEND_IN_PROGRESS` while a message to the person, or a question to the owner about them,
  is on its way, because it would be stored after the delete.
- It needs the paired session, which knows the LID of a phone. Without it the call would
  report success on a conversation it did not find.
- A conversation that is not stored answers zeros, so a caller can repeat the call until it
  works.
- **No MCP tool and no autoreply token.** Whoever runs the daemon decides what to delete, not a
  model that reads the text of strangers.

## Consequences

- WhatsApp keeps the conversation, on the phone and with the other person. Pairing again or
  `POST /chats/:jid/history` brings back what the phone still has, and a new message starts
  the conversation again.
- whatsmeow keeps in `session.db` what the account sent in the last seven days, to answer
  retries, and drops it on the first send after that.
- Backups made before keep the conversation.
- Older versions left the text they deleted or moved in the free space of `wa.db`, where the
  route does not reach. A `VACUUM` clears it, once
  ([operations](../operations.md#history-and-retention)). The daemon does not run it on its
  own, because it rewrites the whole file and needs up to twice its size in free disk.
- The question is still in the owner's phone. Quoted there after the delete, it comes back
  inside the new message, and nothing ties that one to the person anymore.
- A number with and without the ninth digit is one person only when WhatsApp says so. A
  caller that has just the number should ask for both forms.
- An older binary reads the database as before.
- The contract grows by one route, one error code and one audit event.
