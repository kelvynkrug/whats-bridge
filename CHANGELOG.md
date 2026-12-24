# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Initial project structure, architecture docs and ADRs.
- Daemon built on whatsmeow: pairing, reconnection, live, offline and history ingestion
  into SQLite with full text search, and retention.
- Local HTTP API, SSE events and the embedded dashboard.
- Two step send gate: draft and confirm, blocklist, rate limits, quiet hours, human
  pacing and the WhatsApp new conversation quota.
- Media: transcription with whisper.cpp, video keyframes, and outgoing image, video,
  audio and document messages.
- MCP server with the 16 `wa_*` tools.
- CLI with setup, lifecycle, doctor, launchd and systemd services, and an importer for
  data from an earlier Node.js bridge built on Baileys.
- Docker image and compose file.
- Dashboard in English and Brazilian Portuguese, chosen by the browser language.
- Dashboard unread inbox: read a conversation, transcribe audio, mark it as read and reply
  through the send gate, with the same preview and confirmations an agent gets.
- `POST /gate/drafts/:id/confirm`: the dashboard can approve a pending send draft.
- Pairing by phone number: `whats-bridge pair -phone <number>` prints a code to type on
  the phone instead of scanning the QR, backed by `POST /session/pair-code`.
- `wa_set_profile`: change the account's name, about text or photo through the two step
  gate, backed by `POST /profile/draft` and `POST /profile/confirm` (ADR 0012).
- Autoreply mode, off by default (`WA_AUTOREPLY_ENABLED`): a trusted local program answers
  a person who just wrote through `POST /auto/reply`, with its own token
  (`autoreply-token`), its own limits, a pause per chat when a human answers, a global
  switch that survives restarts (`whats-bridge auto on|off|status`, `GET /auto`,
  `POST /auto/pause`, `POST /auto/resume`, `POST /auto/chats/:jid/pause|resume`), an
  automatic pause after send failures and `autoreply.*` audit events. No MCP tool reaches
  it (ADR 0013).
- `WA_AUTOREPLY_OWNER_JID` and `WA_AUTOREPLY_OWNER_PER_HOUR`: the autoreply mode may write
  to the owner's own chat without a message to answer, so a support bot can ask the owner
  how to proceed. Every other rule of the mode still applies (ADR 0013).
- `consultForChat` and `ownerApprovalMessageId` on `POST /auto/reply`: the bot consults the
  owner about a client, and the owner's `/admin` message after it releases one answer to
  that client, who must be someone the mode is already talking to, even though they did not
  write again (`WA_AUTOREPLY_APPROVAL_WINDOW_MINUTES`,
  `WA_AUTOREPLY_APPROVAL_CONVERSATION_HOURS`, `AUTOREPLY_CONSULT_INVALID` and
  `AUTOREPLY_APPROVAL_*` refusals, `approvalConversationMs` in the status, `reason` in
  `autoreply.refused`, schema migration 9) (ADR 0013).
- `POST /auto/follow-up`, off by default (`WA_AUTOREPLY_FOLLOWUP_ENABLED`): the autoreply
  mode may write again to a person who wrote in the last `WA_AUTOREPLY_FOLLOWUP_INBOUND_DAYS`,
  was answered and did not write after that answer, so a sales bot can follow up a lead that
  went quiet. One per chat in `WA_AUTOREPLY_FOLLOWUP_CHAT_INTERVAL_HOURS` and
  `WA_AUTOREPLY_FOLLOWUP_PER_DAY` in all, inside the mode's limits, at most
  `WA_AUTOREPLY_FOLLOWUP_MAX_UNANSWERED` (2) in a row without the person writing back
  (`AUTOREPLY_FOLLOWUP_UNANSWERED_LIMIT`), reactions left out of who wrote last, never to the
  owner's chat, refused in quiet hours with `AUTOREPLY_FOLLOWUP_QUIET_HOURS` and how long until they
  end, `AUTOREPLY_FOLLOWUP_*` refusals, `detail.kind: "followup"` in the audit, a `followUp`
  object in `GET /auto` and its counters in `whats-bridge auto status`, schema migration 10
  (ADR 0014).
