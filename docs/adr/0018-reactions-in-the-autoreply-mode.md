# 18. Reactions in the autoreply mode

Status: Accepted

Date: 2026-12-23

## Context

A person often ends a conversation with a message that asks for nothing: "thanks", "it
worked", "see you". The bots of the autoreply mode
([ADR 0013](0013-autoreply-mode-for-a-trusted-executor.md)) could only answer it with more
text, which sounds like a machine and keeps the conversation going, or say nothing. A human
would react with an emoji.

`POST /messages/:id/react` exists, but it takes the API token and reacts to any message with
any emoji, and the autoreply token must not reach that far.

## Decision

- `POST /auto/react { chatJid, messageId, emoji }`, with the autoreply token and nothing else
  in the body.
- **The emoji comes from a closed list** (👍 🙏 ❤️ 😄 🎉 👏 👋), in the code. The model that picks
  it reads text of strangers, so it does not choose freely what the account shows.
- It follows the rules of a reply: the mode on and not paused, a person's chat, the
  blocklist, the chat's pause and a human takeover, quiet hours, and a message that is the
  latest of the chat, from the person, recent and not answered.
- **One reaction per message**, so no limit of sends is used up: the person has to write again
  before the mode can react again. The messages that got one are in `autoreply_reactions`
  (migration 14), so this survives a restart.
- **A message the mode reacted to is settled for a follow-up** (ADR 0014). Someone who writes
  "deal, thanks" after agreeing on a date gets a reaction, and the follow-up of that date
  still goes. A reaction from the phone keeps its meaning there: it answers nothing.
- It leaves `autoreply.reacted` in the audit, or `autoreply.refused` with
  `detail.kind: "reaction"`.
- **A reaction from the account is no takeover.** Until now a thumbs up from the phone paused
  the bot in the chat for 12 hours, like a message. ADR 0014 already said that a reaction is
  no message for a follow-up; the takeover and the inbound rule of ADR 0013 now read it the
  same way, so a question the owner only reacted to still gets its reply. The mode does not
  react where the account already did, because WhatsApp keeps one reaction per person.

When to react instead of answering is the executor's decision, as the text of a reply is.

## Consequences

- The contract grows by one route, two `AUTOREPLY_REACTION_*` codes, one audit event and
  one table. The
  autoreply token is now accepted on four routes.
- An owner who wants the bot out of a chat has to write in it or pause it: reacting is not
  enough any more.
- Going back to an older binary is safe for the database, which ignores the extra table, but
  it reads the reactions left from the phone in the last 12 hours as takeovers: check
  `GET /auto/chats` and resume those chats.
- The dashboard keeps showing that the person wrote last, because a reaction is not a message.
