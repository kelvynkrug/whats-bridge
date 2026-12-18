package send

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/config"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

func writeJPEG(t *testing.T, dir string, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "foto.jpg")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProfileDraftChangesNothingUntilConfirmed(t *testing.T) {
	e := newGateEnv(t, nil)
	photo := writeJPEG(t, t.TempDir(), 64, 64)
	ctx := context.Background()
	d, err := e.gate.DraftProfile(ctx, domain.ProfileChangeInput{
		Name: domain.Ptr("  Ocho Padel "), About: domain.Ptr("Recado novo"), PhotoPath: domain.Ptr(photo),
	}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if d.ConfirmToken == "" || d.Current == nil || *d.Current.About != "Recado atual" || *d.Change.Name != "Ocho Padel" || len(d.Warnings) != 0 {
		t.Fatalf("draft %+v", d)
	}
	if calls := e.conn.snapshotCalls(); len(calls) != 0 {
		t.Fatalf("the draft changed something: %v", calls)
	}

	done, err := e.gate.ConfirmProfile(ctx, d.ConfirmToken, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(done.Changed, []string{"name", "about", "photo"}) {
		t.Errorf("changed %v", done.Changed)
	}
	calls := e.conn.snapshotCalls()
	if len(calls) != 3 || calls[0] != "profile name Ocho Padel" || calls[1] != "profile about Recado novo" || !strings.HasPrefix(calls[2], "profile photo ") {
		t.Errorf("calls %v", calls)
	}
	_, err = e.gate.ConfirmProfile(ctx, d.ConfirmToken, "agent")
	wantCode(t, err, "DRAFT_NOT_FOUND")
}

func TestProfileDraftValidation(t *testing.T) {
	e := newGateEnv(t, nil)
	ctx := context.Background()
	notJPEG := filepath.Join(t.TempDir(), "foto.jpg")
	if err := os.WriteFile(notJPEG, []byte("png?"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range []domain.ProfileChangeInput{
		{},
		{Name: domain.Ptr("  ")},
		{Name: domain.Ptr(strings.Repeat("a", profileNameMax+1))},
		{About: domain.Ptr(strings.Repeat("a", profileAboutMax+1))},
		{PhotoPath: domain.Ptr("foto.jpg")},
		{PhotoPath: domain.Ptr(notJPEG)},
	} {
		_, err := e.gate.DraftProfile(ctx, in, "agent")
		wantCode(t, err, "VALIDATION")
	}
	_, err := e.gate.DraftProfile(ctx, domain.ProfileChangeInput{PhotoPath: domain.Ptr(filepath.Join(e.dir, "token"))}, "agent")
	if err == nil {
		t.Fatal("a file of the state folder was accepted as a photo")
	}
}

func TestProfileDraftWarnings(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.profileErr = errors.New("offline") })
	d, err := e.gate.DraftProfile(context.Background(), domain.ProfileChangeInput{PhotoPath: domain.Ptr(writeJPEG(t, t.TempDir(), 80, 40))}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if d.Current != nil || !slices.Equal(d.Warnings, []string{WarnPhotoNotSquare, WarnCurrentUnknown}) {
		t.Errorf("draft %+v", d)
	}
}

func TestProfileConfirmReportsWhatWasApplied(t *testing.T) {
	e := newGateEnv(t, nil)
	e.conn.set(func(f *fakeConn) { f.profileFail = "about" })
	ctx := context.Background()
	d, err := e.gate.DraftProfile(ctx, domain.ProfileChangeInput{Name: domain.Ptr("Ocho"), About: domain.Ptr("Oi")}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.gate.ConfirmProfile(ctx, d.ConfirmToken, "agent")
	ae := wantCode(t, err, "PROFILE_CHANGE_FAILED")
	detail, _ := ae.Detail.(map[string]any)
	if ae.Status != 502 || detail["failed"] != "about" || !slices.Equal(detail["changed"].([]string), []string{"name"}) {
		t.Errorf("error %+v", ae)
	}
}

func TestProfileDraftExpiresAndDiscards(t *testing.T) {
	e := newGateEnv(t, func(c *config.Config) { c.DraftTTL = 0 })
	ctx := context.Background()
	d, err := e.gate.DraftProfile(ctx, domain.ProfileChangeInput{About: domain.Ptr("Oi")}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.gate.ConfirmProfile(ctx, d.ConfirmToken, "agent")
	wantCode(t, err, "DRAFT_NOT_FOUND")

	e = newGateEnv(t, nil)
	d, err = e.gate.DraftProfile(ctx, domain.ProfileChangeInput{About: domain.Ptr("Oi")}, "agent")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.gate.Discard(ctx, d.ConfirmToken, "agent"); !ok || err != nil {
		t.Fatalf("discard %v %v", ok, err)
	}
	_, err = e.gate.ConfirmProfile(ctx, d.ConfirmToken, "agent")
	wantCode(t, err, "DRAFT_NOT_FOUND")
	if calls := e.conn.snapshotCalls(); len(calls) != 0 {
		t.Errorf("calls %v", calls)
	}
}
