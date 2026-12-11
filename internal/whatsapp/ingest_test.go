package whatsapp

import (
	"errors"
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
)

const (
	ana   = "5551999998888@s.whatsapp.net"
	grupo = "120363000000000000@g.us"
	day   = 24 * time.Hour
)

// historyMsg is a history sync entry with plain text.
func historyMsg(id, chat, text string, ts time.Time, fromMe bool) *waHistorySync.HistorySyncMsg {
	return &waHistorySync.HistorySyncMsg{Message: &waWeb.WebMessageInfo{
		Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat), ID: proto.String(id), FromMe: proto.Bool(fromMe)},
		Message:          &waE2E.Message{Conversation: proto.String(text)},
		MessageTimestamp: proto.Uint64(uint64(ts.Unix())),
		PushName:         proto.String("Ana"),
	}}
}

func conversation(id, name string, ts time.Time, msgs ...*waHistorySync.HistorySyncMsg) *waHistorySync.Conversation {
	c := &waHistorySync.Conversation{ID: proto.String(id), Messages: msgs, ConversationTimestamp: proto.Uint64(uint64(ts.Unix()))}
	if name != "" {
		c.Name = proto.String(name)
	}
	return c
}

func historyEvent(convs ...*waHistorySync.Conversation) *events.HistorySync {
	return &events.HistorySync{Data: &waHistorySync.HistorySync{SyncType: waHistorySync.HistorySync_RECENT.Enum(), Conversations: convs}}
}

func TestHistoryOnlyWindowNoStatusNoUnread(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	h.client.emit(historyEvent(
		conversation(ana, "", now.Add(-day),
			historyMsg("h1", ana, "mensagem de ontem", now.Add(-day), false),
			historyMsg("h2", ana, "mensagem de 10 dias atrás", now.Add(-10*day), false),
		),
		conversation("status@broadcast", "", now.Add(-day), historyMsg("h3", "status@broadcast", "status", now.Add(-day), false)),
		conversation("123@newsletter", "", now.Add(-day), historyMsg("h4", "123@newsletter", "canal", now.Add(-day), false)),
		conversation(grupo, "Padel de segunda", now.Add(-day)),
		conversation("120363999@g.us", "Grupo parado", now.Add(-30*day)),
	))

	h1, _ := h.store.GetMessage("h1")
	if h1 == nil {
		t.Fatal("message inside the window must be imported")
	}
	if d := h1.TS - now.Add(-day).UnixMilli(); d < -1000 || d > 1000 {
		t.Errorf("timestamp is the message's, not the import's: off by %dms", d)
	}
	for _, id := range []string{"h2", "h3", "h4"} {
		if m, _ := h.store.GetMessage(id); m != nil {
			t.Errorf("%s must not be imported", id)
		}
	}
	if got := h.store.chat(ana).UnreadCount; got != 0 {
		t.Errorf("history must not add unread, got %d", got)
	}
	if len(h.receivedIDs()) != 0 {
		t.Error("history must not fire OnMessage")
	}
	if got := str(h.store.chat(grupo).Name); got != "Padel de segunda" {
		t.Errorf("group named from history: %q", got)
	}
	if _, ok := h.store.chats["120363999@g.us"]; ok {
		t.Error("chat outside the window must not be named")
	}
	raw, _ := h.store.GetRawJSON("h1")
	if wm, err := rawmsg.Decode(raw); err != nil || wm.GetMessage().GetConversation() != "mensagem de ontem" {
		t.Errorf("raw_json must decode back: %v", err)
	}
}

func TestHistoryDoesNotOverwrite(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	h.live(t, textEvent("x1", ana, ana, "versão ao vivo", now))
	h.client.emit(historyEvent(conversation(ana, "", now, historyMsg("x1", ana, "versão do histórico", now, false))))
	m, _ := h.store.GetMessage("x1")
	if str(m.Text) != "versão ao vivo" {
		t.Errorf("history overwrote: %q", str(m.Text))
	}
}

func TestHistoryDaysZeroDisablesImport(t *testing.T) {
	h := newHarness(t, 0)
	h.client.emit(historyEvent(conversation(ana, "", time.Now(), historyMsg("z1", ana, "oi", time.Now(), false))))
	if m, _ := h.store.GetMessage("z1"); m != nil {
		t.Error("WA_HISTORY_DAYS=0 must disable the import")
	}
}

