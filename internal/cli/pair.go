package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
)

// pairPollInterval is how often pair polls GET /session.
var pairPollInterval = time.Second

func (a *app) cmdPair(args []string) error {
	fs := a.newFlagSet("pair", "pair [-yes] [-timeout 3m]")
	yes := fs.Bool("yes", false, "unlink a connected device without asking")
	timeout := fs.Duration("timeout", 3*time.Minute, "how long to wait for the scan")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	inst, err := resolveInstance()
	if err != nil {
		return err
	}
	token, err := inst.token()
	if err != nil {
		return err
	}
	ctx, cancel := signalContext()
	defer cancel()
	c := a.client(inst, token)
	if _, err := c.health(ctx); err != nil {
		return errors.New("the daemon is not running, run: whats-bridge start")
	}
	s, err := c.session(ctx)
	if err != nil {
		return err
	}

	repair := s.State == domain.SessionOpen || s.State == domain.SessionClose
	if repair {
		if s.State == domain.SessionOpen {
			a.warn("this UNLINKS the connected device (%s) from WhatsApp and needs a new QR scan", describeMe(s))
		} else {
			a.warn("this erases the stored session and needs a new QR scan")
		}
		if !*yes {
			if !a.isTTY() {
				return usageError{msg: "no interactive terminal: confirm with 'whats-bridge pair -yes'"}
			}
			if !a.confirm("continue?") {
				a.say("cancelled")
				return nil
			}
		}
		if err := c.pair(ctx); err != nil {
			return err
		}
	}
	return a.waitPairing(ctx, c, !repair, *timeout)
}

// waitPairing polls GET /session, printing each new QR code, until the device is linked.
// acceptOpen tells whether an "open" state before any QR already counts as paired.
func (a *app) waitPairing(ctx context.Context, c *daemonClient, acceptOpen bool, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	lastQR := ""
	for {
		s, err := c.session(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return silentError{}
			}
			return err
		}
		switch s.State {
		case domain.SessionPairing:
			acceptOpen = true
			if s.QRDataURL != nil && *s.QRDataURL != lastQR {
				lastQR = *s.QRDataURL
				if err := a.printQR(lastQR); err != nil {
					return err
				}
			}
		case domain.SessionOpen:
			if acceptOpen {
				a.ok("paired: %s", describeMe(s))
				return nil
			}
		case domain.SessionClose:
			if acceptOpen && s.LastError != nil {
				return fmt.Errorf("pairing stopped: %s", *s.LastError)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no scan in %s; run 'whats-bridge pair' again", timeout)
		}
		select {
		case <-ctx.Done():
			return silentError{}
		case <-time.After(pairPollInterval):
		}
	}
}

func (a *app) printQR(dataURL string) error {
	bits, err := qrModules(dataURL)
	if err != nil {
		return fmt.Errorf("could not read the QR code: %w (the dashboard shows it too: whats-bridge open)", err)
	}
	if a.outTTY() {
		fmt.Fprint(a.stdout, "\033[H\033[2J")
	}
	fmt.Fprint(a.stdout, renderQR(bits))
	a.say("Scan it on your phone: WhatsApp > Linked devices > Link a device.")
	a.say("The code refreshes on its own; waiting for the scan (Ctrl+C to quit)...")
	return nil
}

func describeMe(s *domain.SessionState) string {
	if s.Me == nil {
		return "unknown account"
	}
	who := phone.Mask(s.Me.JID)
	if s.Me.Name != nil && *s.Me.Name != "" {
		return *s.Me.Name + " (" + who + ")"
	}
	return who
}