- `GET /auto/chats` and the dashboard's "Automatic replies" section: the switch of the whole
  mode (turning it off asks first), its counters, and each chat the mode is looking after
  with its latest messages marked person, bot or you, who wrote last, its state (bot on,
  waiting for the owner's answer to a consultation, taken over with the time left, paused)
  and a switch that pauses or resumes the mode in that chat through the existing routes.
  The section only shows on a daemon with `WA_AUTOREPLY_ENABLED=true`, and greys out when
  `GET /auto/chats` fails. The counts cover every chat, and only the newest 100 are read in
  full; migration 10 also indexes `autoreply_messages(ts)` and `autoreply_consults(created_at)`
  for it.
- `deliveredAt` and `readAt` on the account's own messages of direct chats, in
  `GET /messages` and `wa_read_messages` (schema migration 11).
- `wa_fetch_history` and `POST /chats/:jid/history`: ask the phone for messages older than
  the ones the daemon has (ADR 0015).
- Media that expired on the WhatsApp servers is asked from the phone again before
  `wa_media` answers `MEDIA_EXPIRED` (ADR 0015).
- Labels and chat settings are mirrored from WhatsApp: `GET /chats` shows `archived`,
  `pinned`, `muted`, `mutedUntil` and `labels`, and `wa_list_labels`, `wa_label_chat` and
  `wa_organize_chat` list the labels, label a chat, and archive, pin or mute it
  (`GET /labels`, `POST /chats/:jid/labels`, `POST /chats/:jid/organize`, schema migration
  12). Labels are created on the phone (ADR 0016).
- `POST /auto/stage`: the autoreply mode marks the stage of a conversation with one of the
  labels listed in `WA_AUTOREPLY_STAGES`, one at a time. `GET /auto` and `whats-bridge auto
  status` show the stages and which ones have no label on the account (ADR 0016).
- `whats-bridge auto create-labels`: creates the labels of `WA_AUTOREPLY_STAGES` that the
  account does not have, backed by `POST /auto/stages/labels` (ADR 0017).
- `POST /auto/react`: the autoreply mode reacts with an emoji of a closed list to the latest
  message of a person, when it asks for no answer. A reaction from the phone no longer counts
  as a human taking the chat over (ADR 0018).
- `wa_contact_profile`: the business profile (name, address, email, categories, opening
  hours) and the photo of a known contact or group, backed by `GET /contacts/:jid/profile`.
- A draft to a number never contacted checks that it is on WhatsApp (`NOT_ON_WHATSAPP`) and
  uses the address WhatsApp gives, which fixes Brazilian numbers typed with or without the
  ninth digit.

- `missing` event in `GET /events`: a message arrived without content and the phone did not
  send it within a minute (ADR 0015).
- `POST /chats/:jid/forget`: deletes the conversation with a person from the daemon, with its
  media files, drafts, names and what the autoreply mode asked the owner about them (ADR 0019).

### Changed

- MCP errors carry `action`, with what the agent must do next, and a `wa_media` result with
  `error` carries `errorAction`. The server instructions now hold the safety rules of every tool,
  with or without an account label, and `docs/agents.md` keeps only what the tools cannot say.
- A message deleted by retention or by `POST /chats/:jid/forget` also leaves the free pages and
  the search index of `wa.db`. What older versions already deleted needs one `VACUUM`
  (`docs/operations.md`).
- Messages sent to a chat with disappearing messages on now disappear too, like the ones
  sent from the phone.
- Sends go out one at a time, with a random wait of 60 to 90 seconds before a send to
  someone other than the last recipient (`WA_SEND_GAP_MIN_SECONDS`,
  `WA_SEND_GAP_MAX_SECONDS`).
- The pause between bubbles is now 3 to 5.5 seconds.

### Fixed

- Messages WhatsApp delivers only to the phone, such as the first one of a person who came
  from an ad, are asked from the phone instead of being lost.
- Contacts are now found by the name saved in the address book, not only by the name the
  contact chose for their own profile.
- Unread counts follow the phone: a chat read on another device, or marked as read or
  unread there, is read or unread here too.
- Reactions, poll votes, pins, comments and notices no longer make a chat unread, as on the
  phone. They used to leave chats unread for good, even after being read there; the counts
  already stored are corrected on the first start.
- Marking a chat as read now reaches the phone when the last thing received was a reaction.
- `whats-bridge restart` with the launchd service unloads and loads it again, so the daemon
  no longer stays down after an upgrade because launchd refused the new binary. `stop`
  followed by `start`, and `service install` over a loaded service, no longer fail while
  launchd is still unloading it.

[Unreleased]: https://github.com/kelvynkrug/whats-bridge/commits/main