func TestOfflineQueueEntersCountsAndNotifiesOnce(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	if !h.live(t, textEvent("o1", ana, ana, "chegou com o daemon parado", now)) {
		t.Fatal("first delivery must insert")
	}
	if h.live(t, textEvent("o1", ana, ana, "chegou com o daemon parado", now)) {
		t.Fatal("redelivery must not insert")
	}
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Errorf("unread %d, want 1", got)
	}
	if got := h.receivedIDs(); !slices.Equal(got, []string{"o1"}) {
		t.Errorf("notified %v", got)
	}
}

func TestRedeliveryDoesNotOverwriteNorCount(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	h.live(t, textEvent("d1", ana, ana, "versão ao vivo", now))
	h.live(t, textEvent("d1", ana, ana, "versão reentregue", now))
	m, _ := h.store.GetMessage("d1")
	if str(m.Text) != "versão ao vivo" {
		t.Errorf("redelivery overwrote: %q", str(m.Text))
	}
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Errorf("redelivery counted again: %d", got)
	}
}

func TestRepeatedLiveMessageKeepsMediaState(t *testing.T) {
	h := newHarness(t, 7)
	audio := &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg"), Seconds: proto.Uint32(3)}}
	h.live(t, msgEvent("a1", ana, ana, time.Now(), audio))
	h.store.mu.Lock()
	h.store.messages["a1"].MediaState = domain.MediaReady
	h.store.mu.Unlock()
	h.live(t, msgEvent("a1", ana, ana, time.Now(), audio))
	if m, _ := h.store.GetMessage("a1"); m.MediaState != domain.MediaReady {
		t.Errorf("media state %s, want ready", m.MediaState)
	}
}

func TestStoreFailureKeepsMessageUnacked(t *testing.T) {
	h := newHarness(t, 7)
	h.store.failInsert = errors.New("disk full")
	if h.client.emit(textEvent("f1", ana, ana, "oi", time.Now())) {
		t.Error("a failed insert must report failure so whatsmeow does not ack")
	}
	h.store.failInsert = nil
	if !h.live(t, textEvent("f1", ana, ana, "oi", time.Now())) {
		t.Error("the redelivery after the failure must insert")
	}
}

func TestHistoryStoreFailureReportsFailure(t *testing.T) {
	h := newHarness(t, 7)
	now := time.Now()
	h.store.failInsert = errors.New("disk full")
	if h.client.emit(historyEvent(conversation(ana, "", now, historyMsg("hf", ana, "oi", now, false)))) {
		t.Error("a history that failed to store must report failure")
	}
	h.store.failInsert = nil
	if !h.client.emit(historyEvent(conversation(ana, "", now, historyMsg("hf", ana, "oi", now, false)))) {
		t.Error("a stored history reports success")
	}
	if m, _ := h.store.GetMessage("hf"); m == nil {
		t.Error("history message must be stored")
	}
}

func TestKeyDistributionOnlyNodeDoesNotShadowContent(t *testing.T) {
	h := newHarness(t, 7)
	skdm := &waE2E.Message{SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{GroupID: proto.String(grupo)}}
	if h.live(t, msgEvent("g1", grupo, ana, time.Now(), skdm)) {
		t.Fatal("key distribution alone is not a message")
	}
	if !h.live(t, textEvent("g1", grupo, ana, "conteúdo", time.Now())) {
		t.Fatal("the content node must be stored")
	}
	m, _ := h.store.GetMessage("g1")
	if m.Type != domain.TypeText || str(m.Text) != "conteúdo" {
		t.Errorf("stored %s %q", m.Type, str(m.Text))
	}
}

