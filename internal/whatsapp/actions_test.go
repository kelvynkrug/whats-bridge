package whatsapp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/rawmsg"
)

func TestMarkOfflineSendsUnavailable(t *testing.T) {
	h := newHarness(t, 7)
	h.c.MarkOffline(context.Background())
	if got := h.client.Calls(); !slices.Equal(got, []string{"unavailable"}) {
		t.Errorf("calls %v", got)
	}
	h.client.reset()
	h.client.presenceErr = whatsmeow.ErrNoPushName
	h.c.MarkOffline(context.Background())
	if got := h.client.Calls(); !slices.Equal(got, []string{"unavailable"}) {
		t.Errorf("a missing push name is only a warning: %v", got)
	}
}

func TestActionsEndWithUnavailable(t *testing.T) {
	h := newHarness(t, 7)
	ctx := context.Background()
	h.live(t, textEvent("m1", ana, ana, "oi", time.Now()))
	h.live(t, textEvent("meu", ana, "", "tchau", time.Now()))

	h.client.reset()
	if err := h.c.React(ctx, ana, "m1", "👍"); err != nil {
		t.Fatal(err)
	}
	if got := h.client.Calls(); !slices.Equal(got, []string{"message react", "unavailable"}) {
		t.Errorf("react %v", got)
	}

	h.client.reset()
	if err := h.c.MarkRead(ctx, ana); err != nil {
		t.Fatal(err)
	}
	got := h.client.Calls()
	if len(got) != 2 || !strings.HasPrefix(got[0], "read m1 ") || got[1] != "unavailable" {
		t.Errorf("mark read %v", got)
	}
	if h.store.chat(ana).UnreadCount != 0 {
		t.Error("mark read must zero the unread counter")
	}

	h.client.reset()
	if err := h.c.EditMessage(ctx, ana, "meu", "tchau!"); err != nil {
		t.Fatal(err)
	}
	if got := h.client.Calls(); !slices.Equal(got, []string{"message edit", "unavailable"}) {
		t.Errorf("edit %v", got)
	}
	if m, _ := h.store.GetMessage("meu"); str(m.Text) != "tchau!" || m.EditedAt == nil {
		t.Errorf("own edit not recorded: %+v", m)
	}

	h.client.reset()
	if err := h.c.DeleteMessage(ctx, ana, "meu"); err != nil {
		t.Fatal(err)
	}
	if got := h.client.Calls(); !slices.Equal(got, []string{"message delete", "unavailable"}) {
		t.Errorf("delete %v", got)
	}
	if m, _ := h.store.GetMessage("meu"); m.DeletedAt == nil {
		t.Error("own delete not recorded")
	}
}

func TestReactionKeyComesFromStoredRaw(t *testing.T) {
	h := newHarness(t, 7)
	h.live(t, textEvent("g1", grupo, "5551977776666:7@s.whatsapp.net", "oi", time.Now()))
	h.client.reset()
	if err := h.c.React(context.Background(), grupo, "g1", "❤️"); err != nil {
		t.Fatal(err)
	}
	key := h.client.sent[0].GetReactionMessage().GetKey()
	if key.GetParticipant() != "5551977776666@s.whatsapp.net" || key.GetFromMe() || key.GetID() != "g1" || key.GetRemoteJID() != grupo {
		t.Errorf("reaction key %v", key)
	}
	h.client.reset()
	if err := h.c.MarkRead(context.Background(), grupo); err != nil {
		t.Fatal(err)
	}
	if got := h.client.Calls()[0]; got != "read g1 "+grupo+" 5551977776666@s.whatsapp.net" {
		t.Errorf("group read receipt needs the sender: %s", got)
	}
}

func TestMarkReadSkipsOwnMessages(t *testing.T) {
	h := newHarness(t, 7)
	h.live(t, textEvent("so-meu", ana, "", "minha", time.Now()))
	if err := h.c.MarkRead(context.Background(), ana); err != nil {
		t.Fatal(err)
	}
	if got := h.client.Calls(); len(got) != 0 {
		t.Errorf("nothing to read, calls %v", got)
	}
}

func TestActionsWithoutClient(t *testing.T) {
	c := New(Deps{Store: newFakeStore()})
	defer c.Close()
	if _, err := c.SendText(context.Background(), ana, "oi", nil, nil); !errors.Is(err, ErrNotConnected) {
		t.Errorf("err %v", err)
	}
	if err := c.React(context.Background(), ana, "x", "👍"); !errors.Is(err, ErrNotConnected) {
		t.Errorf("err %v", err)
	}
	c.MarkOffline(context.Background())
}

