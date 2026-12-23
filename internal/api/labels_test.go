package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

type recordingAudit struct {
	stubAudit
	events []string
}

func (a *recordingAudit) Record(e domain.AuditEvent) error {
	a.events = append(a.events, fmt.Sprintf("%s %s %v", e.Action, *e.ChatJID, e.Detail))
	return nil
}

func TestLabelRoutes(t *testing.T) {
	wa, st, aud := &stubWA{}, &stubStore{}, &recordingAudit{}
	s := newTestServer(t, func(d *Deps) { d.WhatsApp, d.Store, d.Audit = wa, st, aud })
	const path = "/chats/1@lid/labels"

	if rec := call(t, s, "GET", "/labels", ""); rec.Body.String() != `{"synced":false,"labels":[]}` {
		t.Fatalf("%s", rec.Body)
	}
	if rec := call(t, s, "POST", path, `{"add":["Novo"]}`); rec.Code != 409 || errorCode(t, rec) != "LABELS_NOT_SYNCED" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	st.labels = domain.Labels{Synced: true, Labels: []domain.Label{{ID: "1", Name: "Novo"}, {ID: "2", Name: "Em negociação"}}}
	if rec := call(t, s, "GET", "/labels", ""); rec.Body.String() != `{"synced":true,"labels":[{"id":"1","name":"Novo"},{"id":"2","name":"Em negociação"}]}` {
		t.Fatalf("%s", rec.Body)
	}
	wa.removed = []string{"2"}
	if rec := call(t, s, "POST", path, `{"add":["novo","Novo"],"remove":["EM NEGOCIAÇÃO"]}`); rec.Code != 200 || rec.Body.String() != `{"changed":true}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec := call(t, s, "POST", path, `{"add":["Novo","VIP"],"remove":["Lead"]}`)
	if rec.Code != 404 || errorCode(t, rec) != "LABEL_NOT_FOUND" || !strings.Contains(rec.Body.String(), `"missing":["VIP","Lead"]`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{}`, `{"add":[]}`, `{"add":"Novo"}`, `{"add":[1]}`, `{"add":[" "]}`, `{"add":["Novo"],"remove":["novo"]}`, `{"add":["Novo"],"delete":["Novo"]}`} {
		if rec := call(t, s, "POST", path, bad); rec.Code != 400 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	wa.removed = nil
	if rec := call(t, s, "POST", path, `{"add":["Novo"]}`); rec.Body.String() != `{"changed":false}` {
		t.Fatalf("%s", rec.Body)
	}
	if got := strings.Join(wa.calls, "|"); got != "label 1@lid +1 -2|label 1@lid +1 -" {
		t.Errorf("calls %s", got)
	}
	if got := strings.Join(aud.events, "|"); got != "chat.labeled canon:1@lid map[added:[] removed:[Em negociação]]" {
		t.Errorf("audit %s", got)
	}
}

func TestContactProfileRoute(t *testing.T) {
	s := newTestServer(t, nil)
	want := `{"jid":"1@lid","business":{"name":"Padaria","address":null,"email":null,"categories":[],"timezone":null,"hours":[]},"photoStatus":"none","photoPath":null}`
	if rec := call(t, s, "GET", "/contacts/1%40lid/profile", ""); rec.Code != 200 || rec.Body.String() != want {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestForgetRoute(t *testing.T) {
	g := &stubGate{}
	s := newTestServer(t, func(d *Deps) { d.Gate = g })
	if rec := call(t, s, "POST", "/chats/1%40lid/forget", ""); rec.Code != 200 || rec.Body.String() != `{"chatJids":["1@lid"],"messages":2,"mediaFiles":1}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(g.forgotten) != 1 || g.forgotten[0] != "1@lid unknown" {
		t.Errorf("calls %q", g.forgotten)
	}
	g.forgetErr = apperr.Conflict("SEND_IN_PROGRESS", "wait")
	if rec := call(t, s, "POST", "/chats/1%40lid/forget", ""); rec.Code != 409 || errorCode(t, rec) != "SEND_IN_PROGRESS" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func TestOrganizeRoute(t *testing.T) {
	wa, aud := &stubWA{}, &recordingAudit{}
	now := time.UnixMilli(1000)
	s := newTestServer(t, func(d *Deps) { d.WhatsApp, d.Audit, d.Now = wa, aud, func() time.Time { return now } })
	const path = "/chats/1@g.us/organize"
	for _, body := range []string{`{"action":"archive"}`, `{"action":"mute"}`, `{"action":"mute","hours":8}`} {
		if rec := call(t, s, "POST", path, body); rec.Code != 200 || rec.Body.String() != `{"ok":true}` {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if wa.until == nil || !wa.until.Equal(now.Add(8*time.Hour)) {
		t.Errorf("muted until %v", wa.until)
	}
	for _, bad := range []string{`{}`, `{"action":"delete"}`, `{"action":"mute","hours":0}`, `{"action":"mute","hours":1.5}`,
		`{"action":"mute","hours":9999}`, `{"action":"pin","hours":8}`, `{"action":"mute","hour":8}`} {
		if rec := call(t, s, "POST", path, bad); rec.Code != 400 {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if got := strings.Join(wa.calls, "|"); got != "organize 1@g.us archive false|organize 1@g.us mute false|organize 1@g.us mute true" {
		t.Errorf("calls %s", got)
	}
	if len(aud.events) != 3 || aud.events[2] != "chat.organized canon:1@g.us map[action:mute hours:8]" {
		t.Errorf("audit %v", aud.events)
	}
}
