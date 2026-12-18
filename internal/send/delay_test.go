package send

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// defaultMaxDelayMs is the default of WA_SEND_MAX_DELAY_MS.
const defaultMaxDelayMs = 45_000

// plannedMs is what the plan actually waits, without the estimated network latency.
func plannedMs(p domain.DelayPlan) int64 {
	total := p.ReadMs
	for _, b := range p.Bubbles {
		total += b.TypeMs + b.PauseAfterMs
	}
	return total
}

func bubbleTexts(p domain.DelayPlan) []string {
	out := []string{}
	for _, b := range p.Bubbles {
		out = append(out, b.Text)
	}
	return out
}

func TestMulberry32MatchesJavaScript(t *testing.T) {
	// Values computed with the original JavaScript mulberry32.
	rng := mulberry32(42)
	want := []float64{0.6011037519201636, 0.44829055899754167, 0.8524657934904099}
	for i, w := range want {
		if got := rng(); got != w {
			t.Errorf("draw %d = %v, want %v", i, got, w)
		}
	}
}

func TestPlanDelaySameSeedSamePlanDifferentSeedsVary(t *testing.T) {
	bubbles := []string{"Oi.", "Tudo bem com você?", "Queria marcar aquele café."}
	if !reflect.DeepEqual(PlanDelaySeeded(bubbles, 42), PlanDelaySeeded(bubbles, 42)) {
		t.Error("same seed must give the same plan")
	}
	if reflect.DeepEqual(PlanDelaySeeded(bubbles, 1), PlanDelaySeeded(bubbles, 2)) {
		t.Error("different seeds must vary")
	}
}

func TestPlanDelayKeepsTextAndIsNotCompressed(t *testing.T) {
	bubbles := []string{"Oi.", "Tudo bem? 😀", "```\ncodigo\n```"}
	plan := PlanDelaySeeded(bubbles, 7)
	if !reflect.DeepEqual(bubbleTexts(plan), bubbles) {
		t.Errorf("texts changed: %q", bubbleTexts(plan))
	}
	if plan.Compressed {
		t.Error("must not be compressed")
	}
}

func TestPlanDelayStaysWithinDocumentedRanges(t *testing.T) {
	bubbles := []string{"Oi.", "Tudo bem?", "Me conta como foi a viagem, quero saber de tudo.", "Beijo!"}
	for seed := int64(1); seed <= 300; seed++ {
		plan := PlanDelaySeeded(bubbles, seed)
		if plan.ReadMs < 1500 || plan.ReadMs > 4000 {
			t.Errorf("readMs %d (seed %d)", plan.ReadMs, seed)
		}
		for i, b := range plan.Bubbles {
			if b.TypeMs < 200 || b.TypeMs > 20_000 {
				t.Errorf("typeMs %d (seed %d)", b.TypeMs, seed)
			}
			if i == len(plan.Bubbles)-1 {
				if b.PauseAfterMs != 0 {
					t.Errorf("last bubble has a pause (seed %d)", seed)
				}
			} else if b.PauseAfterMs < 3000 || b.PauseAfterMs > 5500 {
				t.Errorf("pauseAfterMs %d (seed %d)", b.PauseAfterMs, seed)
			}
		}
	}
}

func TestPlanDelayTypingCountsCodePoints(t *testing.T) {
	for _, seed := range []int64{1, 2, 3, 99} {
		emoji := PlanDelaySeeded([]string{strings.Repeat("😀", 20)}, seed).Bubbles[0].TypeMs
		letters := PlanDelaySeeded([]string{strings.Repeat("a", 20)}, seed).Bubbles[0].TypeMs
		double := PlanDelaySeeded([]string{strings.Repeat("a", 40)}, seed).Bubbles[0].TypeMs
		if emoji != letters {
			t.Errorf("20 emoji (%d) must type like 20 letters (%d)", emoji, letters)
		}
		if emoji == double {
			t.Errorf("20 emoji must not type like 40 letters (seed %d)", seed)
		}
	}
}

func TestPlanDelayCapsTypingAt20s(t *testing.T) {
	for seed := int64(1); seed <= 50; seed++ {
		if got := PlanDelaySeeded([]string{strings.Repeat("a", 1000)}, seed).Bubbles[0].TypeMs; got != 20_000 {
			t.Errorf("typeMs %d (seed %d)", got, seed)
		}
	}
}

