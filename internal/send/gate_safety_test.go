package send

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

const blockedLID = "222222222222222@lid"

// block writes blocklist.json and drops the cached copy, so the next check reads it.
func (e *gateEnv) block(jids string) {
	e.t.Helper()
	if err := os.WriteFile(e.cfg.BlocklistPath, []byte(`{"jids":[`+jids+`]}`), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.gate.blocklist = NewBlocklist(e.cfg.BlocklistPath)
}

func (e *gateEnv) lidContact(lid, phoneJID string) {
	e.t.Helper()
	if err := e.store.UpsertContact(domain.ContactRecord{JID: lid, PhoneJID: domain.Ptr(phoneJID)}); err != nil {
		e.t.Fatal(err)
	}
}

func TestGateDraftRefusesDeviceJIDs(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	e.block(`"` + destJID + `"`)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: "5551999998888:0@s.whatsapp.net", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: "5551999998888:3@s.whatsapp.net", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "VALIDATION")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: "5551999998888.1:2@s.whatsapp.net", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "VALIDATION")
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: "a@b@c", Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "VALIDATION")
}

func TestGateDraftUsesJIDWithoutDeviceSuffix(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	d := e.draft("5551999998888:0@s.whatsapp.net", "hi")
	if d.ChatJID != destJID {
		t.Fatalf("chat %q, want %q", d.ChatJID, destJID)
	}
}

func TestGateBlockedPhoneBlocksItsLID(t *testing.T) {
	e := newGateEnv(t, nil)
	e.lidContact(blockedLID, destJID)
	e.block(`"` + destJID + `"`)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: blockedLID, Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
}

func TestGateBlockedPhoneBlocksTheLIDWhatsAppMapsItTo(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.lids = map[string]string{destJID: blockedLID}
	e.block(`"` + destJID + `"`)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
}

func TestGateBlockedLIDBlocksItsPhone(t *testing.T) {
	e := newGateEnv(t, nil)
	e.lidContact(blockedLID, destJID)
	e.block(`"` + blockedLID + `"`)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
}

func TestGateConfirmChecksTheOtherAddress(t *testing.T) {
	e := newGateEnv(t, nil)
	e.lidContact(blockedLID, destJID)
	d := e.draft(blockedLID, "hi")
	e.block(`"5551999998888:0@s.whatsapp.net"`)
	_, _, err := e.gate.Confirm(context.Background(), d.ConfirmToken, false, []string{string(domain.WarnNeverContacted)}, "test")
	wantCode(t, err, "BLOCKED")
	if st := e.draftStatus(d.ConfirmToken); st != "pending" {
		t.Fatalf("a refusal never burns the token, got %s", st)
	}
}

func (e *gateEnv) mediaDraft(path string) (domain.SendDraft, error) {
	return e.gate.Draft(context.Background(), domain.DraftInput{To: destJID, MediaPath: &path}, "test")
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGateMediaPathRules(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.MediaDir = filepath.Join(c.Home, "media") })
	e.knownContact(destJID, "Ana")
	token := filepath.Join(e.dir, "token")
	writeFile(t, token)
	writeFile(t, filepath.Join(e.dir, "session.db"))

	_, err := e.mediaDraft("token")
	wantCode(t, err, "VALIDATION")
	_, err = e.mediaDraft(token)
	if ae := wantCode(t, err, "MEDIA_PATH_FORBIDDEN"); ae.Status != 400 {
		t.Fatalf("status %d", ae.Status)
	}
	_, err = e.mediaDraft(filepath.Join(e.dir, "session.db"))
	wantCode(t, err, "MEDIA_PATH_FORBIDDEN")
	_, err = e.mediaDraft(filepath.Join(e.dir, "media", "..", "token"))
	wantCode(t, err, "MEDIA_PATH_FORBIDDEN")

	link := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.Symlink(token, link); err != nil {
		t.Fatal(err)
	}
	_, err = e.mediaDraft(link)
	wantCode(t, err, "MEDIA_PATH_FORBIDDEN")

	_, err = e.mediaDraft(t.TempDir())
	wantCode(t, err, "VALIDATION")

	received := filepath.Join(e.dir, "media", "chat", "m1.jpg")
	writeFile(t, received)
	d, err := e.mediaDraft(received)
	if err != nil {
		t.Fatalf("a received media file can be sent: %v", err)
	}
	if _, err := e.gate.Discard(context.Background(), d.ConfirmToken, "test"); err != nil {
		t.Fatal(err)
	}

	allowed := filepath.Join(t.TempDir(), "sub", "..", "photo.jpg")
	writeFile(t, allowed)
	d, err = e.mediaDraft(allowed)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(allowed)
	if d.MediaPath == nil || *d.MediaPath != want {
		t.Fatalf("preview path %v, want the resolved %q", d.MediaPath, want)
	}
}

