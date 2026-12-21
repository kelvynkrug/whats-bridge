package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/kelvynkrug/whats-bridge/internal/store"
)

// mediaRetryTimeout is how long a download waits for the phone to upload expired media
// again. The phone may be off, so it is short.
const mediaRetryTimeout = 30 * time.Second

// removeMediaFiles is the default of Deps.RemoveMediaFiles: the same removal retention
// uses, so a revoke finds the files where the media processor wrote them.
var removeMediaFiles = store.RemoveMediaFiles

// isExpired reports whether a download failed because the media left WhatsApp's servers.
func isExpired(err error) bool {
	return errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) || errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

// downloadAgain asks the phone to upload media that expired on the servers and downloads it
// from its new place. When the phone does not answer or no longer has the file it returns
// expired, the error of the first download, so the caller still sees expired media.
func (c *Conn) downloadAgain(ctx context.Context, cl waClient, messageID string, media whatsmeow.DownloadableMessage, expired error) ([]byte, error) {
	path, err := c.requestUpload(ctx, cl, messageID, media.GetMediaKey())
	if err != nil {
		c.log.Info("the phone did not upload expired media again", "id", messageID, "error", err)
		return nil, expired
	}
	fresh, ok := withDirectPath(media, path)
	if !ok {
		return nil, expired
	}
	return cl.Download(ctx, fresh)
}

// requestUpload asks the phone to upload the media of a message again and waits for its
// new direct path.
func (c *Conn) requestUpload(ctx context.Context, cl waClient, messageID string, mediaKey []byte) (string, error) {
	if len(mediaKey) == 0 {
		return "", errors.New("the message has no media key")
	}
	raw, err := c.store.GetRawJSON(messageID)
	if err != nil {
		return "", err
	}
	wm := c.decode(raw)
	if wm == nil {
		return "", ErrRawUnavailable
	}
	info := webMessageToEvent(wm, types.EmptyJID, cl.OwnJID()).Info

	answer := make(chan *events.MediaRetry, 1)
	c.mu.Lock()
	if _, busy := c.mediaRetries[info.ID]; busy {
		c.mu.Unlock()
		return "", errors.New("already waiting for the phone")
	}
	c.mediaRetries[info.ID] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.mediaRetries, info.ID)
		c.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, c.mediaRetryTimeout)
	defer cancel()
	if err := cl.SendMediaRetryReceipt(ctx, &info, mediaKey); err != nil {
		return "", fmt.Errorf("ask the phone: %w", err)
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case evt := <-answer:
		res, err := whatsmeow.DecryptMediaRetryNotification(evt, mediaKey)
		if err != nil {
			return "", err
		}
		if res.GetResult() != waMmsRetry.MediaRetryNotification_SUCCESS || res.GetDirectPath() == "" {
			return "", fmt.Errorf("the phone answered %s", res.GetResult())
		}
		return res.GetDirectPath(), nil
	}
}

// onMediaRetry hands the phone's answer to the download waiting for it, if any.
func (c *Conn) onMediaRetry(e *events.MediaRetry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.mediaRetries[e.MessageID]; ok {
		select {
		case ch <- e:
		default:
		}
	}
}

// withDirectPath copies a media message with another direct path.
func withDirectPath(media whatsmeow.DownloadableMessage, path string) (whatsmeow.DownloadableMessage, bool) {
	msg, ok := media.(proto.Message)
	if !ok {
		return nil, false
	}
	clone := proto.Clone(msg)
	field := clone.ProtoReflect().Descriptor().Fields().ByName("directPath")
	if field == nil {
		return nil, false
	}
	clone.ProtoReflect().Set(field, protoreflect.ValueOfString(path))
	out, ok := clone.(whatsmeow.DownloadableMessage)
	return out, ok
}
