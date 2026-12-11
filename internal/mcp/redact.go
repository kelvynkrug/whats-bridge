package mcp

// The daemon returns the real phone behind a LID (phoneJid in /chats, senderPhoneJid
// in /messages) only to authenticated HTTP consumers. For an agent, a full number
// derived from a LID follows the "masked, never raw" rule, so the MCP tools strip it.

// omitKeys copies an object without the given keys; anything that is not an object
// passes through untouched.
func omitKeys(value any, keys ...string) any {
	obj, ok := value.(jsonObject)
	if !ok {
		return value
	}
	out := make(jsonObject, 0, len(obj))
	for _, m := range obj {
		drop := false
		for _, k := range keys {
			if m.Key == k {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, m)
		}
	}
	return out
}

// redactList removes keys from every item of payload[listKey], keeping the rest of
// the payload.
func redactList(payload any, listKey string, keys ...string) any {
	obj, ok := payload.(jsonObject)
	if !ok {
		return payload
	}
	list, ok := obj.get(listKey)
	if !ok {
		return payload
	}
	items, ok := list.([]any)
	if !ok {
		return payload
	}
	redacted := make([]any, len(items))
	for i, item := range items {
		redacted[i] = omitKeys(item, keys...)
	}
	out := make(jsonObject, len(obj))
	copy(out, obj)
	for i := range out {
		if out[i].Key == listKey {
			out[i].Value = redacted
		}
	}
	return out
}

// redactChats strips phoneJid from every chat of a GET /chats response.
func redactChats(payload any) any {
	return redactList(payload, "chats", "phoneJid")
}

// redactMessages strips senderPhoneJid from every message of a GET /messages response.
func redactMessages(payload any) any {
	return redactList(payload, "messages", "senderPhoneJid")
}
