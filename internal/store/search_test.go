package store

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const (
	searchGroup = "120363000000000000@g.us"
	searchAna   = "5551999998888@s.whatsapp.net"
)

// searchFixture mirrors the fixture of the original implementation's store-search test.
func searchFixture(t *testing.T) *Store {
	t.Helper()
	s := openTest(t)
	ok(t, s.UpsertChat(domain.ChatSummary{JID: searchGroup, Name: domain.Ptr("Padel de segunda"), IsGroup: true, LastMessageAt: domain.Ptr[int64](3000)}))
	ok(t, s.UpsertChat(domain.ChatSummary{JID: searchAna, LastMessageAt: domain.Ptr[int64](3000)}))
	ok(t, s.UpsertContact(domain.ContactRecord{JID: searchAna, PushName: domain.Ptr("Ana"), LastInboundAt: domain.Ptr[int64](1)}))
	ana := domain.Ptr(searchAna)
	ok(t, s.UpsertMessage(textMsg("m1", searchGroup, ana, "Reunião do clube amanhã às 20h", 1000), "{}"))
	ok(t, s.UpsertMessage(textMsg("m2", searchAna, ana, "manda o pix da mensalidade", 2000), "{}"))
	audio := textMsg("m3", searchAna, ana, "[Áudio enviado]", 3000)
	audio.Type, audio.HasMedia, audio.MediaState = domain.TypeAudio, true, domain.MediaPending
	ok(t, s.UpsertMessage(audio, "{}"))
	ok(t, s.SaveMedia(audioArtifact("m3", "o jogo de sexta foi cancelado por causa da chuva")))
	return s
}

// audioArtifact is an already transcribed audio artifact.
func audioArtifact(id, transcript string) domain.MediaArtifact {
	return domain.MediaArtifact{
		MessageID: id, Kind: domain.KindAudio, Mime: "audio/ogg", Path: "/tmp/" + id + ".ogg", Bytes: 10,
		DurationMs: domain.Ptr[int64](1000), Transcript: domain.Ptr(transcript), FramePaths: []string{},
	}
}

// searchIDs runs a search and returns the hit ids.
func searchIDs(t *testing.T, s *Store, opts SearchMessagesOptions) []string {
	t.Helper()
	hits := must(s.SearchMessages(opts))
	ids := []string{}
	for _, h := range hits {
		ids = append(ids, h.Message.ID)
	}
	return ids
}

func TestToFTSQuery(t *testing.T) {
	cases := []struct{ in, want string }{
		{"pix mensalidade", `"pix" "mensalidade"`},
		{"reuni*", `"reuni"*`},
		{`  "aspas"  `, `"aspas"`},
		{"   ", ""},
		{`""`, ""},
		{`NEAR: -x`, `"NEAR:" "-x"`},
	}
	for _, c := range cases {
		if got := ToFTSQuery(c.in); got != c.want {
			t.Errorf("ToFTSQuery(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSearchIgnoresAccentsAndCase(t *testing.T) {
	s := searchFixture(t)
	hits := must(s.SearchMessages(SearchMessagesOptions{Query: "REUNIAO", Limit: 10}))
	if len(hits) != 1 || hits[0].Message.ID != "m1" {
		t.Fatalf("hits = %+v", hits)
	}
	if str(hits[0].ChatName) != "Padel de segunda" || hits[0].Source != domain.SourceText {
		t.Fatalf("hit = %+v", hits[0])
	}
	if !strings.Contains(hits[0].Snippet, "«Reunião»") {
		t.Fatalf("snippet = %q", hits[0].Snippet)
	}
}

func TestSearchFindsTranscript(t *testing.T) {
	s := searchFixture(t)
	hits := must(s.SearchMessages(SearchMessagesOptions{Query: "chuva", Limit: 10}))
	if len(hits) != 1 || hits[0].Message.ID != "m3" || hits[0].Source != domain.SourceTranscript {
		t.Fatalf("hits = %+v", hits)
	}
	if str(hits[0].ChatName) != "Ana" {
		t.Fatalf("one-to-one chat without name falls back to push name, got %q", str(hits[0].ChatName))
	}
}

func TestSearchAllTermsAndPrefix(t *testing.T) {
	s := searchFixture(t)
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "pix clube", Limit: 10}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "mensal*", Limit: 10}); !reflect.DeepEqual(got, []string{"m2"}) {
		t.Fatalf("got %v", got)
	}
	if got := must(s.SearchMessages(SearchMessagesOptions{Query: "  ", Limit: 10})); got == nil || len(got) != 0 {
		t.Fatalf("empty query must return a non-nil empty slice, got %#v", got)
	}
}

