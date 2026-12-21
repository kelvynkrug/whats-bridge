package whatsapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/gcmutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
)

func receiptEvent(chat string, typ types.ReceiptType, fromMe bool) *events.Receipt {
	c := jid(chat)
	return &events.Receipt{
		MessageSource: types.MessageSource{Chat: c, Sender: jid(ana), IsFromMe: fromMe, IsGroup: c.Server == types.GroupServer},
		MessageIDs:    []string{"m1"}, Timestamp: time.UnixMilli(5000), Type: typ,
	}
}

func TestReceiptsOfDirectChats(t *testing.T) {
	h := newHarness(t, 7)
	h.client.emit(receiptEvent(ana, types.ReceiptTypeDelivered, false))
	h.client.emit(receiptEvent(ana, types.ReceiptTypeRead, false))
	h.client.emit(receiptEvent(ana, types.ReceiptTypePlayed, false))
	h.client.emit(receiptEvent(ana, types.ReceiptTypeRead, true))
	h.client.emit(receiptEvent(ana, types.ReceiptTypeRetry, false))
	h.client.emit(receiptEvent(grupo, types.ReceiptTypeRead, false))
	got := h.store.receipts
	if len(got) != 3 || got[0].read || !got[1].read || !got[2].read || got[0].at != 5000 || got[0].ids[0] != "m1" {
		t.Fatalf("receipts %+v", got)
	}
}

func timerSetting(seconds uint32) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_EPHEMERAL_SETTING.Enum(), EphemeralExpiration: &seconds}}
}

func TestOutgoingMessagesFollowTheChatTimer(t *testing.T) {
	h := newHarness(t, 7)
	ctx := context.Background()
	now := time.Now()
	send := func() (text, image *waE2E.ContextInfo) {
		t.Helper()
		h.client.reset()
		if _, err := h.c.SendText(ctx, ana, "oi", nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := h.c.SendMessage(ctx, ana, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}); err != nil {
			t.Fatal(err)
		}
		return h.client.sent[0].GetExtendedTextMessage().GetContextInfo(), h.client.sent[1].GetImageMessage().GetContextInfo()
	}

	if text, image := send(); text.GetExpiration() != 0 || image.GetExpiration() != 0 {
		t.Fatal("a chat without a timer must send plain messages")
	}

	h.live(t, msgEvent("t1", ana, ana, now, &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("oi"), ContextInfo: &waE2E.ContextInfo{Expiration: proto.Uint32(86400)}}}))
	if text, image := send(); text.GetExpiration() != 86400 || image.GetExpiration() != 86400 {
		t.Fatalf("text %v image %v, want the timer", text, image)
	}
	if got := h.client.sent[0].GetExtendedTextMessage().GetText(); got != "oi" {
		t.Errorf("text %q", got)
	}

	h.live(t, textEvent("t2", ana, ana, "sem timer", now.Add(time.Second)))
	if text, _ := send(); text.GetExpiration() != 86400 {
		t.Error("a message without a timer says nothing about the setting")
	}

	h.client.emit(msgEvent("t3", ana, ana, now.Add(2*time.Second), timerSetting(0)))
	if text, _ := send(); text.GetExpiration() != 0 {
		t.Error("turning the timer off must stop it")
	}
}

// The date of the setting comes from the sender. One in the future must not make every
// later change look old.
func TestTimerDateInTheFutureDoesNotFreezeIt(t *testing.T) {
	h := newHarness(t, 7)
	past := time.Now().Add(-time.Hour)
	on := timerSetting(86400)
	on.ProtocolMessage.EphemeralSettingTimestamp = proto.Int64(past.UnixMilli())
	h.client.emit(msgEvent("on", ana, ana, past, on))
	if got := h.store.timers[ana].seconds; got != 86400 {
		t.Fatalf("timer %d", got)
	}
	h.client.emit(msgEvent("off", ana, ana, past.Add(time.Minute), timerSetting(0)))
	if got := h.store.timers[ana].seconds; got != 0 {
		t.Errorf("timer %d, want off", got)
	}
}

