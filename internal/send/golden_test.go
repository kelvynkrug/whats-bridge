package send

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/kelvynkrug/whats-bridge/internal/domain"
)

// golden_bubbles.json was produced by running the original Node.js implementation's compiled TypeScript
// (splitBubbles, planDelay, compressPlan, applyMentionPlaceholders, mentionsForChunk)
// over a synthetic corpus with fixed seeds. The Go port must reproduce it exactly, with the
// pause between bubbles of the original (800 to 2500 ms; whats-bridge now pauses longer).

type goldenSeededPlan struct {
	Seed  int64            `json:"seed"`
	MaxMs int64            `json:"maxMs"`
	Plan  domain.DelayPlan `json:"plan"`
}

type goldenFile struct {
	Cases []struct {
		Text       string             `json:"text"`
		Bubbles    []string           `json:"bubbles"`
		Plans      []goldenSeededPlan `json:"plans"`
		Compressed []goldenSeededPlan `json:"compressed"`
	} `json:"cases"`
	ExtraPlans []struct {
		Bubbles    []string           `json:"bubbles"`
		Plans      []goldenSeededPlan `json:"plans"`
		Compressed []goldenSeededPlan `json:"compressed"`
	} `json:"extraPlans"`
	People       []ResolvedMention `json:"people"`
	MentionCases []struct {
		Text    string `json:"text"`
		Applied string `json:"applied"`
		Chunks  []struct {
			Chunk string   `json:"chunk"`
			JIDs  []string `json:"jids"`
		} `json:"chunks"`
	} `json:"mentionCases"`
}

func loadGolden(t *testing.T) goldenFile {
	t.Helper()
	data, err := os.ReadFile("testdata/golden_bubbles.json")
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(data, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 60 {
		t.Fatalf("golden corpus too small: %d cases", len(g.Cases))
	}
	return g
}

func originalPlan(bubbles []string, seed int64) domain.DelayPlan {
	return planDelayWith(bubbles, mulberry32(uint32(seed)), 800, 2500)
}

func checkPlans(t *testing.T, label string, bubbles []string, plans, compressed []goldenSeededPlan) {
	t.Helper()
	for _, p := range plans {
		got := originalPlan(bubbles, p.Seed)
		if !reflect.DeepEqual(got, p.Plan) {
			t.Errorf("%s: planDelay seed %d\n got %+v\nwant %+v", label, p.Seed, got, p.Plan)
		}
	}
	for _, c := range compressed {
		got := CompressPlan(originalPlan(bubbles, c.Seed), c.MaxMs)
		if !reflect.DeepEqual(got, c.Plan) {
			t.Errorf("%s: compressPlan seed %d max %d\n got %+v\nwant %+v", label, c.Seed, c.MaxMs, got, c.Plan)
		}
	}
}

func TestGoldenSplitBubbles(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Cases {
		got := SplitBubbles(c.Text)
		if !reflect.DeepEqual(got, c.Bubbles) {
			t.Errorf("SplitBubbles(%q)\n got %q\nwant %q", c.Text, got, c.Bubbles)
		}
	}
}

func TestGoldenPlanDelay(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.Cases {
		checkPlans(t, c.Text, c.Bubbles, c.Plans, c.Compressed)
	}
	for _, c := range g.ExtraPlans {
		checkPlans(t, "extra", c.Bubbles, c.Plans, c.Compressed)
	}
}

func TestGoldenMentions(t *testing.T) {
	g := loadGolden(t)
	for _, c := range g.MentionCases {
		applied := ApplyMentionPlaceholders(c.Text, g.People)
		if applied != c.Applied {
			t.Errorf("ApplyMentionPlaceholders(%q) = %q, want %q", c.Text, applied, c.Applied)
			continue
		}
		bubbles := SplitBubbles(applied)
		if len(bubbles) != len(c.Chunks) {
			t.Errorf("SplitBubbles(%q) = %q, want %d chunks", applied, bubbles, len(c.Chunks))
			continue
		}
		for i, ch := range c.Chunks {
			if bubbles[i] != ch.Chunk {
				t.Errorf("chunk %d = %q, want %q", i, bubbles[i], ch.Chunk)
			}
			if got := MentionsForChunk(ch.Chunk, g.People); !reflect.DeepEqual(got, ch.JIDs) {
				t.Errorf("MentionsForChunk(%q) = %q, want %q", ch.Chunk, got, ch.JIDs)
			}
		}
	}
}
