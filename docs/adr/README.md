# Architecture Decision Records

This directory records the significant architecture decisions of whats-bridge, in the
format described in [ADR 0001](0001-record-architecture-decisions.md). Each record explains
the context, the decision and its consequences. For how the system works today, see
[`architecture.md`](../architecture.md).

| ADR | Title | Status |
|---|---|---|
| [0001](0001-record-architecture-decisions.md) | Record architecture decisions | Accepted |
| [0002](0002-use-whatsmeow-instead-of-baileys.md) | Use whatsmeow instead of Baileys | Accepted |
| [0003](0003-single-go-binary-with-subcommands.md) | Single Go binary with subcommands | Accepted |
| [0004](0004-keep-a-stable-http-and-mcp-contract.md) | Keep a stable HTTP and MCP contract | Accepted |
| [0005](0005-two-sqlite-databases-with-modernc.md) | Two SQLite databases with modernc | Accepted |
| [0006](0006-store-raw-messages-as-webmessageinfo-protojson.md) | Store raw messages as WebMessageInfo protojson | Accepted |
| [0007](0007-serialize-the-send-gate.md) | Serialize the send gate | Accepted |
| [0008](0008-message-capping-via-mex-query.md) | Message capping via MEX query | Accepted |
| [0009](0009-run-side-by-side-with-the-earlier-bridge.md) | Run side by side with the earlier bridge | Accepted |
| [0010](0010-import-baileys-based-databases.md) | Import Baileys-based databases | Accepted |
| [0011](0011-let-the-dashboard-confirm-sends.md) | Let the dashboard confirm sends | Accepted |
| [0012](0012-change-the-profile-behind-the-gate.md) | Change the profile behind the gate | Accepted |
| [0013](0013-autoreply-mode-for-a-trusted-executor.md) | Autoreply mode for a trusted executor | Accepted |
| [0014](0014-follow-up-messages-in-the-autoreply-mode.md) | Follow-up messages in the autoreply mode | Accepted |
| [0015](0015-ask-the-phone-for-what-the-daemon-lacks.md) | Ask the phone for what the daemon lacks | Accepted |
| [0016](0016-organize-chats-and-label-their-stage.md) | Organize chats and label their stage | Accepted |
| [0017](0017-create-the-labels-of-the-stages-from-the-command-line.md) | Create the labels of the stages from the command line | Accepted |
| [0018](0018-reactions-in-the-autoreply-mode.md) | Reactions in the autoreply mode | Accepted |
| [0019](0019-forget-the-conversation-with-a-person.md) | Forget the conversation with a person | Accepted |

## Adding a record

1. Copy the structure of an existing record: Title, Status, Date, Context, Decision,
   Consequences.
2. Use the next free number and a short kebab-case title: `0011-short-title.md`.
3. Add it to the table above in the same pull request.
4. To change a past decision, write a new record and mark the old one
   `Superseded by NNNN`. Do not rewrite accepted records.
