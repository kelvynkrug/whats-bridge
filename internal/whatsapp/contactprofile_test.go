package whatsapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waVnameCert"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

func profileHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, 0)
	h.client.lids[jid(anaLID)] = jid(anaPhone)
	for _, chat := range []string{anaLID, "1@g.us"} {
		if err := h.store.UpsertChat(domain.ChatSummary{JID: chat}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *harness) profile(t *testing.T, jid string) domain.ContactProfile {
	t.Helper()
	p, err := h.c.ContactProfile(context.Background(), jid)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (h *harness) savedPhotos(t *testing.T, jid string) string {
	t.Helper()
	files, err := os.ReadDir(store.ProfilePhotoDir(h.c.mediaDir, jid))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name())
	}
	return strings.Join(names, " ")
}

func TestContactProfileOfABusiness(t *testing.T) {
	h := profileHarness(t)
	h.client.pictureErr = whatsmeow.ErrProfilePictureNotSet
	h.client.verified = &types.VerifiedName{Details: &waVnameCert.VerifiedNameCertificate_Details{VerifiedName: proto.String("Padaria")}}
	h.client.business = &types.BusinessProfile{
		Address: "Rua A, 1", Categories: []types.Category{{ID: "1", Name: "Bakery"}}, BusinessHoursTimeZone: "America/Sao_Paulo",
		BusinessHours: []types.BusinessHoursConfig{
			{DayOfWeek: "mon", Mode: "specific_hours", OpenTime: "540", CloseTime: "1110"}, {DayOfWeek: "sun", Mode: "open_24h"},
		},
	}
	p := h.profile(t, anaPhone)
	got, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"jid":"` + anaLID + `","business":{"name":"Padaria","address":"Rua A, 1","email":null,"categories":["Bakery"],` +
		`"timezone":"America/Sao_Paulo","hours":[{"day":"mon","mode":"specific_hours","open":"09:00","close":"18:30"},` +
		`{"day":"sun","mode":"open_24h","open":null,"close":null}]},"photoStatus":"none","photoPath":null}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if calls := strings.Join(h.client.Calls(), " "); !strings.Contains(calls, "business:"+anaPhone) || !strings.Contains(calls, "picture:"+anaPhone) {
		t.Errorf("the phone must be used when it is known: %s", calls)
	}

	// A business that filled in nothing still has its name.
	h.client.business = nil
	if b := h.profile(t, anaLID).Business; b == nil || *b.Name != "Padaria" || b.Address != nil || b.Categories == nil || b.Hours == nil {
		t.Errorf("empty business %+v", b)
	}
}

func TestContactProfileOfPeopleAndGroups(t *testing.T) {
	h := profileHarness(t)
	h.client.pictureErr = whatsmeow.ErrProfilePictureUnauthorized
	if p := h.profile(t, anaLID); p.Business != nil || p.PhotoStatus != domain.PhotoHidden || p.PhotoPath != nil {
		t.Errorf("person %+v", p)
	}
	h.client.infoErr = errors.New("a group has no contact info")
	if p := h.profile(t, "1@g.us"); p.Business != nil || p.JID != "1@g.us" {
		t.Errorf("group %+v", p)
	}
	if _, err := h.c.ContactProfile(context.Background(), anaLID); err == nil {
		t.Error("not knowing whether it is a business is an error")
	}
	h.client.infoErr = nil
	for _, contact := range []string{"8@lid", "nickname", "1@newsletter"} {
		if err := h.store.UpsertContact(domain.ContactRecord{JID: contact}); err != nil {
			t.Fatal(err)
		}
	}
	if p := h.profile(t, "8@lid"); p.JID != "8@lid" || !strings.Contains(strings.Join(h.client.Calls(), " "), "picture:8@lid") {
		t.Errorf("contact without a chat or a known phone: %+v", p)
	}
	for _, unknown := range []string{"5511900000099@s.whatsapp.net", "nickname", "1@newsletter", ""} {
		_, err := h.c.ContactProfile(context.Background(), unknown)
		if ae, ok := apperr.As(err); !ok || ae.Code != "NOT_FOUND" {
			t.Errorf("%q: %v", unknown, err)
		}
	}
}

