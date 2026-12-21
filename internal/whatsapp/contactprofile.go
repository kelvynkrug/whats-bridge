package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/apperr"
	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/logx"
	"github.com/kelvynkrug/whats-bridge/internal/store"
)

const (
	// contactProfileTimeout bounds the whole read of a profile. It must stay under the 30
	// seconds an MCP client waits.
	contactProfileTimeout = 25 * time.Second
	// maxPhotoBytes is far above the size of a profile photo.
	maxPhotoBytes = 5 << 20
)

// ContactProfile reads what a person or a group shows of itself on WhatsApp: the business
// profile and the photo, which is saved in the media folder. Only chats and contacts the
// daemon knows are read, so it cannot be used to look up numbers.
func (c *Conn) ContactProfile(ctx context.Context, jid string) (domain.ContactProfile, error) {
	cl, err := c.requireClient()
	if err != nil {
		return domain.ContactProfile{}, err
	}
	out := domain.ContactProfile{JID: c.CanonicalChat(ctx, jid)}
	other := c.OtherAddress(ctx, out.JID)
	target, err := types.ParseJID(out.JID)
	known := false
	if err == nil && slices.Contains([]string{types.DefaultUserServer, types.HiddenUserServer, types.GroupServer}, target.Server) {
		if known, err = c.store.KnowsContact(out.JID, other); err != nil {
			return out, err
		}
	}
	if !known {
		return out, apperr.NotFound("NOT_FOUND", fmt.Sprintf("contact %q not found", jid))
	}
	// The queries are documented for the phone; the LID is only used when it is unknown.
	if target.Server == types.HiddenUserServer && other != "" {
		if target, err = parseChat(other); err != nil {
			return out, err
		}
	}

	ctx, cancel := context.WithTimeout(ctx, contactProfileTimeout)
	defer cancel()
	if target.Server != types.GroupServer {
		if out.Business, err = c.businessProfile(ctx, cl, target); err != nil {
			return out, err
		}
		// whatsmeow learns the LID of the person from that query.
		out.JID = c.CanonicalChat(ctx, jid)
		other = c.OtherAddress(ctx, out.JID)
	}
	photo := c.contactPhoto(ctx, cl, target, out.JID, other)
	out.PhotoStatus = photo.status
	if photo.status == domain.PhotoOK {
		out.PhotoPath = &photo.path
	}
	return out, nil
}

// businessProfile returns nil when the account is not a business.
func (c *Conn) businessProfile(ctx context.Context, cl waClient, jid types.JID) (*domain.BusinessProfile, error) {
	infos, err := cl.GetUserInfo(ctx, []types.JID{jid})
	if err != nil {
		return nil, fmt.Errorf("get contact info: %w", err)
	}
	var verified *types.VerifiedName
	for _, info := range infos {
		verified = info.VerifiedName
	}
	if verified == nil {
		return nil, nil
	}
	out := &domain.BusinessProfile{Name: optional(verified.Details.GetVerifiedName()), Categories: []string{}, Hours: []domain.BusinessHours{}}
	p, err := cl.GetBusinessProfile(ctx, jid)
	if err != nil {
		// A business that filled in nothing is an error too, with nothing to tell it apart.
		c.log.Warn("failed to read a business profile", "error", err)
		return out, nil
	}
	out.Address, out.Email, out.Timezone = optional(p.Address), optional(p.Email), optional(p.BusinessHoursTimeZone)
	for _, cat := range p.Categories {
		out.Categories = append(out.Categories, cat.Name)
	}
	for _, h := range p.BusinessHours {
		out.Hours = append(out.Hours, domain.BusinessHours{Day: h.DayOfWeek, Mode: h.Mode, Open: clock(h.OpenTime), Close: clock(h.CloseTime)})
	}
	return out, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// clock turns the minutes since midnight WhatsApp uses into HH:MM. Anything else comes back
// as it is.
func clock(minutes string) *string {
	n, err := strconv.Atoi(minutes)
	if err != nil || n < 0 || n > 24*60 {
		return optional(minutes)
	}
	return domain.Ptr(fmt.Sprintf("%02d:%02d", n/60, n%60))
}

type contactPhoto struct {
	path   string
	status domain.PhotoStatus
}

// contactPhoto returns the photo of jid. Simultaneous calls for the same chat share one
// read, which goes on if the caller that started it leaves.
func (c *Conn) contactPhoto(ctx context.Context, cl waClient, jid types.JID, chat, other string) contactPhoto {
	v, _, _ := c.photoReads.Do(chat, func() (any, error) {
		readCtx, cancel := c.bg, context.CancelFunc(func() {})
		if deadline, ok := ctx.Deadline(); ok {
			readCtx, cancel = context.WithDeadline(c.bg, deadline)
		}
		defer cancel()
		return c.readPhoto(readCtx, cl, jid, chat, other), nil
	})
	return v.(contactPhoto)
}

// readPhoto downloads the photo of jid only when it is not the one already on disk. A photo
// that was taken down leaves the disk too.
func (c *Conn) readPhoto(ctx context.Context, cl waClient, jid types.JID, chat, other string) contactPhoto {
	failed := contactPhoto{status: domain.PhotoFailed}
	// A photo saved before the other address of the person was known.
	if other != "" {
		c.removePhoto(other)
	}
	dir := store.ProfilePhotoDir(c.mediaDir, chat)
	savedID, saved := savedPhoto(dir)
	info, err := pictureInfo(ctx, cl, jid, savedID)
	if err == nil && info == nil && saved != "" {
		if _, err := os.Stat(saved); err == nil {
			return contactPhoto{saved, domain.PhotoOK}
		}
		// Retention removed it meanwhile.
		info, err = pictureInfo(ctx, cl, jid, "")
	}
	switch {
	case errors.Is(err, whatsmeow.ErrProfilePictureNotSet):
		c.removePhoto(chat)
		return contactPhoto{status: domain.PhotoNone}
	case errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized):
		c.removePhoto(chat)
		return contactPhoto{status: domain.PhotoHidden}
	case err != nil:
		c.log.Warn("failed to read a profile photo", "error", err)
		return failed
	case info == nil:
		return failed
	}
	data, err := cl.DownloadPhoto(ctx, info.URL)
	if err == nil {
		saved, err = savePhoto(dir, info.ID, data)
	}
	if err != nil {
		c.log.Warn("failed to download a profile photo", "error", logx.WithoutPath(err))
		return failed
	}
	return contactPhoto{saved, domain.PhotoOK}
}