func TestSearchFiltersAndOrder(t *testing.T) {
	s := searchFixture(t)
	ok(t, s.UpsertMessage(textMsg("m4", searchGroup, domain.Ptr(searchAna), "pix do aluguel da quadra", 4000), "{}"))
	cases := []struct {
		name string
		opts SearchMessagesOptions
		want []string
	}{
		{"newest first", SearchMessagesOptions{Query: "pix", Limit: 10}, []string{"m4", "m2"}},
		{"by chat", SearchMessagesOptions{Query: "pix", ChatJID: domain.Ptr(searchAna), Limit: 10}, []string{"m2"}},
		{"since", SearchMessagesOptions{Query: "pix", Since: domain.Ptr[int64](3000), Limit: 10}, []string{"m4"}},
		{"limit", SearchMessagesOptions{Query: "pix", Limit: 1}, []string{"m4"}},
	}
	for _, c := range cases {
		if got := searchIDs(t, s, c.opts); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSearchReindexesOnEditAndDelete(t *testing.T) {
	s := searchFixture(t)
	ok(t, s.UpsertMessage(textMsg("m2", searchAna, domain.Ptr(searchAna), "manda o boleto da mensalidade", 2000), "{}"))
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "pix", ChatJID: domain.Ptr(searchAna), Limit: 10}); len(got) != 0 {
		t.Fatalf("old text still indexed: %v", got)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "boleto", Limit: 10}); !reflect.DeepEqual(got, []string{"m2"}) {
		t.Fatalf("got %v", got)
	}

	ok(t, s.SaveMedia(audioArtifact("m3", "o jogo de sexta foi remarcado")))
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "chuva", Limit: 10}); len(got) != 0 {
		t.Fatalf("old transcript still indexed: %v", got)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "remarcado", Limit: 10}); !reflect.DeepEqual(got, []string{"m3"}) {
		t.Fatalf("got %v", got)
	}

	_, _, err := s.DeleteMessagesBefore(3500)
	ok(t, err)
	for _, q := range []string{"boleto", "remarcado"} {
		if got := searchIDs(t, s, SearchMessagesOptions{Query: q, Limit: 10}); len(got) != 0 {
			t.Fatalf("%s still indexed: %v", q, got)
		}
	}
}

// TestFTSAccentFolding is the phase 1 acceptance check: "ação" and "acao" find each other.
func TestFTSAccentFolding(t *testing.T) {
	s := openTest(t)
	chat := domain.Ptr(searchAna)
	ok(t, s.UpsertMessage(textMsg("acento", searchAna, chat, "Plano de ação para segunda", 1000), "{}"))
	ok(t, s.UpsertMessage(textMsg("sem-acento", searchAna, chat, "a acao foi aprovada", 2000), "{}"))
	ok(t, s.UpsertMessage(textMsg("outra", searchAna, chat, "nada a ver", 3000), "{}"))
	for _, q := range []string{"ação", "acao", "AÇÃO", "aça*"} {
		got := searchIDs(t, s, SearchMessagesOptions{Query: q, Limit: 10})
		if !reflect.DeepEqual(got, []string{"sem-acento", "acento"}) {
			t.Errorf("query %q: got %v", q, got)
		}
	}
	hits := must(s.SearchMessages(SearchMessagesOptions{Query: "acao", Limit: 10}))
	if !strings.Contains(hits[1].Snippet, "«ação»") {
		t.Errorf("snippet keeps the original text: %q", hits[1].Snippet)
	}
}

func TestLegacyDatabaseMigratesAndSearches(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	rawExec(t, path, `
    CREATE TABLE messages (
      id TEXT PRIMARY KEY, chat_jid TEXT NOT NULL, sender_jid TEXT, sender_name TEXT,
      from_me INTEGER NOT NULL, ts INTEGER NOT NULL, type TEXT NOT NULL,
      text TEXT, caption TEXT, view_once INTEGER NOT NULL DEFAULT 0, quoted_text TEXT,
      has_media INTEGER NOT NULL DEFAULT 0, media_state TEXT NOT NULL DEFAULT 'none',
      raw_json TEXT);
    CREATE TABLE contacts (jid TEXT PRIMARY KEY, push_name TEXT, alias TEXT,
      last_inbound_at INTEGER, last_outbound_at INTEGER);
    INSERT INTO messages (id, chat_jid, from_me, ts, type, text)
      VALUES ('velha', '`+searchAna+`', 0, 500, 'text', 'mensagem de antes da busca existir');`)

	s := openAt(t, path)
	if v := must(s.SchemaVersion()); v != SchemaLatest {
		t.Fatalf("version %d", v)
	}
	if got := searchIDs(t, s, SearchMessagesOptions{Query: "antes busca", Limit: 10}); !reflect.DeepEqual(got, []string{"velha"}) {
		t.Fatalf("got %v", got)
	}
	ok(t, s.Migrate())
	if v := must(s.SchemaVersion()); v != SchemaLatest {
		t.Fatalf("second migrate changed version to %d", v)
	}
	// contacts.phone_jid was added to the legacy table.
	ok(t, s.UpsertContact(domain.ContactRecord{JID: "x@lid", PhoneJID: domain.Ptr(searchAna)}))
}
