package send

import (
	"context"
	"crypto/rand"
	"math"
	"math/big"
	"time"
	"unicode/utf8"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// Timing of the human-like send. This is not an anti-ban measure: it makes the message
// feel natural to the recipient and gives a window for a cancel to land before sending.
const (
	readMinMs         = 1500
	readMaxMs         = 4000
	charsPerSecond    = 5
	typeJitterSigma   = 0.25
	typeMinMs         = 200
	typeMaxMs         = 20_000
	pauseMinMs        = 3000
	pauseMaxMs        = 5500
	presenceRefreshMs = int64(8000)

	// NetworkPerBubbleMs is the measured round trip of one message send (about 2.6s per
	// bubble). It is added to the ETA only, never waited on purpose.
	NetworkPerBubbleMs = 2600
)

// numberEpsilon is JavaScript's Number.EPSILON, used to avoid log(0).
const numberEpsilon = 2.220446049250313e-16

// mulberry32 is the deterministic PRNG used when a seed is given. It reproduces the
// JavaScript implementation bit for bit with uint32 arithmetic.
func mulberry32(seed uint32) func() float64 {
	a := seed
	return func() float64 {
		a += 0x6d2b79f5
		t := (a ^ (a >> 15)) * (1 | a)
		t = (t + (t^(t>>7))*(61|t)) ^ t
		return float64(t^(t>>14)) / 4294967296
	}
}

// cryptoRng returns a cryptographically strong number in [0, 1), with the same
// granularity as the original (one in a billion).
func cryptoRng() float64 {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000_000))
	if err != nil {
		panic("send: crypto/rand failed: " + err.Error())
	}
	return float64(n.Int64()) / 1_000_000_000
}

// standardNormal draws from N(0, 1) with the Box-Muller transform.
func standardNormal(rng func() float64) float64 {
	u1 := math.Max(rng(), numberEpsilon)
	u2 := rng()
	return math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
}

// lognormalJitter is a log-normal multiplier (mean close to 1 for a small sigma).
func lognormalJitter(rng func() float64, sigma float64) float64 {
	return math.Exp(sigma * standardNormal(rng))
}

// jsRound rounds like JavaScript's Math.round: halves go toward positive infinity.
func jsRound(x float64) int64 {
	f := math.Floor(x)
	if x-f >= 0.5 {
		f++
	}
	return int64(f)
}

// PlanDelay builds the human-like timing for the bubbles with cryptographically strong
// randomness.
func PlanDelay(bubbles []string) domain.DelayPlan {
	return planDelayWith(bubbles, cryptoRng, pauseMinMs, pauseMaxMs)
}

// PlanDelaySeeded builds a deterministic plan from seed. The seed is reduced modulo 2^32
// like JavaScript's seed >>> 0, so the same seed gives the same plan as the original implementation.
func PlanDelaySeeded(bubbles []string, seed int64) domain.DelayPlan {
	return planDelayWith(bubbles, mulberry32(uint32(seed)), pauseMinMs, pauseMaxMs)
}

func planDelayWith(bubbles []string, rng func() float64, pauseMin, pauseMax float64) domain.DelayPlan {
	readMs := jsRound(readMinMs + rng()*(readMaxMs-readMinMs))
	planned := readMs
	out := make([]domain.DelayBubble, 0, len(bubbles))
	for i, text := range bubbles {
		chars := float64(utf8.RuneCountInString(text))
		baseTypeMs := (chars / charsPerSecond) * 1000
		jitter := lognormalJitter(rng, typeJitterSigma)
		typeMs := min(int64(typeMaxMs), max(int64(typeMinMs), jsRound(baseTypeMs*jitter)))
		var pauseAfterMs int64
		if i != len(bubbles)-1 {
			pauseAfterMs = jsRound(pauseMin + rng()*(pauseMax-pauseMin))
		}
		out = append(out, domain.DelayBubble{Text: text, TypeMs: typeMs, PauseAfterMs: pauseAfterMs})
		planned += typeMs + pauseAfterMs
	}
	return domain.DelayPlan{
		ReadMs:     readMs,
		Bubbles:    out,
		TotalMs:    planned + int64(len(out))*NetworkPerBubbleMs,
		Compressed: false,
	}
}

