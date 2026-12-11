// Package rawmsg is the codec of messages.raw_json: the protojson form of a
// waWeb.WebMessageInfo, with lowerCamel field names and enum numbers.
//
// It is the same shape Baileys stored, so SQL that reads JSON paths such as
// $.message.protocolMessage.type, $.message.messageContextInfo.messageAssociation.associationType
// and $.key keeps working. FromBaileys converts rows written by a Baileys-based bridge into this form.
//
// Note that whatsmeow's proto names some fields with upper-case acronyms, so the key is
// {"remoteJID", "fromMe", "ID", "participant"} where Baileys wrote remoteJid and id.
package rawmsg

import (
	"bytes"
	"encoding/json"
	"fmt"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// marshalOpts is how raw_json is written: lowerCamel JSON names and enum numbers, so a
// protocolMessage.type compares as a number in SQL. AllowPartial because the key is a
// proto2 required field and some imported rows are just "{}".
var marshalOpts = protojson.MarshalOptions{UseEnumNumbers: true, AllowPartial: true}

// unmarshalOpts tolerates fields and enum names the pinned proto does not know, and
// messages without the required key.
var unmarshalOpts = protojson.UnmarshalOptions{DiscardUnknown: true, AllowPartial: true}

// Encode builds the raw_json of a message received or sent through whatsmeow. msg must be
// the message as it arrived (still wrapped, for example in viewOnceMessage), not the
// unwrapped event message, so view-once stays detectable.
func Encode(info *types.MessageInfo, msg *waE2E.Message) (string, error) {
	if info == nil {
		return "", fmt.Errorf("rawmsg: nil message info")
	}
	key := &waCommon.MessageKey{
		RemoteJID: proto.String(info.Chat.String()),
		FromMe:    proto.Bool(info.IsFromMe),
		ID:        proto.String(info.ID),
	}
	wmi := &waWeb.WebMessageInfo{Key: key, Message: msg}
	if info.IsGroup || info.Chat.Server == types.BroadcastServer {
		if !info.Sender.IsEmpty() {
			key.Participant = proto.String(info.Sender.ToNonAD().String())
		}
	}
	if !info.Timestamp.IsZero() {
		wmi.MessageTimestamp = proto.Uint64(uint64(info.Timestamp.Unix()))
	}
	if info.PushName != "" {
		wmi.PushName = proto.String(info.PushName)
	}
	return Marshal(wmi)
}

// Marshal writes a WebMessageInfo in the raw_json form. protojson adds random whitespace
// on purpose; the output is compacted so equal messages give equal strings.
func Marshal(wmi *waWeb.WebMessageInfo) (string, error) {
	b, err := marshalOpts.Marshal(wmi)
	if err != nil {
		return "", fmt.Errorf("rawmsg: marshal: %w", err)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return "", fmt.Errorf("rawmsg: compact: %w", err)
	}
	return buf.String(), nil
}

// Decode parses a raw_json value. Unknown fields and unknown enum names are discarded.
func Decode(raw string) (*waWeb.WebMessageInfo, error) {
	var wmi waWeb.WebMessageInfo
	if err := unmarshalOpts.Unmarshal([]byte(raw), &wmi); err != nil {
		return nil, fmt.Errorf("rawmsg: decode: %w", err)
	}
	return &wmi, nil
}
