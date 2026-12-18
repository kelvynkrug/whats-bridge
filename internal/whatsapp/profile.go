package whatsapp

import (
	"context"
	"fmt"

	"go.mau.fi/whatsmeow/types"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Profile returns the account's own name, about text and whether it has a photo, as
// WhatsApp shows them to contacts. The name is the one in the device store.
func (c *Conn) Profile(ctx context.Context) (domain.ProfileSnapshot, error) {
	cl, err := c.requireClient()
	if err != nil {
		return domain.ProfileSnapshot{}, err
	}
	var snap domain.ProfileSnapshot
	if name := cl.PushName(); name != "" {
		snap.Name = domain.Ptr(name)
	}
	own := cl.OwnJID()
	if own.IsEmpty() {
		return snap, ErrNotConnected
	}
	infos, err := cl.GetUserInfo(ctx, []types.JID{own})
	if err != nil {
		return snap, fmt.Errorf("get own profile: %w", err)
	}
	for _, info := range infos {
		if info.Status != "" {
			snap.About = domain.Ptr(info.Status)
		}
		snap.HasPhoto = info.PictureID != ""
	}
	return snap, nil
}

// SetProfileName changes the account's own name.
func (c *Conn) SetProfileName(ctx context.Context, name string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	return cl.SetPushName(ctx, name)
}

// SetProfileAbout changes the account's about text.
func (c *Conn) SetProfileAbout(ctx context.Context, about string) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	return cl.SetAbout(ctx, about)
}

// SetProfilePhoto replaces the account's photo with a JPEG. With no target, the picture
// query applies to the account itself.
func (c *Conn) SetProfilePhoto(ctx context.Context, jpeg []byte) error {
	cl, err := c.requireClient()
	if err != nil {
		return err
	}
	_, err = cl.SetGroupPhoto(ctx, types.EmptyJID, jpeg)
	return err
}