// CompressPlan scales a plan down proportionally to fit maxMs, never touching the text.
// The network latency is a fixed cost, so it leaves the budget before compressing.
// Floors (not rounding) keep the sum within the budget; the minimums (100ms per bubble,
// 500ms of reading) may still exceed it in pathological plans, and then the ETA reports
// the honest value. A plan already within maxMs is returned unchanged.
func CompressPlan(plan domain.DelayPlan, maxMs int64) domain.DelayPlan {
	if plan.TotalMs <= maxMs || plan.TotalMs == 0 {
		return plan
	}
	networkMs := int64(len(plan.Bubbles)) * NetworkPerBubbleMs
	budgetMs := max(int64(1000), maxMs-networkMs)
	plannedBefore := plan.TotalMs - networkMs
	ratio := 1.0
	if plannedBefore > 0 {
		ratio = float64(budgetMs) / float64(plannedBefore)
	}
	out := make([]domain.DelayBubble, 0, len(plan.Bubbles))
	readMs := max(int64(500), int64(math.Floor(float64(plan.ReadMs)*ratio)))
	planned := readMs
	for _, b := range plan.Bubbles {
		nb := domain.DelayBubble{
			Text:         b.Text,
			TypeMs:       max(int64(100), int64(math.Floor(float64(b.TypeMs)*ratio))),
			PauseAfterMs: int64(math.Floor(float64(b.PauseAfterMs) * ratio)),
		}
		out = append(out, nb)
		planned += nb.TypeMs + nb.PauseAfterMs
	}
	return domain.DelayPlan{
		ReadMs:     readMs,
		Bubbles:    out,
		TotalMs:    planned + int64(len(out))*NetworkPerBubbleMs,
		Compressed: true,
	}
}

// Presence is the chat state emitted while a plan runs. "available" is never used:
// marking the account online stops the phone from notifying.
type Presence string

// Presence states emitted by ExecutePlan.
const (
	PresenceComposing Presence = "composing"
	PresencePaused    Presence = "paused"
)

// PlanIO is what ExecutePlan needs from the connection. The callbacks carry their own
// context; ExecutePlan never passes its ctx to them.
type PlanIO struct {
	// Presence emits a chat state to the recipient.
	Presence func(p Presence) error
	// Send sends one bubble and returns the message ID.
	Send func(text string) (string, error)
	// ShouldAbort is checked before every bubble and after every wait slice. Nil means
	// never abort.
	ShouldAbort func() bool
	// After replaces time.After, for tests. Nil uses time.After.
	After func(d time.Duration) <-chan time.Time
}

func (io PlanIO) aborted(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	return io.ShouldAbort != nil && io.ShouldAbort()
}

func (io PlanIO) after(d time.Duration) <-chan time.Time {
	if io.After != nil {
		return io.After(d)
	}
	return time.After(d)
}

// waitWithPresence waits totalMs in slices of up to 8s, emitting the presence before the
// first slice and between slices (it expires on WhatsApp) and checking for abort after
// each slice. Context cancellation interrupts the current slice immediately.
func waitWithPresence(ctx context.Context, totalMs int64, p Presence, io PlanIO) (bool, error) {
	if io.aborted(ctx) {
		return true, nil
	}
	if err := io.Presence(p); err != nil {
		return false, err
	}
	remaining := totalMs
	for remaining > 0 {
		chunk := min(presenceRefreshMs, remaining)
		select {
		case <-io.after(time.Duration(chunk) * time.Millisecond):
		case <-ctx.Done():
			return true, nil
		}
		remaining -= chunk
		if io.aborted(ctx) {
			return true, nil
		}
		if remaining > 0 {
			if err := io.Presence(p); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// ExecutePlan runs the plan: "composing" while reading and before each bubble, "paused"
// between bubbles, at the end and on abort. It returns the IDs of the bubbles already
// sent (never nil). An abort, through ShouldAbort or the cancellation of ctx, stops before
// the next bubble and returns the IDs sent so far with a nil error; callers tell the two
// apart with ctx.Err(). An error from Presence or Send stops the plan and is returned with
// the IDs sent before it.
func ExecutePlan(ctx context.Context, plan domain.DelayPlan, io PlanIO) ([]string, error) {
	sent := []string{}
	stop := func() ([]string, error) {
		return sent, io.Presence(PresencePaused)
	}

	aborted, err := waitWithPresence(ctx, plan.ReadMs, PresenceComposing, io)
	if err != nil {
		return sent, err
	}
	if aborted {
		return stop()
	}

	for _, b := range plan.Bubbles {
		if io.aborted(ctx) {
			return stop()
		}
		aborted, err := waitWithPresence(ctx, b.TypeMs, PresenceComposing, io)
		if err != nil {
			return sent, err
		}
		if aborted {
			return stop()
		}
		id, err := io.Send(b.Text)
		if err != nil {
			return sent, err
		}
		sent = append(sent, id)

		if b.PauseAfterMs > 0 {
			aborted, err := waitWithPresence(ctx, b.PauseAfterMs, PresencePaused, io)
			if err != nil {
				return sent, err
			}
			if aborted {
				return stop()
			}
		}
	}
	return stop()
}
