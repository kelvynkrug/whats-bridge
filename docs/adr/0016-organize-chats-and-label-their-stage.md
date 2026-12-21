# 16. Organize chats and label their stage

Status: Accepted

Date: 2026-12-21

## Context

WhatsApp keeps labels (lists, on a personal account) and whether a chat is archived, pinned
or muted in the app state, a set of encrypted collections shared by every device of the
account. The daemon ignored them, so an agent could not tell an archived chat from an active
one, and the bot of the autoreply mode had no way to show the owner where each conversation
is.

whatsmeow reports only the changes made after the pairing. A session paired before this
record would never learn what was already set.

## Decision

- The daemon mirrors labels and chat settings in `wa.db` (migration 12). It reads each
  collection in full once, keeps it current with the live events, and reads it again when
  whatsmeow does a full sync or the account is paired again. The full read uses its own
  memory and does not touch the state that whatsmeow keeps.
- `GET /labels`, `POST /chats/:jid/labels` and `POST /chats/:jid/organize`, with the tools
  `wa_list_labels`, `wa_label_chat` and `wa_organize_chat`. `GET /chats` shows how each chat
  is organized. None of them needs the send gate, because the other person sees nothing.
- **Only the owner creates labels, on the phone.** The daemon finds them by name, without
  minding case or extra spaces, and refuses a name that does not exist.
- `POST /auto/stage` lets the executor of the autoreply mode mark where a person's chat is.
  It takes only the autoreply token and **only the labels listed in `WA_AUTOREPLY_STAGES`**.
  A chat has one stage: setting one takes the others off, and labels that are not stages are
  never touched.
- A stage follows the rules of a reply that make sense without a message: the mode on and
  not paused, a person's chat, the blocklist, the chat's pause and a human takeover. The
  person must have written before. Quiet hours and the limits of messages do not apply.
- A configured stage without a label is a warning in the log and in `whats-bridge auto
  status`, never a failed boot.

## Consequences

- The contract grows by four routes, three tools and the optional fields of `ChatSummary`,
  all additive ([ADR 0004](0004-keep-a-stable-http-and-mcp-contract.md)).
- Text of a person can make the executor choose a wrong stage, but not reach a label outside
  the list, another chat setting or another route.
- A person's chat has two addresses (LID and phone) and WhatsApp may use either. The mirror
  stores the one WhatsApp used, reads look at both, once the daemon knows them, and the newest
  wins.
- `archived` can be out of date: with "keep chats archived" off on the phone, a new message
  takes the chat out of the archive without telling the other devices.
- A label or setting that WhatsApp removes, instead of turning off, is only noticed at the
  next full read.
- The daemon does not enforce how many chats WhatsApp allows to be pinned.
