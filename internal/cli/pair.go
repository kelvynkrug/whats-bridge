package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
	"github.com/kelvynkrug/whats-bridge/internal/phone"
)

// pairPollInterval is how often pair polls GET /session.
var pairPollInterval = time.Second

// pairPhoneTimeout is the default wait with -phone: typing a code takes longer than a scan,
// and each pairing round lasts under three minutes.
const pairPhoneTimeout = 10 * time.Minute

// pairRoundEnds are the lastError texts of a pairing round that ran out without a scan or a
// code. The daemon starts the next round by itself, so pair keeps waiting.
var pairRoundEnds = map[string]bool{"timeout": true, "connection closed": true}

func (a *app) cmdPair(args []string) error {
	fs := a.newFlagSet("pair", "pair [-phone +5511999998888] [-yes] [-timeout 3m]")
	yes := fs.Bool("yes", false, "unlink a connected device without asking")
	timeout := fs.Duration("timeout", 3*time.Minute, "how long to wait for the scan (10m with -phone)")
	phoneNumber := fs.String("phone", "", "link by typing a code on the phone instead of scanning a QR: the account number with country code")
	if err := fs.parse(args, false); err != nil {
		return err
	}
	timeoutSet := false
	fs.Visit(func(f *flag.Flag) { timeoutSet = timeoutSet || f.Name == "timeout" })
	if *phoneNumber != "" && !timeoutSet {
		*timeout = pairPhoneTimeout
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
			a.warn("this UNLINKS the connected device (%s) from WhatsApp and needs a new pairing", describeMe(s))
		} else {
			a.warn("this erases the stored session and needs a new pairing")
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
	return a.waitPairing(ctx, c, !repair, *timeout, strings.TrimSpace(*phoneNumber))
}

// waitPairing polls GET /session until the device is linked, printing each new QR code,
// or with a phone number the pairing code of each pairing round. A round that runs out
// is not the end: the next one brings a new QR or code. acceptOpen tells whether an
// "open" state before any QR already counts as paired.
func (a *app) waitPairing(ctx context.Context, c *daemonClient, acceptOpen bool, timeout time.Duration, phoneNumber string) error {
	deadline := time.Now().Add(timeout)
	lastQR, lastCode := "", ""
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
			if phoneNumber != "" {
				if err := a.showPairCode(ctx, c, s, phoneNumber, &lastCode); err != nil {
					return err
				}
				break
			}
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
			if acceptOpen && s.LastError != nil && !pairRoundEnds[*s.LastError] {
				return fmt.Errorf("pairing stopped: %s", *s.LastError)
			}
		}
		if time.Now().After(deadline) {
			if phoneNumber != "" {
				return fmt.Errorf("the code was not entered in %s; run 'whats-bridge pair -phone' again", timeout)
			}
			return fmt.Errorf("no scan in %s; run 'whats-bridge pair' again", timeout)
		}
		select {
		case <-ctx.Done():
			return silentError{}
		case <-time.After(pairPollInterval):
		}
	}
}

// showPairCode prints the pairing code of the current round, asking the daemon for one
// once the round shows a QR (the login socket is up) and has no code yet. A round that
// ended between the poll and the request is not an error: the next round gets a code.
func (a *app) showPairCode(ctx context.Context, c *daemonClient, s *domain.SessionState, phoneNumber string, lastCode *string) error {
	code := ""
	switch {
	case s.PairingCode != nil:
		code = *s.PairingCode
	case s.QRDataURL != nil:
		got, err := c.pairCode(ctx, phoneNumber)
		var apiErr *apiError
		if errors.As(err, &apiErr) && apiErr.Code == "NOT_PAIRING" {
			return nil
		}
		if err != nil {
			return fmt.Errorf("could not get a pairing code: %w", err)
		}
		code = got
	}
	if code == "" || code == *lastCode {
		return nil
	}
	*lastCode = code
	a.say("Pairing code: %s", code)
	a.say("On your phone: WhatsApp > Linked devices > Link a device > Link with phone number instead, and type it.")
	a.say("The code lasts a few minutes; waiting for it (Ctrl+C to quit)...")
	return nil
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