func TestPhotoOfACommunity(t *testing.T) {
	h := profileHarness(t)
	h.client.pictureID = "100"
	h.client.onPicture = func(_ context.Context, params *whatsmeow.GetProfilePictureParams) error {
		if !params.IsCommunity {
			return whatsmeow.ErrProfilePictureUnauthorized
		}
		return nil
	}
	if p := h.profile(t, "1@g.us"); p.PhotoStatus != domain.PhotoOK {
		t.Errorf("community %+v", p)
	}
	if p := h.profile(t, anaLID); p.PhotoStatus != domain.PhotoHidden {
		t.Errorf("person %+v", p)
	}
}

// The LID of a person may be learned after their photo was saved under the phone, even by
// the query of the profile itself.
func TestPhotoFollowsThePersonToTheirLID(t *testing.T) {
	const bruno, brunoLID = "5511900000007@s.whatsapp.net", "7@lid"
	h := profileHarness(t)
	h.client.pictureID = "100"
	if err := h.store.UpsertContact(domain.ContactRecord{JID: bruno}); err != nil {
		t.Fatal(err)
	}
	if p := h.profile(t, bruno); p.JID != bruno || h.savedPhotos(t, bruno) != "100.jpg" {
		t.Fatalf("under the phone: %+v", p)
	}
	h.client.onInfo = func() {
		h.client.mu.Lock()
		defer h.client.mu.Unlock()
		h.client.lids[jid(brunoLID)] = jid(bruno)
	}
	if p := h.profile(t, bruno); p.JID != brunoLID || h.savedPhotos(t, brunoLID) != "100.jpg" || h.savedPhotos(t, bruno) != "" {
		t.Fatalf("under the LID: %+v, left under the phone: %s", p, h.savedPhotos(t, bruno))
	}
}

func TestContactPhotoIsDownloadedOnce(t *testing.T) {
	h := profileHarness(t)
	downloads := func() int { return strings.Count(strings.Join(h.client.Calls(), " "), ":download:") }

	h.client.pictureID = "100"
	p := h.profile(t, anaLID)
	if p.PhotoStatus != domain.PhotoOK || p.PhotoPath == nil {
		t.Fatalf("photo %+v", p)
	}
	if data, err := os.ReadFile(*p.PhotoPath); err != nil || string(data) != "photo of 100" {
		t.Fatalf("saved %q %v", data, err)
	}
	if again := h.profile(t, anaLID); *again.PhotoPath != *p.PhotoPath || downloads() != 1 {
		t.Fatalf("%d downloads of the same photo", downloads())
	}

	h.client.pictureID = "200"
	if p = h.profile(t, anaLID); filepath.Base(*p.PhotoPath) != "200.jpg" || h.savedPhotos(t, anaLID) != "200.jpg" {
		t.Fatalf("after a new photo: %s, on disk %s", *p.PhotoPath, h.savedPhotos(t, anaLID))
	}

	h.client.pictureID, h.client.downloadErr = "300", errors.New("offline")
	if p = h.profile(t, anaLID); p.PhotoStatus != domain.PhotoFailed || p.PhotoPath != nil || h.savedPhotos(t, anaLID) != "200.jpg" {
		t.Fatalf("after a failed download: %+v, on disk %s", p, h.savedPhotos(t, anaLID))
	}
	h.client.pictureErr = errors.New("timeout")
	if p = h.profile(t, anaLID); p.PhotoStatus != domain.PhotoFailed {
		t.Fatalf("after a failed query: %+v", p)
	}
	for _, gone := range []error{whatsmeow.ErrProfilePictureNotSet, whatsmeow.ErrProfilePictureUnauthorized} {
		h.client.pictureErr, h.client.downloadErr = nil, nil
		if p = h.profile(t, anaLID); h.savedPhotos(t, anaLID) != "300.jpg" {
			t.Fatalf("not saved again: %+v", p)
		}
		h.client.pictureErr = gone
		if p = h.profile(t, anaLID); p.PhotoPath != nil || h.savedPhotos(t, anaLID) != "" {
			t.Fatalf("%v, but the photo stayed: %+v, on disk %s", gone, p, h.savedPhotos(t, anaLID))
		}
	}
}