func TestPlanDelayJitterAroundFiveCharsPerSecond(t *testing.T) {
	base := float64(50) / 5 * 1000
	times := make([]int64, 300)
	distinct := map[int64]bool{}
	for i := range times {
		times[i] = PlanDelaySeeded([]string{strings.Repeat("a", 50)}, int64(i+1)).Bubbles[0].TypeMs
		distinct[times[i]] = true
		if float64(times[i]) <= base*0.3 || float64(times[i]) >= base*3.4 {
			t.Errorf("typeMs %d out of range", times[i])
		}
	}
	if len(distinct) <= 50 {
		t.Errorf("only %d distinct times", len(distinct))
	}
	sort.Slice(times, func(a, b int) bool { return times[a] < times[b] })
	median := float64(times[150])
	if median <= base*0.85 || median >= base*1.15 {
		t.Errorf("median %v far from %v", median, base)
	}
}

func TestPlanDelayETAIncludesFixedLatencyPerBubble(t *testing.T) {
	one := PlanDelaySeeded([]string{"Oi."}, 5)
	three := PlanDelaySeeded([]string{"Oi.", "Tudo bem?", "Beijo."}, 5)
	netOne := one.TotalMs - plannedMs(one)
	netThree := three.TotalMs - plannedMs(three)
	if netOne <= 0 {
		t.Error("ETA cannot be only the planned waits")
	}
	if netThree != netOne*3 {
		t.Errorf("latency %d, want %d", netThree, netOne*3)
	}
}

func TestPlanDelayWithoutBubblesIsOnlyReading(t *testing.T) {
	plan := PlanDelaySeeded([]string{}, 3)
	if plan.Bubbles == nil || len(plan.Bubbles) != 0 {
		t.Errorf("bubbles must be an empty slice: %#v", plan.Bubbles)
	}
	if plan.TotalMs != plan.ReadMs {
		t.Errorf("total %d, read %d", plan.TotalMs, plan.ReadMs)
	}
}

func TestPlanDelayWithoutSeedUsesStrongRandomnessInRange(t *testing.T) {
	for i := 0; i < 50; i++ {
		plan := PlanDelay([]string{"Oi.", "Tudo bem?"})
		if plan.ReadMs < 1500 || plan.ReadMs > 4000 {
			t.Errorf("readMs %d", plan.ReadMs)
		}
		if plan.Bubbles[0].PauseAfterMs < 800 {
			t.Errorf("pause %d", plan.Bubbles[0].PauseAfterMs)
		}
		if plan.Bubbles[1].PauseAfterMs != 0 {
			t.Error("last pause must be 0")
		}
	}
}

func TestCompressPlanWithinCapIsUnchanged(t *testing.T) {
	plan := PlanDelaySeeded([]string{"Oi.", "Tudo bem?"}, 11)
	if plan.TotalMs > defaultMaxDelayMs {
		t.Fatal("fixture must fit the cap")
	}
	if !reflect.DeepEqual(CompressPlan(plan, defaultMaxDelayMs), plan) {
		t.Error("plan within the cap must be returned unchanged")
	}
}

func TestCompressPlanAboveCapFitsWithoutTouchingText(t *testing.T) {
	bubbles := []string{strings.Repeat("a", 400), strings.Repeat("b", 300), strings.Repeat("c", 200), strings.Repeat("d", 150) + " 😀"}
	for seed := int64(1); seed <= 100; seed++ {
		plan := PlanDelaySeeded(bubbles, seed)
		if plan.TotalMs <= defaultMaxDelayMs {
			t.Fatal("fixture must exceed the cap")
		}
		c := CompressPlan(plan, defaultMaxDelayMs)
		if c.TotalMs > defaultMaxDelayMs {
			t.Errorf("total %d > cap (seed %d)", c.TotalMs, seed)
		}
		if !c.Compressed {
			t.Error("must be marked compressed")
		}
		if !reflect.DeepEqual(bubbleTexts(c), bubbles) {
			t.Error("texts changed")
		}
		if c.ReadMs < 500 {
			t.Errorf("readMs %d", c.ReadMs)
		}
		for _, b := range c.Bubbles {
			if b.TypeMs < 100 {
				t.Errorf("typeMs %d", b.TypeMs)
			}
		}
		if c.Bubbles[len(c.Bubbles)-1].PauseAfterMs != 0 {
			t.Error("last pause must be 0")
		}
	}
}

