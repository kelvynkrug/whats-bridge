package store

import (
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func TestRecentErrorCalls(t *testing.T) {
	s := openTest(t)
	for _, c := range []domain.CallRecord{
		{TS: 10, Agent: "a", Tool: "wa_media", Status: domain.CallError, Error: domain.Ptr("old")},
		{TS: 20, Agent: "a", Tool: "wa_search", Status: domain.CallOK},
		{TS: 30, Agent: "a", Tool: "wa_send_text", Status: domain.CallDenied, Error: domain.Ptr("denied")},
		{TS: 40, Agent: "a", Tool: "wa_media", Status: domain.CallError, Error: domain.Ptr("MEDIA_EXPIRED")},
		{TS: 50, Agent: "b", Tool: "wa_react", Status: domain.CallError, Error: domain.Ptr("NOT_FOUND")},
	} {
		ok(t, s.InsertCall(c))
	}
	got := must(s.RecentErrorCalls(15, 10))
	if len(got) != 2 || got[0].TS != 50 || got[1].TS != 40 || str(got[1].Error) != "MEDIA_EXPIRED" {
		t.Fatalf("errors since 15 = %+v", got)
	}
	if got := must(s.RecentErrorCalls(0, 1)); len(got) != 1 || got[0].TS != 50 {
		t.Fatalf("limit 1 = %+v", got)
	}
}
