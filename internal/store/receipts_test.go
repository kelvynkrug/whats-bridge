package store

import "testing"

func TestReceipts(t *testing.T) {
	s := openTest(t)
	const chat = "1@lid"
	ok(t, s.SaveReceipt([]string{"mine"}, true, 200))
	ok(t, s.SaveReceipt([]string{"mine", "theirs"}, false, 100))
	ok(t, s.SaveReceipt([]string{"mine"}, true, 300))

	mine := textMsg("mine", chat, nil, "oi", 50)
	mine.FromMe = true
	sender := chat
	ok(t, s.UpsertMessage(mine, ""))
	ok(t, s.UpsertMessage(textMsg("theirs", chat, &sender, "olá", 60), ""))

	list := must(s.ListMessages(chat, 10, nil))
	m := byID(list, "mine")
	if m.DeliveredAt == nil || *m.DeliveredAt != 100 || m.ReadAt == nil || *m.ReadAt != 200 {
		t.Errorf("delivered %v read %v, want the first of each", m.DeliveredAt, m.ReadAt)
	}
	if o := byID(list, "theirs"); o.DeliveredAt != nil || o.ReadAt != nil {
		t.Error("only the account's own messages have receipts")
	}

	if _, _, err := s.DeleteMessagesBefore(1000); err != nil {
		t.Fatal(err)
	}
	var n int
	ok(t, s.r.QueryRow(`SELECT COUNT(*) FROM message_receipts`).Scan(&n))
	if n != 0 {
		t.Errorf("%d receipts left after retention", n)
	}
}

func TestChatTimer(t *testing.T) {
	s := openTest(t)
	const phone, lid = "1@s.whatsapp.net", "9@lid"
	check := func(jid, other string, want uint32) {
		t.Helper()
		if got, _, err := s.ChatTimer(jid, other); err != nil || got != want {
			t.Errorf("timer of %s and %q = %d %v, want %d", jid, other, got, err, want)
		}
	}
	check(phone, "", 0)
	ok(t, s.SetChatTimer(phone, 86400, 100))
	ok(t, s.SetChatTimer(phone, 0, 50))
	check(phone, "", 86400)
	ok(t, s.SetChatTimer(lid, 0, 10))
	check(lid, "", 0)
	check(lid, phone, 86400)
	ok(t, s.SetChatTimer(lid, 0, 200))
	check(lid, phone, 0)
}

func TestOldestMessage(t *testing.T) {
	s := openTest(t)
	if m := must(s.OldestMessage("1@lid")); m != nil {
		t.Errorf("empty chat: %+v", m)
	}
	ok(t, s.UpsertMessage(textMsg("new", "1@lid", nil, "b", 20), ""))
	ok(t, s.UpsertMessage(textMsg("old", "1@lid", nil, "a", 10), ""))
	if m := must(s.OldestMessage("1@lid")); m == nil || m.ID != "old" {
		t.Errorf("oldest %+v", m)
	}
}