// pictureInfo returns nil when the photo is still the one with savedID. A community refuses
// the query of a group.
func pictureInfo(ctx context.Context, cl waClient, jid types.JID, savedID string) (*types.ProfilePictureInfo, error) {
	params := &whatsmeow.GetProfilePictureParams{ExistingID: savedID}
	info, err := cl.GetProfilePictureInfo(ctx, jid, params)
	if jid.Server == types.GroupServer && errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized) {
		params.IsCommunity = true
		return cl.GetProfilePictureInfo(ctx, jid, params)
	}
	return info, err
}

func (c *Conn) removePhoto(chat string) {
	if err := os.RemoveAll(store.ProfilePhotoDir(c.mediaDir, chat)); err != nil {
		c.log.Warn("failed to remove an old profile photo", "error", logx.WithoutPath(err))
	}
}

const photoExt = ".jpg"

// savedPhoto returns the id and the path of the photo in dir, or "" when there is none.
func savedPhoto(dir string) (id, path string) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", ""
	}
	for _, f := range files {
		if name := f.Name(); filepath.Ext(name) == photoExt {
			return name[:len(name)-len(photoExt)], filepath.Join(dir, name)
		}
	}
	return "", ""
}

// savePhoto writes a photo and removes the older ones in dir.
func savePhoto(dir, id string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, "download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	path := filepath.Join(dir, store.SanitizePathComponent(id)+photoExt)
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if old := filepath.Join(dir, f.Name()); old != path && filepath.Ext(old) == photoExt {
			if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		}
	}
	return path, nil
}

var photoTransport = mediaHTTPClient().Transport

// DownloadPhoto downloads a profile photo, which unlike other media is not encrypted.
func (r *realClient) DownloadPhoto(ctx context.Context, url string) ([]byte, error) {
	return downloadPhoto(ctx, photoTransport, url)
}

// downloadPhoto uses the transport alone: a client would follow redirects and put the URL,
// which gives access to the photo, in its errors.
func downloadPhoto(ctx context.Context, transport http.RoundTripper, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid photo URL")
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("download photo: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download photo: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPhotoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("download photo: %w", err)
	}
	if len(data) > maxPhotoBytes {
		return nil, errors.New("download photo: too large")
	}
	if kind := http.DetectContentType(data); kind != "image/jpeg" {
		return nil, fmt.Errorf("download photo: got %s, not a JPEG", kind)
	}
	return data, nil
}
