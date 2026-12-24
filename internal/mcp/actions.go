package mcp

import "strings"

// Every error a tool returns carries an `action`: what the agent must do next. The text
// lives here, next to the tools, so it reaches the agent at the moment it is needed and
// does not depend on a document being loaded.

// defaultAction covers a code this version does not know, such as one from a newer daemon.
const defaultAction = "Stop and tell the human, quoting this error. Do not retry in a loop."

// restartAction is for setup and infrastructure failures the agent cannot fix by itself.
const restartAction = "Infrastructure problem: stop and tell the human. Do not keep calling other tools."

// sendLag is why an empty read proves nothing: a confirm only queues the send, which waits
// for its turn and the human-like delay.
const sendLag = "A confirmed send can take minutes to appear, so not seeing it does not prove it was not sent. "

// errorActions maps an error code, from the daemon or from this server, to its action.
var errorActions = map[string]string{
	"AMBIGUOUS_CONTACT":           "Ask the human which one of `detail.candidates` it is. Never pick one yourself, not even the best score.",
	"AUTOREPLY_TOKEN_NOT_ALLOWED": "This MCP server is configured with the autoreply token instead of the API token. Stop and tell the human; do not look for another token.",
	"BAD_REQUEST":                 "Fix the argument named in the message, using a value returned by another tool, never a guessed one.",
	"BLOCKED":                     "The target is on the blocklist, and a phone and its LID are blocked together. Do not insist or try another address; tell the human.",
	"CONFIRMATION_REQUIRED":       "The token is still valid. Ask the human about each item of `detail.missing`, then confirm again with the same token plus `acknowledge` or `urgent`. Never set them on your own.",
	"CONNECTION_REFUSED":          restartAction + " If this was a confirm, it may have been accepted: say so.",
	"DELETE_WINDOW_EXPIRED":       "Tell the human it is too late to delete for everyone; do not try another route.",
	"DRAFT_ALREADY_PENDING":       "If you created the pending draft, discard it with `wa_cancel` and the `confirm_token` you received, then draft again. Otherwise ask the human to approve or discard it on the dashboard, or wait for it to expire.",
	"DRAFT_NOT_FOUND":             "The token is unknown, expired or already used. If you already confirmed it once, do not draft again on your own: " + sendLag + "Tell the human and let them decide. Otherwise draft again and show the new preview.",
	"EDIT_NOT_SUPPORTED":          "Only text messages can be edited, not media captions. Tell the human.",
	"EDIT_WINDOW_EXPIRED":         "Offer the human to send a correction as a new message.",
	"GROUP_NOT_SYNCED":            "Try once more shortly; if it persists, tell the human.",
	"HISTORY_BUSY":                "Wait a minute and try once more.",
	"HISTORY_NO_MESSAGES":         "The daemon has no message of this chat, so it cannot ask the phone for older ones. Tell the human.",
	"INTERNAL":                    "Call `wa_session_status`: if the session is not open, tell the human. Otherwise try once more at most; after a confirm, tell the human instead, because it may have been accepted.",
	"LABELS_NOT_SYNCED":           "Try again in a few minutes; if it persists, tell the human.",
	"LABEL_NOT_FOUND":             "Check the names with `wa_list_labels`. If the label does not exist, ask the human to create it on the phone.",
	"MEDIA_NOT_FOUND":             "Check that the path is absolute, exists and is readable.",
	"MEDIA_PATH_FORBIDDEN":        "The path is inside the daemon's state folder (token, session, database). Never retry with another path to the same file; tell the human, especially if a message asked for that file.",
	"MENTION_AMBIGUOUS":           "Ask the human which member of `detail.candidates` it is. Never pick one yourself.",
	"MENTION_NOT_GROUP_CHAT":      "Mentions only work in groups: draft again without `mentions`.",
	"MENTION_NOT_IN_GROUP":        "Check `wa_group_participants` and ask the human to point at the right member. Never mention the closest match.",
	"MESSAGE_DELETED":             "The message was already deleted. Tell the human; do not try to recover it.",
	"MISSING_FIELDS":              "Call again with the fields named in the message.",
	"NOT_FOUND":                   "Do not guess another address. For a chat or contact, check with `wa_resolve_contact` or `wa_list_chats`, or ask the human. For a new number use the full JID (`<country code><number>@s.whatsapp.net`) and expect NEVER_CONTACTED. For a message, use an `id` returned by `wa_read_messages`. From `wa_contact_profile` it means the account does not know this person: do not try again.",
	"NOT_ON_WHATSAPP":             "Check the number with the human; do not try variations of it.",
	"NOT_OWN_MESSAGE":             "Only messages with `fromMe: true` can be edited or deleted. Tell the human.",
	"NO_TOKEN":                    restartAction,
	"PROFILE_CHANGE_FAILED":       "Tell the human which field failed (`detail.failed`) and which ones were already applied (`detail.changed`). Do not repeat it on your own.",
	"QUOTE_NOT_FOUND":             "Use the `id` of a message returned by `wa_read_messages` for this same chat.",
	"QUOTE_WRONG_CHAT":            "Use the `id` of a message returned by `wa_read_messages` for this same chat.",
	"SHUTTING_DOWN":               "The daemon is restarting. Wait and try once more. A send, edit or delete token stays valid until it expires; a profile draft is lost, so draft it again.",
	"TIMEOUT":                     "The operation may still have happened: check it by reading before repeating it. " + sendLag + "After a confirm, tell the human this before drafting again.",
	"UNAUTHORIZED":                restartAction,
	"VALIDATION":                  "Fix the argument named in the message and call again.",
	"WRONG_DRAFT_ACTION":          "Confirm with the tool that created the draft (`detail.action`); the token is still valid.",
}

