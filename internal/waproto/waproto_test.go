package waproto

import (
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestEnumNumbersMatchBaileys(t *testing.T) {
	deviceSync := map[string]int32{
		"EPHEMERAL_SYNC_RESPONSE":                      4,
		"HISTORY_SYNC_NOTIFICATION":                    5,
		"APP_STATE_SYNC_KEY_SHARE":                     6,
		"APP_STATE_SYNC_KEY_REQUEST":                   7,
		"MSG_FANOUT_BACKFILL_REQUEST":                  8,
		"INITIAL_SECURITY_NOTIFICATION_SETTING_SYNC":   9,
		"APP_STATE_FATAL_EXCEPTION_NOTIFICATION":       10,
		"PEER_DATA_OPERATION_REQUEST_MESSAGE":          16,
		"PEER_DATA_OPERATION_REQUEST_RESPONSE_MESSAGE": 17,
		"LID_MIGRATION_MAPPING_SYNC":                   22,
	}
	if len(DeviceSyncProtocolTypes) != len(deviceSync) {
		t.Fatalf("device sync set has %d entries, want %d", len(DeviceSyncProtocolTypes), len(deviceSync))
	}
	for name, id := range deviceSync {
		if waE2E.ProtocolMessage_Type_value[name] != id {
			t.Errorf("%s: whatsmeow number %d, Baileys %d", name, waE2E.ProtocolMessage_Type_value[name], id)
		}
		if !IsDeviceSyncProtocolType(waE2E.ProtocolMessage_Type(id)) {
			t.Errorf("%s not in the device sync set", name)
		}
	}
	if IsDeviceSyncProtocolType(waE2E.ProtocolMessage_MESSAGE_EDIT) || IsDeviceSyncProtocolType(waE2E.ProtocolMessage_REVOKE) {
		t.Error("edit and revoke are conversation, not device sync")
	}

	copies := map[string]int32{"HD_VIDEO_DUAL_UPLOAD": 5, "HD_IMAGE_DUAL_UPLOAD": 10, "MOTION_PHOTO": 12, "HEVC_VIDEO_DUAL_UPLOAD": 19}
	for name, id := range copies {
		if waE2E.MessageAssociation_AssociationType_value[name] != id {
			t.Errorf("%s: whatsmeow number %d, Baileys %d", name, waE2E.MessageAssociation_AssociationType_value[name], id)
		}
		if !IsMediaCopyAssociation(waE2E.MessageAssociation_AssociationType(id)) {
			t.Errorf("%s not in the media copy set", name)
		}
	}
	if IsMediaCopyAssociation(waE2E.MessageAssociation_MEDIA_ALBUM) {
		t.Error("an album photo is content")
	}

	if waE2E.ProtocolMessage_REVOKE != 0 || waE2E.ProtocolMessage_MESSAGE_EDIT != 14 {
		t.Error("REVOKE and MESSAGE_EDIT numbers changed")
	}
	if MessageChangeKind(waE2E.ProtocolMessage_REVOKE) != ChangeRevoke || MessageChangeKind(waE2E.ProtocolMessage_MESSAGE_EDIT) != ChangeEdit {
		t.Error("change kinds")
	}
	if MessageChangeKind(waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION) != "" {
		t.Error("history sync is not a change")
	}
}

func TestBroadcastAndStatus(t *testing.T) {
	for _, jid := range []string{"status@broadcast", "1668693821@broadcast", "120363000000000001@newsletter"} {
		if !IsBroadcastJID(jid) {
			t.Errorf("%s should be broadcast", jid)
		}
	}
	if IsBroadcastJID("5551999998888@s.whatsapp.net") || IsBroadcastJID("120363000000000000@g.us") {
		t.Error("chat flagged as broadcast")
	}
	group := types.NewJID("120363000000000000", types.GroupServer)
	info := &types.MessageInfo{MessageSource: types.MessageSource{Chat: group}}
	text := &waE2E.Message{Conversation: proto.String("oi")}
	if IsStatus(info, text) {
		t.Error("plain group message flagged as status")
	}
	info.StanzaTag = "status"
	if !IsStatus(info, text) {
		t.Error("<status> stanza from a group is a group status")
	}
	info.StanzaTag = "message"
	wrapped := &waE2E.Message{GroupStatusMessageV2: &waE2E.FutureProofMessage{Message: text}}
	if !IsStatus(info, wrapped) {
		t.Error("group status wrapper is a group status")
	}
}

func TestRedundantAndContent(t *testing.T) {
	album := &waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{ExpectedImageCount: proto.Uint32(3)}}
	if !IsRedundantMessage(album) {
		t.Error("album header is redundant")
	}
	child := func(a waE2E.MessageAssociation_AssociationType) *waE2E.Message {
		return &waE2E.Message{
			MessageContextInfo:     &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{AssociationType: a.Enum()}},
			AssociatedChildMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}},
		}
	}
	if !IsRedundantMessage(child(waE2E.MessageAssociation_HD_IMAGE_DUAL_UPLOAD)) {
		t.Error("HD copy is redundant")
	}
	if IsRedundantMessage(child(waE2E.MessageAssociation_STICKER_ANNOTATION)) {
		t.Error("unknown association is content")
	}
	if HasContent(&waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}, MessageContextInfo: &waE2E.MessageContextInfo{}}) {
		t.Error("key distribution only has no content")
	}
	if !HasContent(&waE2E.Message{Conversation: proto.String("oi"), SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{}}) {
		t.Error("text with key distribution has content")
	}
}

