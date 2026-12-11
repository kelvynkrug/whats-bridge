package send

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newTestBlocklist(t *testing.T, content *string) (*Blocklist, string, *time.Time) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "blocklist.json")
	if content != nil {
		if err := os.WriteFile(path, []byte(*content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(1_000_000, 0)
	b := NewBlocklist(path)
	b.now = func() time.Time { return now }
	return b, path, &now
}

func strp(s string) *string { return &s }

func TestBlocklistDefaultsAlwaysApply(t *testing.T) {
	b, _, _ := newTestBlocklist(t, nil)
	cases := map[string]string{
		"status@broadcast":              BlockReasonStatus,
		"STATUS@Broadcast":              BlockReasonStatus,
		"120363000000000000@newsletter": BlockReasonNewsletter,
		"1234567890@broadcast":          BlockReasonBroadcast,
	}
	for jid, reason := range cases {
		if got := b.IsBlocked(jid); !got.Blocked || got.Reason != reason {
			t.Errorf("IsBlocked(%q) = %+v, want reason %q", jid, got, reason)
		}
	}
	if got := b.IsBlocked("5500911112222@s.whatsapp.net"); got.Blocked || got.Reason != "" {
		t.Errorf("unexpected block: %+v", got)
	}
}

func TestBlocklistFileIsCaseInsensitiveAndIgnoresNonStrings(t *testing.T) {
	b, _, _ := newTestBlocklist(t, strp(`{"jids": ["5500911112222@S.WHATSAPP.NET", 42, null], "note": "x"}`))
	if got := b.IsBlocked("5500911112222@s.whatsapp.net"); !got.Blocked || got.Reason != BlockReasonFile {
		t.Errorf("got %+v", got)
	}
	if got := b.IsBlocked("5500933334444@s.whatsapp.net"); got.Blocked {
		t.Errorf("got %+v", got)
	}
}

func TestBlocklistBadFilesFailOpen(t *testing.T) {
	for _, content := range []string{`not json`, `[]`, `null`, `{"jids": "x"}`, `{"JIDS": ["a@s.whatsapp.net"]}`, "\ufeff{\"jids\": [\"a@s.whatsapp.net\"]}"} {
		b, _, _ := newTestBlocklist(t, strp(content))
		if got := b.IsBlocked("a@s.whatsapp.net"); got.Blocked {
			t.Errorf("content %q blocked: %+v", content, got)
		}
		if got := b.IsBlocked("status@broadcast"); !got.Blocked {
			t.Errorf("content %q: defaults must still apply", content)
		}
	}
}

func TestBlocklistReloadsAfterCacheTTL(t *testing.T) {
	b, path, now := newTestBlocklist(t, strp(`{"jids": []}`))
	jid := "5500911112222@s.whatsapp.net"
	if b.IsBlocked(jid).Blocked {
		t.Fatal("blocked too early")
	}
	if err := os.WriteFile(path, []byte(`{"jids": ["`+jid+`"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(4 * time.Second)
	if b.IsBlocked(jid).Blocked {
		t.Error("cache must hold for 5s")
	}
	*now = now.Add(time.Second)
	if !b.IsBlocked(jid).Blocked {
		t.Error("file must be reloaded after 5s")
	}
}

func TestBlocklistConcurrentUse(t *testing.T) {
	b := NewBlocklist(filepath.Join(t.TempDir(), "missing.json"))
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				b.IsBlocked("5500911112222@s.whatsapp.net")
			}
		}()
	}
	wg.Wait()
}

func TestBlocklistIgnoresDeviceSuffix(t *testing.T) {
	b, _, _ := newTestBlocklist(t, strp(`{"jids": ["5500911112222:7@s.whatsapp.net", " 5500933334444@s.whatsapp.net "]}`))
	for _, jid := range []string{
		"5500911112222@s.whatsapp.net",
		"5500911112222:0@s.whatsapp.net",
		"5500933334444:0@s.whatsapp.net",
		"5500933334444:12@S.WHATSAPP.NET",
	} {
		if got := b.IsBlocked(jid); !got.Blocked || got.Reason != BlockReasonFile {
			t.Errorf("IsBlocked(%q) = %+v", jid, got)
		}
	}
}

func TestBlocklistAcceptsBareArrayAndPhoneNumbers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocklist.json")
	if err := os.WriteFile(path, []byte(`["+55 (51) 99999-8888", "222222222222222@lid"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := NewBlocklist(path)
	for _, jid := range []string{"5551999998888@s.whatsapp.net", "222222222222222@lid"} {
		if !b.IsBlocked(jid).Blocked {
			t.Errorf("%s must be blocked", jid)
		}
	}
	if b.IsBlocked("5551000000000@s.whatsapp.net").Blocked {
		t.Error("an unlisted number is not blocked")
	}
}

func TestBlocklistReportsInvalidFileOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocklist.json")
	if err := os.WriteFile(path, []byte(`{"numbers": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b := NewBlocklist(path)
	now := time.Now()
	b.now = func() time.Time { return now }
	reports := 0
	b.OnInvalid = func(error) { reports++ }
	for range 3 {
		b.IsBlocked("5551999998888@s.whatsapp.net")
		now = now.Add(blocklistCacheTTL + time.Second)
	}
	if reports != 1 {
		t.Fatalf("want one report for the same problem, got %d", reports)
	}
}