func TestTimersFromHistory(t *testing.T) {
	now := time.Now()
	conv := func(id string, seconds uint32) *waHistorySync.Conversation {
		c := conversation(id, "", now)
		c.EphemeralExpiration, c.EphemeralSettingTimestamp = &seconds, proto.Int64(now.Add(-day).Unix())
		return c
	}
	for _, days := range []int{0, 7} {
		h := newHarness(t, days)
		h.client.emit(historyEvent(conv(ana, 86400)))
		if got := h.store.timers[ana].seconds; got != 86400 {
			t.Errorf("history days %d: timer %d", days, got)
		}
		// The history came before WhatsApp told the LID of the person.
		h.client.lids[jid("555@lid")] = jid(ana)
		if _, err := h.c.SendText(context.Background(), ana, "oi", nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := h.client.sent[0].GetExtendedTextMessage().GetContextInfo().GetExpiration(); got != 86400 {
			t.Errorf("history days %d: sent with %d", days, got)
		}
	}
}

func TestGroupTimerFromGroupEvents(t *testing.T) {
	joined := newHarness(t, 7)
	joined.client.emit(&events.JoinedGroup{GroupInfo: types.GroupInfo{JID: jid(grupo),
		GroupEphemeral: types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 86400}}})
	if got := joined.store.timers[grupo].seconds; got != 86400 {
		t.Errorf("joined with timer %d", got)
	}

	h := newHarness(t, 7)
	h.client.emit(&events.GroupInfo{JID: jid(grupo), Timestamp: time.Now(),
		Ephemeral: &types.GroupEphemeral{IsEphemeral: true, DisappearingTimer: 604800}})
	if got := h.store.timers[grupo].seconds; got != 604800 {
		t.Errorf("timer %d", got)
	}
}

func retryAnswer(t *testing.T, id string, mediaKey []byte, n *waMmsRetry.MediaRetryNotification) *events.MediaRetry {
	t.Helper()
	plain, err := proto.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, 12)
	key := hkdfutil.SHA256(mediaKey, nil, []byte("WhatsApp Media Retry Notification"), 32)
	enc, err := gcmutil.Encrypt(key, iv, plain, []byte(id))
	if err != nil {
		t.Fatal(err)
	}
	return &events.MediaRetry{MessageID: id, IV: iv, Ciphertext: enc}
}

func TestExpiredMediaIsAskedFromThePhone(t *testing.T) {
	image := func() *waE2E.Message {
		return &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Mimetype: proto.String("image/jpeg"),
			DirectPath: proto.String("/old"), MediaKey: []byte{1, 2, 3}}}
	}
	setup := func(t *testing.T) *harness {
		h := newHarness(t, 7)
		h.c.mediaRetryTimeout = 50 * time.Millisecond
		h.live(t, msgEvent("img", ana, ana, time.Now(), image()))
		h.client.expiredPath = "/old"
		return h
	}

	t.Run("uploaded again", func(t *testing.T) {
		h := setup(t)
		h.client.onRetry = func(info *types.MessageInfo, key []byte) {
			if info.Chat.String() != ana || info.IsFromMe {
				t.Errorf("info %+v", info)
			}
			h.client.emit(retryAnswer(t, info.ID, key, &waMmsRetry.MediaRetryNotification{
				Result: waMmsRetry.MediaRetryNotification_SUCCESS.Enum(), DirectPath: proto.String("/new")}))
		}
		data, _, err := h.c.Download(context.Background(), "img")
		if err != nil || string(data) != "bytes" || h.client.downloaded.GetDirectPath() != "/new" {
			t.Fatalf("download %q %v from %s", data, err, h.client.downloaded.GetDirectPath())
		}
	})

	t.Run("gone from the phone", func(t *testing.T) {
		h := setup(t)
		h.client.onRetry = func(info *types.MessageInfo, key []byte) {
			h.client.emit(retryAnswer(t, info.ID, key, &waMmsRetry.MediaRetryNotification{
				Result: waMmsRetry.MediaRetryNotification_NOT_FOUND.Enum()}))
		}
		if _, _, err := h.c.Download(context.Background(), "img"); !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
			t.Errorf("err %v, want the expired error", err)
		}
	})

	t.Run("phone does not answer", func(t *testing.T) {
		h := setup(t)
		if _, _, err := h.c.Download(context.Background(), "img"); !errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410) {
			t.Errorf("err %v, want the expired error", err)
		}
		if len(h.c.mediaRetries) != 0 {
			t.Error("the wait must be forgotten")
		}
	})
}

// onDemand is the phone's answer to the request with the given id.
func onDemand(request string, convs ...*waHistorySync.Conversation) *events.HistorySync {
	evt := historyEvent(convs...)
	evt.Notification = &waE2E.HistorySyncNotification{PeerDataRequestSessionID: &request}
	evt.Data.SyncType = waHistorySync.HistorySync_ON_DEMAND.Enum()
	return evt
}

