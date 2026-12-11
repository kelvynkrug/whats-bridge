package store

import (
	"fmt"
	"sync"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// TestConcurrentWritesAndReads hammers the store from many goroutines; with the single
// writer connection there must be no SQLITE_BUSY and no lost write. Run with -race.
func TestConcurrentWritesAndReads(t *testing.T) {
	s := openTest(t)
	const writers, perWriter, readers = 8, 40, 6

	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter+readers*perWriter)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			chat := fmt.Sprintf("55519000000%02d@s.whatsapp.net", w)
			for i := 0; i < perWriter; i++ {
				id := fmt.Sprintf("w%d-%d", w, i)
				m := textMsg(id, chat, domain.Ptr(chat), fmt.Sprintf("mensagem número %d da ação", i), int64(i))
				if _, err := s.InsertMessageIfNew(m, "{}"); err != nil {
					errs <- err
					return
				}
				if err := s.UpsertChat(domain.ChatSummary{JID: chat, LastMessageAt: domain.Ptr(int64(i)), UnreadCount: 1}); err != nil {
					errs <- err
					return
				}
				if err := s.InsertCall(domain.CallRecord{TS: int64(i), Agent: "a", Tool: "t", Status: domain.CallOK}); err != nil {
					errs <- err
					return
				}
				if i%10 == 0 {
					if _, err := s.ApplyMessageChange(edit(chat, id, domain.Ptr(chat), "editada")); err != nil {
						errs <- err
						return
					}
				}
			}
		}(w)
	}
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if _, err := s.ListChats(50, false); err != nil {
					errs <- err
					return
				}
				if _, err := s.SearchMessages(SearchMessagesOptions{Query: "acao", Limit: 5}); err != nil {
					errs <- err
					return
				}
				if _, err := s.CountSendsSince(0); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	chats := must(s.ListChats(100, false))
	if len(chats) != writers {
		t.Fatalf("chats %d", len(chats))
	}
	for _, c := range chats {
		if c.UnreadCount != perWriter {
			t.Fatalf("lost unread increments: %+v", c)
		}
	}
	if n := len(must(s.CallsSince(0))); n != writers*perWriter {
		t.Fatalf("calls %d", n)
	}
	hits := must(s.SearchMessages(SearchMessagesOptions{Query: "acao", Limit: 1000}))
	if want := writers * (perWriter - perWriter/10); len(hits) != want {
		t.Fatalf("search hits %d, want %d", len(hits), want)
	}
}

// TestConcurrentConsumeDraft checks a token is consumed exactly once under contention.
func TestConcurrentConsumeDraft(t *testing.T) {
	s := openTest(t)
	ok(t, s.InsertDraft(DraftRecord{ConfirmToken: "tok", ChatJID: ana, PayloadJSON: "{}", CreatedAt: 1, ExpiresAt: 1 << 50}))
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := s.ConsumeDraft("tok", 2)
			if err != nil {
				t.Error(err)
				return
			}
			if d != nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("wins = %d", wins)
	}
}