func TestCompressPlanIsProportional(t *testing.T) {
	plan := PlanDelaySeeded([]string{strings.Repeat("a", 40), strings.Repeat("b", 80)}, 21)
	c := CompressPlan(plan, 20_000)
	if !c.Compressed {
		t.Fatal("must be compressed")
	}
	a0, b0, a1, b1 := plan.Bubbles[0], plan.Bubbles[1], c.Bubbles[0], c.Bubbles[1]
	if a1.TypeMs >= a0.TypeMs || b1.TypeMs >= b0.TypeMs {
		t.Error("typing must shrink")
	}
	before := float64(b0.TypeMs) / float64(a0.TypeMs)
	after := float64(b1.TypeMs) / float64(a1.TypeMs)
	if math.Abs(before-after)/before >= 0.01 {
		t.Errorf("ratio changed from %v to %v", before, after)
	}
}

func TestCompressPlanCapBelowNetworkLatencyKeepsTextAndHonestETA(t *testing.T) {
	bubbles := []string{"Um texto qualquer.", "Outro texto.", "Mais um.", "Fim."}
	plan := PlanDelaySeeded(bubbles, 4)
	c := CompressPlan(plan, 1000)
	if !reflect.DeepEqual(bubbleTexts(c), bubbles) {
		t.Error("texts changed")
	}
	if c.TotalMs >= plan.TotalMs {
		t.Error("total must shrink")
	}
	if c.TotalMs < plannedMs(c) {
		t.Error("ETA must never be less than the real wait")
	}
}

// fakeClock advances virtual time instantly on every After call.
type fakeClock struct {
	mu  sync.Mutex
	now time.Duration
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.now += d
	c.mu.Unlock()
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func (c *fakeClock) elapsedMs() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now.Milliseconds()
}

type abortState struct {
	sent      int
	elapsedMs int64
}