func TestMessageFields(t *testing.T) {
	h := newHarness(t, 7)
	ts := time.Unix(1_800_000_000, 0)
	reply := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text:        proto.String("concordo"),
		ContextInfo: &waE2E.ContextInfo{QuotedMessage: &waE2E.Message{Conversation: proto.String("vamos?")}},
	}}
	h.live(t, msgEvent("r1", grupo, "5551977776666:3@s.whatsapp.net", ts, reply))
	m, _ := h.store.GetMessage("r1")
	if m.ChatJID != grupo || str(m.SenderJID) != "5551977776666@s.whatsapp.net" || m.TS != ts.UnixMilli() {
		t.Errorf("unexpected %+v", m)
	}
	if str(m.QuotedText) != "vamos?" || str(m.SenderName) != "Ana" || m.FromMe {
		t.Errorf("unexpected %+v", m)
	}
	viewOnce := &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("só uma vez")}}}}
	h.live(t, msgEvent("v1", ana, ana, ts, viewOnce))
	v, _ := h.store.GetMessage("v1")
	if !v.ViewOnce || v.Type != domain.TypeImage || !v.HasMedia || v.MediaState != domain.MediaPending || str(v.Caption) != "só uma vez" {
		t.Errorf("unexpected %+v", v)
	}
	raw, _ := h.store.GetRawJSON("v1")
	wm, err := rawmsg.Decode(raw)
	if err != nil || wm.GetMessage().GetViewOnceMessageV2() == nil {
		t.Error("raw_json keeps the view-once wrapper")
	}
	own := textEvent("me1", ana, "", "minha", ts)
	h.live(t, own)
	mine, _ := h.store.GetMessage("me1")
	if !mine.FromMe || mine.SenderJID != nil {
		t.Errorf("own message %+v", mine)
	}
	if got := h.store.chat(ana).UnreadCount; got != 1 {
		t.Errorf("own message must not add unread: %d", got)
	}
}

func TestLIDSenderMirrorsPhone(t *testing.T) {
	h := newHarness(t, 7)
	lid := "100000000000123@lid"
	evt := textEvent("l1", lid, lid, "oi", time.Now())
	evt.Info.SenderAlt = jid(ana)
	h.live(t, evt)
	if c := h.store.contact(lid); c == nil || str(c.PhoneJID) != ana {
		t.Errorf("phone from SenderAlt not mirrored: %+v", c)
	}

	other := "100000000000456@lid"
	h.client.lids[jid(other)] = jid("5551911112222@s.whatsapp.net")
	h.live(t, textEvent("l2", grupo, other, "no grupo", time.Now()))
	if c := h.store.contact(other); c == nil || str(c.PhoneJID) != "5551911112222@s.whatsapp.net" {
		t.Errorf("phone from the whatsmeow LID store not mirrored: %+v", c)
	}
}

func TestRetryFallbackOnlyOwnMessagesInSameChat(t *testing.T) {
	h := newHarness(t, 7)
	h.live(t, textEvent("recebida", ana, ana, "oi", time.Now()))
	h.live(t, textEvent("propria", ana, "", "tchau", time.Now()))
	if h.c.getMessageForRetry(jid(ana), jid(ana), "recebida") != nil {
		t.Error("a forged retry must not make the account resend a received message")
	}
	if got := h.c.getMessageForRetry(jid(ana), jid(ana), "propria"); got.GetConversation() != "tchau" {
		t.Errorf("own message content: %v", got)
	}
	if h.c.getMessageForRetry(jid(ana), jid(grupo), "propria") != nil {
		t.Error("another chat must not get the content")
	}
	lid := jid("100000000000789@lid")
	h.client.lids[lid] = jid(ana)
	if got := h.c.getMessageForRetry(lid, lid, "propria"); got.GetConversation() != "tchau" {
		t.Error("the chat may arrive as the LID of the stored phone chat")
	}
	if h.c.getMessageForRetry(jid(ana), jid(ana), "nao-existe") != nil {
		t.Error("unknown id")
	}
}

func TestCloseStopsReconnect(t *testing.T) {
	h := newHarness(t, 7)
	h.c.Close()
	h.c.scheduleReconnect()
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	if h.c.reconnectTimer != nil {
		t.Error("no reconnection after Close")
	}
}

func TestDeviceSyncIsNotAMessage(t *testing.T) {
	h := newHarness(t, 7)
	self := "100000000000001@lid"
	sync := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:                    waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION.Enum(),
		HistorySyncNotification: &waE2E.HistorySyncNotification{SyncType: waE2E.HistorySyncType_RECENT.Enum(), ChunkOrder: proto.Uint32(1)},
	}}
	if h.live(t, msgEvent("sync-1", self, "", time.Unix(1_800_000_000, 0), sync)) {
		t.Error("history sync notification stored")
	}
	if len(h.store.chats) != 0 {
		t.Error("the chat with myself must not appear")
	}
	if !h.live(t, textEvent("txt-1", ana, ana, "oi", time.Now())) {
		t.Error("a normal message still enters")
	}
}