func TestClassification(t *testing.T) {
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	cases := []struct {
		msg      *waE2E.Message
		typ      string
		text     string
		caption  string
		viewOnce bool
	}{
		{&waE2E.Message{Conversation: proto.String("oi")}, TypeText, "oi", "<nil>", false},
		{&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("link")}}, TypeText, "link", "<nil>", false},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("foto")}}, TypeImage, "[Imagem] foto", "foto", false},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}, TypeImage, "[Imagem enviada]", "<nil>", false},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{}}, TypeDocument, "[Documento: arquivo]", "<nil>", false},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{FileName: proto.String("a.pdf")}}, TypeDocument, "[Documento: a.pdf]", "<nil>", false},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}, TypeAudio, "[Áudio enviado]", "<nil>", false},
		{&waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{}}, TypeReaction, "[Reação]", "<nil>", false},
		{&waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}}}}, TypeVideo, "[Vídeo enviado]", "<nil>", true},
		{&waE2E.Message{EphemeralMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{Conversation: proto.String("some")}}}, TypeText, "some", "<nil>", false},
		{&waE2E.Message{DocumentWithCaptionMessage: &waE2E.FutureProofMessage{Message: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String("c")}}}}, TypeDocument, "[Documento] c", "c", false},
		{&waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{}}, TypeUnknown, "<nil>", "<nil>", false},
	}
	for i, c := range cases {
		inner, viewOnce := Unwrap(c.msg)
		if got := MessageType(inner); got != c.typ {
			t.Errorf("case %d: type %s, want %s", i, got, c.typ)
		}
		if got := str(ExtractText(inner)); got != c.text {
			t.Errorf("case %d: text %q, want %q", i, got, c.text)
		}
		if got := str(ExtractCaption(inner)); got != c.caption {
			t.Errorf("case %d: caption %q, want %q", i, got, c.caption)
		}
		if viewOnce != c.viewOnce || IsViewOnce(c.msg) != c.viewOnce {
			t.Errorf("case %d: viewOnce %v, want %v", i, viewOnce, c.viewOnce)
		}
	}
	quoted := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("resposta"),
		ContextInfo: &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{Conversation: proto.String("original")}},
	}}
	if got := str(QuotedText(quoted)); got != "original" {
		t.Errorf("quoted text %q", got)
	}
}

func TestUnwrapDeviceSent(t *testing.T) {
	inner := &waE2E.Message{Conversation: proto.String("oi")}
	outer := &waE2E.Message{
		DeviceSentMessage:  &waE2E.DeviceSentMessage{Message: inner},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: []byte{1}},
	}
	got := UnwrapDeviceSent(outer)
	if got.GetConversation() != "oi" || len(got.GetMessageContextInfo().GetMessageSecret()) != 1 {
		t.Errorf("unexpected %v", got)
	}
	viewOnce := &waE2E.Message{ViewOnceMessage: &waE2E.FutureProofMessage{Message: inner}}
	if UnwrapDeviceSent(viewOnce) != viewOnce {
		t.Error("view once must stay wrapped")
	}
}