func TestFetchHistory(t *testing.T) {
	now := time.Now()
	// 0 days: a request made on purpose does not depend on the import window.
	setup := func(t *testing.T) *harness {
		h := newHarness(t, 0)
		h.c.historyTimeout = 50 * time.Millisecond
		h.live(t, textEvent("m2", ana, ana, "mais nova", now))
		h.live(t, textEvent("m1", ana, ana, "mais antiga", now.Add(-day)))
		h.client.reset()
		return h
	}

	t.Run("imports what the phone sends", func(t *testing.T) {
		h := setup(t)
		unread, notified := h.store.chat(ana).UnreadCount, len(h.receivedIDs())
		h.client.onHistory = func(*types.MessageInfo, int) {
			h.client.emit(onDemand("request", conversation(ana, "", now, historyMsg("h1", ana, "de um ano atrás", now.Add(-365*day), false))))
		}
		res, err := h.c.FetchHistory(context.Background(), ana, 20)
		if err != nil || !res.Complete || res.Imported != 1 || res.OldestAt == nil {
			t.Fatalf("res %+v err %v", res, err)
		}
		if calls := h.client.Calls(); calls[0] != "history m1 "+ana+" 20" {
			t.Errorf("must start from the oldest message: %v", calls)
		}
		if h.store.chat(ana).UnreadCount != unread || len(h.receivedIDs()) != notified {
			t.Error("history must not add unread nor notify")
		}
	})

	t.Run("nothing older", func(t *testing.T) {
		h := setup(t)
		h.client.onHistory = func(*types.MessageInfo, int) { h.client.emit(onDemand("request")) }
		if res, err := h.c.FetchHistory(context.Background(), ana, 50); err != nil || !res.Complete || res.Imported != 0 {
			t.Errorf("res %+v err %v", res, err)
		}
	})

	t.Run("an answer without the id counts for its chat", func(t *testing.T) {
		h := setup(t)
		h.client.onHistory = func(*types.MessageInfo, int) {
			h.client.emit(onDemand("", conversation(ana, "", now, historyMsg("h1", ana, "oi", now.Add(-2*day), false))))
		}
		if res, err := h.c.FetchHistory(context.Background(), ana, 50); err != nil || !res.Complete || res.Imported != 1 {
			t.Errorf("res %+v err %v", res, err)
		}
	})

	t.Run("late answers to other requests", func(t *testing.T) {
		h := setup(t)
		h.client.onHistory = func(*types.MessageInfo, int) {
			h.client.emit(onDemand("earlier"))
			h.client.emit(onDemand("earlier", conversation(bia, "", now, historyMsg("b1", bia, "oi", now.Add(-day), false))))
		}
		if res, err := h.c.FetchHistory(context.Background(), ana, 50); err != nil || res.Complete {
			t.Errorf("res %+v err %v", res, err)
		}
		if h.c.historyWait != nil {
			t.Error("the wait must be forgotten")
		}
	})

	t.Run("one at a time, and only from a known chat", func(t *testing.T) {
		h := setup(t)
		var e *apperr.Error
		if _, err := h.c.FetchHistory(context.Background(), bia, 50); !errors.As(err, &e) || e.Code != "HISTORY_NO_MESSAGES" {
			t.Errorf("empty chat: %v", err)
		}
		h.client.onHistory = func(*types.MessageInfo, int) {
			var busy *apperr.Error
			if _, err := h.c.FetchHistory(context.Background(), ana, 50); !errors.As(err, &busy) || busy.Code != "HISTORY_BUSY" {
				t.Errorf("second request: %v", err)
			}
		}
		_, _ = h.c.FetchHistory(context.Background(), ana, 50)
	})
}

func TestLookupPhone(t *testing.T) {
	h := newHarness(t, 7)
	ctx := context.Background()
	h.client.onWhats = []types.IsOnWhatsAppResponse{{IsIn: true, JID: jid("123@lid"), PhoneNumber: jid(ana)}}
	got, err := h.c.LookupPhone(ctx, bia)
	if err != nil || !got.Registered || got.JID != ana {
		t.Errorf("got %+v %v", got, err)
	}
	h.client.onWhats = []types.IsOnWhatsAppResponse{{IsIn: false, JID: jid(bia)}}
	if got, err = h.c.LookupPhone(ctx, bia); err != nil || got.Registered {
		t.Errorf("got %+v %v", got, err)
	}
	h.client.onWhats = nil
	if _, err = h.c.LookupPhone(ctx, bia); err == nil {
		t.Error("no answer is not an answer")
	}
}