func TestStatusBroadcastAndNewsletterStayOut(t *testing.T) {
	h := newHarness(t, 7)
	text := func() *waE2E.Message { return &waE2E.Message{Conversation: proto.String("oi")} }
	cases := map[string]*events.Message{
		"st":     msgEvent("st", "status@broadcast", ana, time.Now(), text()),
		"lista":  msgEvent("lista", "1668693821@broadcast", ana, time.Now(), text()),
		"canal":  msgEvent("canal", "120363000000000001@newsletter", ana, time.Now(), text()),
		"st-grp": msgEvent("st-grp", grupo, ana, time.Now(), &waE2E.Message{GroupStatusMessageV2: &waE2E.FutureProofMessage{Message: text()}}),
	}
	stanza := msgEvent("st-stanza", grupo, ana, time.Now(), text())
	stanza.Info.StanzaTag = "status"
	cases["st-stanza"] = stanza
	for id, evt := range cases {
		if h.live(t, evt) {
			t.Errorf("%s must stay out", id)
		}
	}
	if !h.live(t, textEvent("no-grupo", grupo, ana, "oi", time.Now())) {
		t.Error("a normal group message still enters")
	}
	if len(h.store.chats) != 1 {
		t.Errorf("chats %d, want 1", len(h.store.chats))
	}
}

func TestAlbumHeaderAndCopiesStayOut(t *testing.T) {
	h := newHarness(t, 7)
	child := func(a waE2E.MessageAssociation_AssociationType, inner *waE2E.Message) *waE2E.Message {
		return &waE2E.Message{
			MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{
				AssociationType:  a.Enum(),
				ParentMessageKey: &waCommon.MessageKey{RemoteJID: proto.String(ana), ID: proto.String("foto")},
			}},
			AssociatedChildMessage: &waE2E.FutureProofMessage{Message: inner},
		}
	}
	image := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")}}
	video := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Mimetype: proto.String("video/mp4")}}
	skip := map[string]*waE2E.Message{
		"album":     {AlbumMessage: &waE2E.AlbumMessage{ExpectedImageCount: proto.Uint32(3)}},
		"hd":        child(waE2E.MessageAssociation_HD_IMAGE_DUAL_UPLOAD, image),
		"hd-video":  child(waE2E.MessageAssociation_HD_VIDEO_DUAL_UPLOAD, video),
		"movimento": child(waE2E.MessageAssociation_MOTION_PHOTO, video),
	}
	for id, m := range skip {
		if h.live(t, msgEvent(id, ana, ana, time.Now(), m)) {
			t.Errorf("%s must not be stored", id)
		}
	}
	albumPhoto := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg")},
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{
			AssociationType: waE2E.MessageAssociation_MEDIA_ALBUM.Enum(), ParentMessageKey: &waCommon.MessageKey{ID: proto.String("album")},
		}},
	}
	if !h.live(t, msgEvent("foto", ana, ana, time.Now(), albumPhoto)) {
		t.Error("album photo is content")
	}
	if m, _ := h.store.GetMessage("foto"); m.Type != domain.TypeImage {
		t.Errorf("album photo type %s", m.Type)
	}
	sticker := child(waE2E.MessageAssociation_STICKER_ANNOTATION, &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}})
	if !h.live(t, msgEvent("figurinha", ana, ana, time.Now(), sticker)) {
		t.Error("association outside the list still enters")
	}
	if got := h.store.chat(ana).UnreadCount; got != 2 {
		t.Errorf("unread %d, want 2 (photo and unknown association)", got)
	}
}

func TestDeviceSentWrapperIsRemovedFromRaw(t *testing.T) {
	h := newHarness(t, 7)
	raw := &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{
		DestinationJID: proto.String(ana),
		Message:        &waE2E.Message{Conversation: proto.String("do celular")},
	}}
	h.live(t, msgEvent("ds1", ana, "", time.Now(), raw))
	stored, _ := h.store.GetRawJSON("ds1")
	wm, err := rawmsg.Decode(stored)
	if err != nil || wm.GetMessage().GetConversation() != "do celular" || wm.GetMessage().GetDeviceSentMessage() != nil {
		t.Errorf("raw_json %s", stored)
	}
	if wm.GetKey().GetFromMe() != true || wm.GetKey().GetRemoteJID() != ana {
		t.Errorf("key %v", wm.GetKey())
	}
	_ = types.EmptyJID
}