func TestGateMediaPathTooLarge(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	path := filepath.Join(t.TempDir(), "big.mp4")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(100<<20 + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	_, err = e.mediaDraft(path)
	wantCode(t, err, "VALIDATION")
}

// A file swapped for a link into the state folder after the draft is refused at confirm.
func TestGateConfirmRechecksMediaPath(t *testing.T) {
	e := newGateEnv(t, nil)
	e.knownContact(destJID, "Ana")
	token := filepath.Join(e.dir, "token")
	writeFile(t, token)
	path := filepath.Join(t.TempDir(), "photo.jpg")
	writeFile(t, path)
	d, err := e.mediaDraft(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(*d.MediaPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(token, *d.MediaPath); err != nil {
		t.Fatal(err)
	}
	_, _, err = e.gate.Confirm(context.Background(), d.ConfirmToken, false, nil, "test")
	wantCode(t, err, "MEDIA_PATH_FORBIDDEN")
}

// A state file stays forbidden whatever path names it: a hardlink outside the state
// folder, a path in another letter case on a case-insensitive disk, or a descriptor the
// daemon already has open.
func TestGateMediaPathForbidsStateFilesByIdentity(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.MediaDir = filepath.Join(c.Home, "media") })
	e.knownContact(destJID, "Ana")
	token := filepath.Join(e.dir, "token")
	writeFile(t, token)

	hard := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.Link(token, hard); err != nil {
		t.Skipf("hardlinks not available: %v", err)
	}
	_, err := e.mediaDraft(hard)
	wantCode(t, err, "MEDIA_PATH_FORBIDDEN")

	upper := filepath.Join(filepath.Dir(e.dir), strings.ToUpper(filepath.Base(e.dir)), "TOKEN")
	if _, statErr := os.Stat(upper); statErr == nil {
		_, err = e.mediaDraft(upper)
		wantCode(t, err, "MEDIA_PATH_FORBIDDEN")
	} else {
		t.Log("case-sensitive file system: the letter case variant does not exist")
	}

	f, err := os.Open(token)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range []string{fmt.Sprintf("/dev/fd/%d", f.Fd()), "/dev/null", "/proc/self/environ"} {
		if _, statErr := os.Stat(p); statErr != nil {
			continue
		}
		_, err = e.mediaDraft(p)
		wantCode(t, err, "MEDIA_PATH_FORBIDDEN")
	}
}

// The check at send time runs on the open file: a path that became a state file after
// the confirm is refused by the builder's guard.
func TestGateGuardStateFile(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.MediaDir = filepath.Join(c.Home, "media") })
	token := filepath.Join(e.dir, "token")
	writeFile(t, token)
	received := filepath.Join(e.dir, "media", "chat", "m1.jpg")
	writeFile(t, received)
	outside := filepath.Join(t.TempDir(), "photo.jpg")
	writeFile(t, outside)

	stat := func(p string) os.FileInfo {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	wantCode(t, e.gate.guardStateFile(stat(token)), "MEDIA_PATH_FORBIDDEN")
	if err := e.gate.guardStateFile(stat(received)); err != nil {
		t.Errorf("received media: %v", err)
	}
	if err := e.gate.guardStateFile(stat(outside)); err != nil {
		t.Errorf("outside file: %v", err)
	}
}

// A person known only as a member of a group has no contact row: the phone behind their
// LID comes from the group's member list.
func TestGateBlockedPhoneBlocksLIDKnownOnlyFromGroup(t *testing.T) {
	e := newGateEnv(t, nil)
	err := e.store.ReplaceGroupParticipants("120363000000000001@g.us", []domain.GroupParticipant{
		{JID: blockedLID, PhoneJID: domain.Ptr(destJID)},
	}, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	e.block(`"` + destJID + `"`)
	_, err = e.gate.Draft(context.Background(), domain.DraftInput{To: blockedLID, Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
}

// With no row in the store at all, the phone of a LID comes from WhatsApp's own mapping.
func TestGateBlockedPhoneBlocksLIDMappedByWhatsApp(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.lids = map[string]string{destJID: blockedLID}
	e.block(`"` + destJID + `"`)
	_, err := e.gate.Draft(context.Background(), domain.DraftInput{To: blockedLID, Text: domain.Ptr("hi")}, "test")
	wantCode(t, err, "BLOCKED")
}
