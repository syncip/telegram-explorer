package web

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

func TestMerge(t *testing.T) {
	for _, c := range []struct {
		name, base, ours, theirs, want string
		conflict                       bool
	}{
		{"only ours", "a\nb", "a\nb!", "a\nb", "a\nb!", false},
		{"only theirs", "a\nb", "a\nb", "x\na\nb", "x\na\nb", false},
		{"different lines", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", "A\nb\nC\n", false},
		{"different words", "der alte Hund bellt laut", "der junge Hund bellt laut", "der alte Hund bellt leise", "der junge Hund bellt leise", false},
		{"both append", "a", "a\nb", "a\nc", "a\nb\nc", false},
		{"both append the same", "a", "a\nb", "a\nb\nc", "a\nb\nc", false},
		{"same place", "Farbe: rot\n", "Farbe: blau\n", "Farbe: gelb\n", "Farbe: blau\nFarbe: gelb\n", true},
		{"delete and keep", "a\nb\nc\n", "a\nc\n", "a\nb\nc\nd\n", "a\nc\nd\n", false},
		{"empty base", "", "a", "b", "a\nb", true},
		{"emoji", "👋 x y", "👍 x y", "👋 x z", "👍 x z", false},
		{"emptied", "a\nb", "", "a\nb", "", false},
	} {
		got, conflict := merge(u16(c.base), u16(c.ours), u16(c.theirs))
		if s16(got) != c.want || conflict != c.conflict {
			t.Errorf("%s: %q %v, want %q %v", c.name, s16(got), conflict, c.want, c.conflict)
		}
	}
}

// Random edits: the change set always leads to the new text, the partners are
// in order, and lines added on either side survive a merge.
func TestMergeRandom(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	edit := func(lines []string, tag string, n int) []string {
		out := slices.Clone(lines)
		for i := range n {
			at := rnd.Intn(len(out) + 1)
			if rnd.Intn(4) == 0 && at < len(out) {
				out = slices.Delete(out, at, at+1)
				continue
			}
			out = slices.Insert(out, at, fmt.Sprintf("%s%d 👋", tag, i))
		}
		return out
	}
	for round := range 400 {
		var base []string
		for range rnd.Intn(30) {
			base = append(base, fmt.Sprint(rnd.Intn(8)))
		}
		n := 1 + rnd.Intn(8)
		if round == 0 {
			n = 3000 // beyond maxDiff
		}
		ours, theirs := edit(base, "o", n), edit(base, "t", n)
		b, o, th := u16(strings.Join(base, "\n")), u16(strings.Join(ours, "\n")), u16(strings.Join(theirs, "\n"))
		last := -1
		for _, j := range match(splitLines(o), splitLines(th)) {
			if j >= 0 && j <= last {
				t.Fatal("partners out of order")
			}
			last = max(last, j)
		}
		if raw := changesBetween(o, th); raw != nil {
			c, err := parseChanges(raw)
			if err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			if got, err := c.apply(o); err != nil || !slices.Equal(got, th) {
				t.Fatalf("%q -> %q: %q %v", s16(o), s16(th), s16(got), err)
			}
		}
		merged, _ := merge(b, o, th)
		have := map[string]bool{}
		for _, l := range strings.Split(s16(merged), "\n") {
			have[l] = true
		}
		for _, l := range append(slices.Clone(ours), theirs...) {
			if len(l) > 1 && !have[l] {
				t.Fatalf("round %d lost %q", round, l)
			}
		}
	}
}

func BenchmarkMergeLarge(b *testing.B) {
	var sb strings.Builder
	for i := range 60000 {
		fmt.Fprintf(&sb, "Zeile %d mit etwas Text darin\n", i)
	}
	base := sb.String()
	ours, theirs := u16("neu\n"+base), u16(strings.ReplaceAll(base, "7 mit", "7 ohne"))
	for b.Loop() {
		merge(u16(base), ours, theirs)
	}
}
