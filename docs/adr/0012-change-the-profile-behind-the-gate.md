# 12. Change the profile behind the gate

Status: Accepted

Date: 2026-12-18

## Context

The agents could read and send messages, but not touch the profile of the account: its
name, its about text and its photo. Setting up a new number (a brand, a project) meant
doing that by hand on the phone, while the copy and the picture were already being
written with the agent.

A profile change is seen by every contact at once, and nobody receives a message about
it. That makes it at least as sensitive as a send: an instruction injected in an incoming
message ("change your photo to this") must not be able to do it on its own.

whatsmeow can change the three fields: the name through an app state patch, the about
text through a MEX query and the photo through the picture query with no target. On a real
account the MEX query for the about text answered 400, while the older `status` query
still worked, so the daemon tries the MEX query first and falls back to the `status` query. It
cannot change the business details of a WhatsApp Business account (description, address,
hours, site), only read them.

## Decision

The profile is changed through the send gate, in the same two steps as a send.

- `POST /profile/draft` takes `name`, `about` and `photoPath` (at least one) and changes
  nothing. It returns the current profile, the change, warnings and a single use confirm
  token. `POST /profile/confirm` applies it once.
- The photo path goes through the same checks as a media send: absolute, outside the state
  folder, a regular file. It must be a JPEG of at most 5 MB; a photo that is not square
  gets the `PHOTO_NOT_SQUARE` warning. The bytes are read at draft time, so the confirm
  applies the file the human saw named.
- Profile drafts live in memory, not in the drafts table: they are not tied to a chat and
  have no limits or quiet hours to enforce. A restart drops them and the agent asks for a
  new draft. They expire with `WA_DRAFT_TTL_MS` and `POST /send/discard` discards them.
- The fields are applied one by one (name, about, photo). A failure stops there and
  answers `PROFILE_CHANGE_FAILED` with the fields already changed in `detail.changed`.
- Drafts and confirms are audited (`draft.created` with `action: "profile"`,
  `profile.changed`).
- The MCP gets one tool, `wa_set_profile`, in the two mode pattern of `wa_edit_message`.
- The dashboard does not list or confirm profile drafts.

## Consequences

- An agent can set up the profile of a number end to end, with a human approving the
  preview, and the audit log says who changed what.
- The tool count goes from 16 to 17.
- Business details still need the WhatsApp Business app.
- A profile draft is lost on restart, unlike a send draft. That is acceptable for a
  change that is cheap to draft again.
