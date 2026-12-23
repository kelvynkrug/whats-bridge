package whatsapp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/types"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Every connection copies the names of the session store into contacts, so a forgotten
// person must be out of both.
func TestForgottenContactDoesNotComeBackOnTheNextConnection(t *testing.T) {
	h := newHarness(t, 7)
	pn, lid, other := jid("5551999990011@s.whatsapp.net"), jid("111111111111122@lid"), jid("5551999990012@s.whatsapp.net")
	h.client.lids[lid] = pn
	h.client.names = map[types.JID]string{pn: "Carla", lid: "Carla", other: "Rui"}
	h.client.savedNames = map[types.JID]string{pn: "Carla da Agenda", other: "Rui da Agenda"}

	if err := h.c.ForgetContact(context.Background(), pn.String(), lid.String()); err != nil {
		t.Fatal(err)
	}
	h.client.emit(&connectedEvent)
	waitFor(t, "the other contact", func() bool {
		h.store.mu.Lock()
		defer h.store.mu.Unlock()
		return h.store.contacts[other.String()] != nil
	})
	h.store.mu.Lock()
	defer h.store.mu.Unlock()
	if h.store.contacts[pn.String()] != nil || h.store.contacts[lid.String()] != nil {
		t.Error("the forgotten contact came back")
	}
}

func TestForgetContactNeedsThePairedSession(t *testing.T) {
	h := newHarness(t, 7)
	h.client.session = false
	if err := h.c.ForgetContact(context.Background(), "1@lid"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
}

func TestForgetContactNamesInTheRealSessionStore(t *testing.T) {
	ctx := context.Background()
	container, err := openSessionStore(ctx, filepath.Join(t.TempDir(), "session.db"), waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Close() })
	device, own := container.NewDevice(), jid("5551999990000:1@s.whatsapp.net")
	device.ID = &own
	device.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64),
		AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
	if err := device.Save(ctx); err != nil {
		t.Fatal(err)
	}
	cl := &realClient{Client: whatsmeow.NewClient(device, waLog.Noop)}
	person, other, unknown := jid("5551999990011@s.whatsapp.net"), jid("111111111111122@lid"), jid("5551999990013@s.whatsapp.net")
	for _, j := range []types.JID{person, other} {
		_, _, pushErr := cl.Store.Contacts.PutPushName(ctx, j, "Carla")
		_, _, businessErr := cl.Store.Contacts.PutBusinessName(ctx, j, "Padaria da Carla")
		if err := errors.Join(pushErr, businessErr, cl.Store.Contacts.PutContactName(ctx, j, "Carla", "Carla da Agenda")); err != nil {
			t.Fatal(err)
		}
	}

	if err := cl.ForgetContactNames(ctx, []types.JID{person, unknown}); err != nil {
		t.Fatal(err)
	}
	// A second client reads the file, not what the first one keeps in memory.
	saved, err := container.GetFirstDevice(ctx)
	if err != nil {
		t.Fatal(err)
	}
	all, err := saved.Contacts.GetAllContacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c := all[person]; c.PushName+c.BusinessName+c.FirstName+c.FullName != "" {
		t.Errorf("names left: %+v", c)
	}
	if _, ok := all[unknown]; ok {
		t.Error("a contact nobody knew was created")
	}
	if c := all[other]; c.PushName != "Carla" || c.FullName != "Carla da Agenda" {
		t.Errorf("the other contact changed: %+v", c)
	}
}