func TestPhotoThatRetentionTookMeanwhile(t *testing.T) {
	h := profileHarness(t)
	h.client.pictureID = "100"
	h.profile(t, anaLID)
	h.client.onPicture = func(_ context.Context, params *whatsmeow.GetProfilePictureParams) error {
		if params.ExistingID == "" {
			return nil
		}
		return os.RemoveAll(store.ProfilePhotoDir(h.c.mediaDir, anaLID))
	}
	p := h.profile(t, anaLID)
	if p.PhotoStatus != domain.PhotoOK {
		t.Fatalf("photo %+v", p)
	}
	if _, err := os.Stat(*p.PhotoPath); err != nil {
		t.Fatalf("answered a photo that is not there: %v", err)
	}
}

func TestLeftoverOfADownloadIsNotThePhoto(t *testing.T) {
	h := profileHarness(t)
	dir := store.ProfilePhotoDir(h.c.mediaDir, anaLID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "download-1"), []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.client.pictureID = "100"
	if p := h.profile(t, anaLID); filepath.Base(*p.PhotoPath) != "100.jpg" {
		t.Fatalf("photo %s", *p.PhotoPath)
	}
}

func TestSimultaneousProfilesShareOnePhotoRead(t *testing.T) {
	h := profileHarness(t)
	h.client.pictureID = "100"
	entered, release := make(chan struct{}, 10), make(chan struct{})
	h.client.onPicture = func(ctx context.Context, _ *whatsmeow.GetProfilePictureParams) error {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > contactProfileTimeout {
			t.Error("the read has no deadline")
		}
		entered <- struct{}{}
		<-release
		return ctx.Err()
	}
	// The first caller leaves in the middle, and the others still get the photo.
	first, leave := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _, _ = h.c.ContactProfile(first, anaLID) })
	<-entered
	for range 3 {
		wg.Go(func() {
			if p, err := h.c.ContactProfile(context.Background(), anaLID); err != nil || p.PhotoStatus != domain.PhotoOK {
				t.Errorf("%+v %v", p, err)
			}
		})
	}
	leave()
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if len(entered) != 0 {
		t.Errorf("%d more reads", len(entered))
	}
}

func TestPhotoErrorsDoNotLogWhoItIs(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the permissions of a folder")
	}
	h := profileHarness(t)
	var out bytes.Buffer
	h.c.log = slog.New(slog.NewTextHandler(&out, nil))
	h.client.pictureID = "100"
	dir := store.ProfilePhotoDir(h.c.mediaDir, anaLID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "1.jpg"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if p := h.profile(t, anaLID); p.PhotoStatus != domain.PhotoFailed {
		t.Fatalf("photo %+v", p)
	}
	h.client.pictureErr = whatsmeow.ErrProfilePictureNotSet
	h.profile(t, anaLID)
	for _, address := range []string{anaLID, anaPhone} {
		if user, _, _ := strings.Cut(address, "@"); strings.Contains(out.String(), user) {
			t.Errorf("logged %s", out.String())
		}
	}
	for _, msg := range []string{"failed to download a profile photo", "failed to remove an old profile photo"} {
		if !strings.Contains(out.String(), msg) {
			t.Errorf("%q not logged: %s", msg, out.String())
		}
	}
}

func TestDownloadPhoto(t *testing.T) {
	const jpeg = "\xff\xd8\xff\xe0 a photo"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte(jpeg))
		case "/html":
			_, _ = w.Write([]byte("<html>login</html>"))
		case "/big":
			_, _ = w.Write([]byte(jpeg + strings.Repeat("x", maxPhotoBytes)))
		case "/moved":
			http.Redirect(w, r, "/ok", http.StatusFound)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(jpeg))
		}
	}))
	ctx := context.Background()
	if data, err := downloadPhoto(ctx, http.DefaultTransport, srv.URL+"/ok"); err != nil || string(data) != jpeg {
		t.Fatalf("%q %v", data, err)
	}
	for _, path := range []string{"/html", "/big", "/gone", "/moved"} {
		if _, err := downloadPhoto(ctx, http.DefaultTransport, srv.URL+path); err == nil {
			t.Errorf("%s was accepted", path)
		}
	}
	srv.Close()
	if _, err := downloadPhoto(ctx, http.DefaultTransport, srv.URL+"/ok?secret=1"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("the error must not carry the URL: %v", err)
	}
}