// run executes the plan on a fake clock, recording presence, sends and ShouldAbort
// calls in order.
func run(t *testing.T, plan domain.DelayPlan, abort func(abortState) bool) ([]string, []string) {
	t.Helper()
	if abort == nil {
		abort = func(abortState) bool { return false }
	}
	clock := &fakeClock{}
	var events []string
	sent := 0
	ids, err := ExecutePlan(context.Background(), plan, PlanIO{
		Presence: func(p Presence) error {
			events = append(events, string(p))
			return nil
		},
		Send: func(text string) (string, error) {
			sent++
			events = append(events, "send:"+text)
			return fmt.Sprintf("id-%d", sent), nil
		},
		ShouldAbort: func() bool {
			events = append(events, "abort?")
			return abort(abortState{sent: sent, elapsedMs: clock.elapsedMs()})
		},
		After: clock.After,
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids, events
}

func withoutChecks(events []string) []string {
	out := []string{}
	for _, e := range events {
		if e != "abort?" {
			out = append(out, e)
		}
	}
	return out
}

func manualPlan(readMs int64, bubbles ...domain.DelayBubble) domain.DelayPlan {
	return domain.DelayPlan{ReadMs: readMs, Bubbles: bubbles}
}

func assertEvents(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events\n got %q\nwant %q", got, want)
	}
}

func TestExecutePlanPresenceSequence(t *testing.T) {
	ids, events := run(t, manualPlan(1000,
		domain.DelayBubble{Text: "Oi.", TypeMs: 1000, PauseAfterMs: 1000},
		domain.DelayBubble{Text: "Tudo bem?", TypeMs: 1500},
	), nil)
	if !reflect.DeepEqual(ids, []string{"id-1", "id-2"}) {
		t.Errorf("ids %q", ids)
	}
	assertEvents(t, withoutChecks(events), []string{
		"composing", "composing", "send:Oi.", "paused", "composing", "send:Tudo bem?", "paused",
	})
}

func TestExecutePlanLongWaitRefreshesPresenceEvery8s(t *testing.T) {
	_, events := run(t, manualPlan(20_000,
		domain.DelayBubble{Text: "um", TypeMs: 100, PauseAfterMs: 17_000},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
	), nil)
	assertEvents(t, withoutChecks(events), []string{
		"composing", "composing", "composing", // reading: 0s, 8s, 16s
		"composing", "send:um",
		"paused", "paused", "paused", // pause: 0s, 8s, 16s
		"composing", "send:dois", "paused",
	})
}

func TestExecutePlanChecksAbortBeforeEveryBubble(t *testing.T) {
	_, events := run(t, manualPlan(1000,
		domain.DelayBubble{Text: "um", TypeMs: 100},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
		domain.DelayBubble{Text: "três", TypeMs: 100},
	), nil)
	previous := -1
	for i, e := range events {
		if !strings.HasPrefix(e, "send:") {
			continue
		}
		checks := 0
		for _, x := range events[previous+1 : i] {
			if x == "abort?" {
				checks++
			}
		}
		if checks < 1 {
			t.Errorf("no ShouldAbort call before %s", e)
		}
		previous = i
	}
}

func TestExecutePlanAbortedBeforeStartSendsNothing(t *testing.T) {
	ids, events := run(t, manualPlan(1000, domain.DelayBubble{Text: "um", TypeMs: 100}), func(abortState) bool { return true })
	if len(ids) != 0 || ids == nil {
		t.Errorf("ids %#v", ids)
	}
	assertEvents(t, withoutChecks(events), []string{"paused"})
}

func TestExecutePlanAbortedWhileReadingSendsNothing(t *testing.T) {
	ids, events := run(t, manualPlan(20_000, domain.DelayBubble{Text: "um", TypeMs: 100}),
		func(s abortState) bool { return s.elapsedMs >= 5000 })
	if len(ids) != 0 {
		t.Errorf("ids %q", ids)
	}
	assertEvents(t, withoutChecks(events), []string{"composing", "paused"})
}

func TestExecutePlanAbortedWhileTypingDoesNotSendCurrentBubble(t *testing.T) {
	ids, events := run(t, manualPlan(100,
		domain.DelayBubble{Text: "um", TypeMs: 20_000},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
	), func(s abortState) bool { return s.elapsedMs >= 5000 })
	if len(ids) != 0 {
		t.Errorf("ids %q", ids)
	}
	assertEvents(t, withoutChecks(events), []string{"composing", "composing", "paused"})
}

func TestExecutePlanCancelledRightAfterFirstBubble(t *testing.T) {
	ids, events := run(t, manualPlan(1000,
		domain.DelayBubble{Text: "um", TypeMs: 100},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
	), func(s abortState) bool { return s.sent >= 1 })
	if !reflect.DeepEqual(ids, []string{"id-1"}) {
		t.Errorf("ids %q", ids)
	}
	assertEvents(t, withoutChecks(events), []string{"composing", "composing", "send:um", "paused"})
}

func TestExecutePlanCancelledDuringPauseStopsBeforeNextBubble(t *testing.T) {
	// The fake clock jumps a whole slice at once, so the abort lands at the end of the
	// pause (3100ms), before the second bubble, like the original's 100ms ticks.
	ids, events := run(t, manualPlan(1000,
		domain.DelayBubble{Text: "um", TypeMs: 100, PauseAfterMs: 2000},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
	), func(s abortState) bool { return s.elapsedMs >= 1500 })
	if !reflect.DeepEqual(ids, []string{"id-1"}) {
		t.Errorf("ids %q", ids)
	}
	got := withoutChecks(events)
	assertEvents(t, got, []string{"composing", "composing", "send:um", "paused", "paused"})
	for _, e := range got {
		if e == "available" {
			t.Error("must never emit available")
		}
	}
}

func TestExecutePlanContextCancelInterruptsSleepImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var events []string
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}
	time.AfterFunc(20*time.Millisecond, cancel)
	start := time.Now()
	ids, err := ExecutePlan(ctx, manualPlan(60_000, domain.DelayBubble{Text: "um", TypeMs: 100}), PlanIO{
		Presence: func(p Presence) error { record(string(p)); return nil },
		Send:     func(string) (string, error) { record("send"); return "id", nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancel took %v", elapsed)
	}
	if len(ids) != 0 || ids == nil {
		t.Errorf("ids %#v", ids)
	}
	mu.Lock()
	defer mu.Unlock()
	assertEvents(t, events, []string{"composing", "paused"})
	if ctx.Err() == nil {
		t.Error("ctx must be cancelled")
	}
}

func TestExecutePlanReturnsSendError(t *testing.T) {
	clock := &fakeClock{}
	boom := errors.New("boom")
	calls := 0
	ids, err := ExecutePlan(context.Background(), manualPlan(100,
		domain.DelayBubble{Text: "um", TypeMs: 100},
		domain.DelayBubble{Text: "dois", TypeMs: 100},
	), PlanIO{
		Presence: func(Presence) error { return nil },
		Send: func(string) (string, error) {
			calls++
			if calls == 2 {
				return "", boom
			}
			return "id-1", nil
		},
		After: clock.After,
	})
	if !errors.Is(err, boom) {
		t.Errorf("err %v", err)
	}
	if !reflect.DeepEqual(ids, []string{"id-1"}) {
		t.Errorf("ids %q", ids)
	}
}