func TestSendTextRecordsOutgoingWithQuoteAndMentions(t *testing.T) {
	h := newHarness(t, 7)
	h.client.emit(&connectedEvent)
	h.live(t, textEvent("q1", grupo, bia, "quem vem?", time.Now()))
	quoted, err := h.c.BuildQuoted("q1")
	if err != nil || quoted == nil {
		t.Fatalf("quote %v %v", quoted, err)
	}
	h.client.reset()
	id, err := h.c.SendText(context.Background(), grupo, "eu @5551977776666", quoted, []string{bia})
	if err != nil || id != "novo" {
		t.Fatalf("send %s %v", id, err)
	}
	ci := h.client.sent[0].GetExtendedTextMessage().GetContextInfo()
	if ci.GetStanzaID() != "q1" || ci.GetParticipant() != bia || ci.GetQuotedMessage().GetConversation() != "quem vem?" || ci.GetRemoteJID() != "" {
		t.Errorf("context %v", ci)
	}
	if !slices.Equal(ci.GetMentionedJID(), []string{bia}) {
		t.Errorf("mentions %v", ci.GetMentionedJID())
	}
	m, _ := h.store.GetMessage("novo")
	if m == nil || !m.FromMe || str(m.Text) != "eu @5551977776666" || m.Type != domain.TypeText || str(m.SenderJID) != "5551900000000@s.whatsapp.net" {
		t.Fatalf("outgoing not recorded: %+v", m)
	}
	if c := h.store.contact(grupo); c == nil || c.LastOutboundAt == nil {
		t.Error("last outbound not recorded")
	}
	raw, _ := h.store.GetRawJSON("novo")
	if wm, err := rawmsg.Decode(raw); err != nil || !wm.GetKey().GetFromMe() {
		t.Errorf("outgoing raw %s", raw)
	}

	h.client.reset()
	if _, err := h.c.SendText(context.Background(), ana, "simples", nil, nil); err != nil {
		t.Fatal(err)
	}
	if h.client.sent[0].GetConversation() != "simples" {
		t.Errorf("plain text goes as conversation: %v", h.client.sent[0])
	}
}

func TestSendMessageClassifiesMedia(t *testing.T) {
	h := newHarness(t, 7)
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("veja"), Mimetype: proto.String("image/jpeg")}}
	id, err := h.c.SendMessage(context.Background(), ana, msg)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := h.store.GetMessage(id)
	if m.Type != domain.TypeImage || str(m.Caption) != "veja" || str(m.Text) != "veja" || !m.HasMedia || m.MediaState != domain.MediaPending {
		t.Errorf("media outgoing %+v", m)
	}
	if _, err := h.c.Upload(context.Background(), []byte("x"), whatsmeow.MediaImage); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadUnwrapsViewOnce(t *testing.T) {
	h := newHarness(t, 7)
	img := &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"), DirectPath: proto.String("/x"), MediaKey: []byte{1, 2, 3}}
	h.live(t, msgEvent("vo", ana, ana, time.Now(), &waE2E.Message{ViewOnceMessageV2: &waE2E.FutureProofMessage{Message: &waE2E.Message{ImageMessage: img}}}))
	data, mime, err := h.c.Download(context.Background(), "vo")
	if err != nil || string(data) != "bytes" || mime != "image/jpeg" {
		t.Fatalf("download %q %s %v", data, mime, err)
	}
	got, ok := h.client.downloaded.(*waE2E.ImageMessage)
	if !ok || got.GetDirectPath() != "/x" || len(got.GetMediaKey()) != 3 {
		t.Errorf("downloaded %v", h.client.downloaded)
	}
	if dl := h.client.downloadDL; dl.IsZero() || time.Until(dl) > mediaDownloadTimeout {
		t.Errorf("download must be bounded by %s, deadline %v", mediaDownloadTimeout, dl)
	}
	if vo, err := h.c.IsViewOnce("vo"); err != nil || !vo {
		t.Errorf("view once %v %v", vo, err)
	}
	h.live(t, textEvent("txt", ana, ana, "oi", time.Now()))
	if _, _, err := h.c.Download(context.Background(), "txt"); !errors.Is(err, ErrNoMedia) {
		t.Errorf("text has no media: %v", err)
	}
	if _, _, err := h.c.Download(context.Background(), "nada"); !errors.Is(err, ErrRawUnavailable) {
		t.Errorf("unknown id: %v", err)
	}
}