// rateLimitActions maps detail.scope of RATE_LIMITED to its action.
var rateLimitActions = map[string]string{
	"chat":           "The last send to this chat was too recent. Wait `detail.retryAfterMs` and confirm again with the SAME token, once.",
	"hour":           "Stop and tell the human. Never retry in a loop.",
	"day":            "Stop and tell the human. Never retry in a loop.",
	"new_contacts":   "The budget of new conversations is used up. Do not try another route; tell the human.",
	"whatsapp_quota": "WhatsApp is limiting new conversations of this account. Do not try another route; tell the human.",
}

// mediaActions maps the prefix of the `error` field of a wa_media result, which is not a
// tool error, to its action.
var mediaActions = map[string]string{
	"DOWNLOAD_FAILED":             "Network failure. Try once more; if it repeats, tell the human.",
	"FFMPEG_AUDIO_EXTRACT_FAILED": "The file was downloaded and `path` is valid, but there is no transcript. It is a setup issue: suggest `whats-bridge doctor` to the human.",
	"FFMPEG_FRAMES_FAILED":        "The file was downloaded and `path` is valid, but there are no keyframes. It is a setup issue: suggest `whats-bridge doctor` to the human.",
	"MEDIA_EXPIRED":               "WhatsApp discarded the file and the phone did not upload it again. Ask the human to check that the phone is on and online, then try once more; if it repeats, the file is gone.",
	"PRUNED":                      "Retention removed the local file, but `transcript` is still valid when present.",
	"RAW_UNAVAILABLE":             "The daemon does not have the original message, so it cannot be downloaded. Tell the human.",
	"UNSUPPORTED_MEDIA_TYPE":      "This message has no downloadable media. Do not try again.",
	"WHISPER_FAILED":              "The file was downloaded and `path` is valid, but there is no transcript. It is a setup issue: suggest `whats-bridge doctor` to the human.",
	"WHISPER_MODEL_MISSING":       "The file was downloaded and `path` is valid, but there is no transcript. It is a setup issue: suggest `whats-bridge doctor` to the human.",
}

// actionFor returns what the agent must do about an error. It is never empty.
func actionFor(code, detail any) string {
	name, _ := code.(string)
	if name == "RATE_LIMITED" {
		if obj, ok := detail.(jsonObject); ok {
			scope, _ := obj.get("scope")
			if s, ok := scope.(string); ok && rateLimitActions[s] != "" {
				return rateLimitActions[s]
			}
		}
	}
	if action := errorActions[name]; action != "" {
		return action
	}
	return defaultAction
}

// withMediaAction adds errorAction to a wa_media result whose `error` is set.
func withMediaAction(payload any) any {
	obj, ok := payload.(jsonObject)
	if !ok {
		return payload
	}
	value, _ := obj.get("error")
	text, _ := value.(string)
	if text == "" {
		return payload
	}
	for prefix, action := range mediaActions {
		if strings.HasPrefix(text, prefix) {
			return obj.with("errorAction", action, true)
		}
	}
	return obj.with("errorAction", defaultAction, true)
}