func TestGroupParticipantsCache(t *testing.T) {
	h := newHarness(t, 7)
	ctx := context.Background()
	lid := types.NewJID("100000000000321", types.HiddenUserServer)
	h.client.groupInfo = &types.GroupInfo{
		JID:       jid(grupo),
		GroupName: types.GroupName{Name: " Padel "},
		Participants: []types.GroupParticipant{
			{JID: jid(bia), IsAdmin: true},
			{JID: lid, PhoneNumber: jid(caio)},
		},
	}
	list, err := h.c.GetGroupParticipants(ctx, grupo, false, 0)
	if err != nil || len(list) != 2 {
		t.Fatalf("list %v %v", list, err)
	}
	if !list[0].IsAdmin || str(list[0].PhoneJID) != bia || list[1].JID != lid.String() || str(list[1].PhoneJID) != caio {
		t.Errorf("participants %+v", list)
	}
	if str(h.store.chat(grupo).Name) != "Padel" {
		t.Error("group named from metadata")
	}
	h.client.reset()
	if _, err := h.c.GetGroupParticipants(ctx, grupo, false, 0); err != nil {
		t.Fatal(err)
	}
	if len(h.client.Calls()) != 0 {
		t.Error("fresh cache must not query WhatsApp")
	}
	h.client.groupErr = errors.New("rate limited")
	list, err = h.c.GetGroupParticipants(ctx, grupo, true, 0)
	if err != nil || len(list) != 2 || !slices.Equal(h.client.Calls(), []string{"groupinfo"}) {
		t.Errorf("refresh failure falls back to cache: %v %v %v", list, err, h.client.Calls())
	}
	if list, _ := h.c.GetGroupParticipants(ctx, ana, false, 0); list == nil || len(list) != 0 {
		t.Error("non-group JID gives an empty, non-nil list")
	}
}

func TestSyncGroupsOnConnected(t *testing.T) {
	h := newHarness(t, 7)
	h.client.groups = []*types.GroupInfo{{JID: jid(grupo), GroupName: types.GroupName{Name: "Família"}, Participants: []types.GroupParticipant{{JID: jid(bia)}}}}
	h.client.emit(&connectedEvent)
	deadline := time.Now().Add(2 * time.Second)
	for str(h.store.chat(grupo).Name) != "Família" {
		if time.Now().After(deadline) {
			t.Fatal("groups not synced after Connected")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if list, _ := h.store.ListGroupParticipants(grupo); len(list) != 1 {
		t.Errorf("members %v", list)
	}
}

func TestNewChatQuota(t *testing.T) {
	h := newHarness(t, 7)
	future := time.Now().Add(24 * time.Hour).Unix()
	h.client.mex[MessageCappingQueryID] = json.RawMessage(`{"xwa2_message_capping_info":{"total_quota":"50","used_quota":12,"capping_status":"NONE","cycle_end_timestamp":"` + itoa(future) + `"}}`)
	q, err := h.c.NewChatQuota(context.Background())
	if err != nil || q == nil {
		t.Fatalf("quota %v %v", q, err)
	}
	if *q.Total != 50 || *q.Used != 12 || *q.Status != "NONE" || *q.CycleEndsAt != future*1000 {
		t.Errorf("quota %+v", q)
	}
	if last, ok := h.c.LastNewChatQuota(); !ok || last == nil || *last.Used != 12 {
		t.Error("last quota must be known")
	}
	h.client.mex[MessageCappingQueryID] = json.RawMessage(`{"xwa2_message_capping_info":{"total_quota":50,"used_quota":50,"cycle_end_timestamp":1000}}`)
	if q, err := h.c.NewChatQuota(context.Background()); err != nil || q != nil {
		t.Errorf("ended cycle gives nil: %v %v", q, err)
	}
	h.client.mexErr = errors.New("argo decoding is currently broken")
	if _, err := h.c.NewChatQuota(context.Background()); err == nil {
		t.Error("query failure must be returned")
	}
	if _, ok := h.c.LastNewChatQuota(); ok {
		t.Error("a failed query makes the quota unknown")
	}
}

func TestToNewChatQuota(t *testing.T) {
	q := ToNewChatQuota(map[string]any{"total_quota": " ", "used_quota": "x", "cycle_end_timestamp": float64(1_900_000_000_000)}, 7)
	if q.Total != nil || q.Used != nil || q.Status != nil || *q.CycleEndsAt != 1_900_000_000_000 || q.ReceivedAt != 7 {
		t.Errorf("quota %+v", q)
	}
}

func TestReachoutTimelock(t *testing.T) {
	h := newHarness(t, 7)
	if blocked, _ := h.c.ReachoutBlocked(); blocked {
		t.Error("not blocked by default")
	}
	h.client.mex[ReachoutTimelockQueryID] = json.RawMessage(`{"xwa2_fetch_account_reachout_timelock":{"is_active":true,"time_enforcement_ends":"` + itoa(time.Now().Add(time.Hour).Unix()) + `"}}`)
	h.c.refreshReachout(h.client)
	if blocked, until := h.c.ReachoutBlocked(); !blocked || until == nil {
		t.Error("active timelock blocks")
	}
	h.client.emit(&reachoutEnded)
	if blocked, _ := h.c.ReachoutBlocked(); blocked {
		t.Error("notification lifts the block")
	}
}
