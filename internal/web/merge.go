package web

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
)

// Merging a text that changed in two places at once, for example in the live
// editor and in Obsidian. Lines are compared first; where both sides changed
// the same lines, their words are. Where even that overlaps, both versions stay
// in the text one after the other, because losing something is worse than
// having to tidy up.

func u16(s string) []uint16 { return utf16.Encode([]rune(s)) }
func s16(u []uint16) string { return string(utf16.Decode(u)) }

// merge combines two changed versions of base. conflict reports that a place
// was changed on both sides and now holds both versions.
func merge(base, ours, theirs []uint16) (merged []uint16, conflict bool) {
	switch {
	case slices.Equal(ours, theirs), slices.Equal(base, theirs):
		return ours, false
	case slices.Equal(base, ours):
		return theirs, false
	}
	// With a line break at the end of every text, text added below a last line
	// without one is an addition and no change of that line.
	end := func(t []uint16) []uint16 { return append(slices.Clip(t), '\n') }
	merged, conflict = merge3(splitLines(end(base)), splitLines(end(ours)), splitLines(end(theirs)), mergeLines)
	return merged[:len(merged)-1], conflict
}

type piece = []uint16

func splitLines(t []uint16) (out []piece) {
	for len(t) > 0 {
		n := slices.Index(t, '\n') + 1
		if n == 0 {
			n = len(t)
		}
		out = append(out, t[:n])
		t = t[n:]
	}
	return out
}

// splitWords cuts into words, runs of spaces and single other characters.
func splitWords(t []uint16) (out []piece) {
	kind := func(i int) int {
		switch r := rune(t[i]); {
		case unicode.IsLetter(r), unicode.IsDigit(r):
			return 1
		case r == ' ', r == '\t':
			return 2
		}
		return 0
	}
	for i := 0; i < len(t); {
		j := i + 1
		if k := kind(i); k != 0 {
			for j < len(t) && kind(j) == k {
				j++
			}
		} else if utf16.IsSurrogate(rune(t[i])) && j < len(t) && utf16.IsSurrogate(rune(t[j])) {
			j++ // both halves of an emoji
		}
		out = append(out, t[i:j])
		i = j
	}
	return out
}

// merge3 is the classic three-way merge. solve decides where both changed.
func merge3(base, ours, theirs []piece, solve func(b, o, t []piece) ([]uint16, bool)) (out []uint16, conflict bool) {
	inOurs, inTheirs := match(base, ours), match(base, theirs)
	b, o, t := 0, 0, 0
	for i := 0; i <= len(base); i++ {
		io, it := len(ours), len(theirs)
		if i < len(base) {
			if io, it = inOurs[i], inTheirs[i]; io < 0 || it < 0 {
				continue
			}
		}
		// Up to here something changed on one side or both.
		cb, co, ct := base[b:i], ours[o:io], theirs[t:it]
		switch {
		case equalPieces(cb, co):
			out = appendPieces(out, ct)
		case equalPieces(cb, ct), equalPieces(co, ct):
			out = appendPieces(out, co)
		default:
			part, c := solve(cb, co, ct)
			out = append(out, part...)
			conflict = conflict || c
		}
		if i < len(base) {
			out = append(out, base[i]...)
		}
		b, o, t = i+1, io+1, it+1
	}
	return out, conflict
}

// mergeLines solves lines that both sides changed.
func mergeLines(b, o, t []piece) ([]uint16, bool) {
	if len(b) > 0 {
		overlap := false
		out, _ := merge3(splitWords(join(b)), splitWords(join(o)), splitWords(join(t)), func(_, _, _ []piece) ([]uint16, bool) {
			overlap = true
			return nil, true
		})
		if !overlap {
			return out, false
		}
	}
	// Keep both, but what they have in common only once.
	n := 0
	for n < len(o) && n < len(t) && slices.Equal(o[n], t[n]) {
		n++
	}
	out := appendPieces(nil, o[:n])
	o, t = o[n:], t[n:]
	n = 0
	for n < len(o) && n < len(t) && slices.Equal(o[len(o)-1-n], t[len(t)-1-n]) {
		n++
	}
	common := o[len(o)-n:]
	out = appendPieces(out, o[:len(o)-n])
	out = appendPieces(out, t[:len(t)-n])
	// Lines added on both sides are no conflict; changed ones are.
	return appendPieces(out, common), len(b) > 0
}

func join(list []piece) []uint16 { return appendPieces(nil, list) }

func appendPieces(out []uint16, list []piece) []uint16 {
	for _, t := range list {
		out = append(out, t...)
	}
	return out
}

func equalPieces(a, b []piece) bool {
	return slices.EqualFunc(a, b, func(x, y piece) bool { return slices.Equal(x, y) })
}

// maxDiff limits the effort of the exact comparison. Texts further apart are
// aligned by the lines that occur once in both.
const maxDiff = 1500

// match returns for every piece of a the index of its partner in b, or -1.
// Partners appear in the same order on both sides.
func match(a, b []piece) []int {
	ids := map[string]int{}
	number := func(list []piece) []int {
		out := make([]int, len(list))
		raw := []byte{}
		for i, t := range list {
			raw = raw[:0]
			for _, u := range t {
				raw = append(raw, byte(u), byte(u>>8))
			}
			id, ok := ids[string(raw)]
			if !ok {
				id = len(ids)
				ids[string(raw)] = id
			}
			out[i] = id
		}
		return out
	}
	out := make([]int, len(a))
	for i := range out {
		out[i] = -1
	}
	align(number(a), number(b), 0, 0, out)
	return out
}

// align fills in the partners of a[...] = b[...], which start at offA and offB.
func align(a, b []int, offA, offB int, out []int) {
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		out[offA] = offB
		a, b, offA, offB = a[1:], b[1:], offA+1, offB+1
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		out[offA+len(a)-1] = offB + len(b) - 1
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a) == 0 || len(b) == 0 || myers(a, b, offA, offB, out) {
		return
	}
	// Too different: split at the lines that are unique on both sides.
	seen := map[int][3]int{} // count in a, count in b, index in b
	for _, x := range a {
		c := seen[x]
		c[0]++
		seen[x] = c
	}
	for i, x := range b {
		c := seen[x]
		c[1]++
		c[2] = i
		seen[x] = c
	}
	var pairs [][2]int
	for i, x := range a {
		if c := seen[x]; c[0] == 1 && c[1] == 1 {
			pairs = append(pairs, [2]int{i, c[2]})
		}
	}
	pairs = increasing(pairs)
	if len(pairs) == 0 {
		return
	}
	pa, pb := 0, 0
	for _, p := range pairs {
		out[offA+p[0]] = offB + p[1]
		align(a[pa:p[0]], b[pb:p[1]], offA+pa, offB+pb, out)
		pa, pb = p[0]+1, p[1]+1
	}
	align(a[pa:], b[pb:], offA+pa, offB+pb, out)
}

// increasing keeps the longest run of pairs whose second value grows too.
func increasing(pairs [][2]int) [][2]int {
	var tops []int // index of the last pair of a run of each length
	prev := make([]int, len(pairs))
	for i, p := range pairs {
		n, _ := slices.BinarySearchFunc(tops, p[1], func(t, v int) int { return pairs[t][1] - v })
		prev[i] = -1
		if n > 0 {
			prev[i] = tops[n-1]
		}
		if n == len(tops) {
			tops = append(tops, i)
		} else {
			tops[n] = i
		}
	}
	if len(tops) == 0 {
		return nil
	}
	out := make([][2]int, len(tops))
	for i, n := tops[len(tops)-1], len(tops)-1; n >= 0; i, n = prev[i], n-1 {
		out[n] = pairs[i]
	}
	return out
}

// myers finds the shortest edit between a and b. It gives up after maxDiff steps.
func myers(a, b []int, offA, offB int, out []int) bool {
	limit := min(len(a)+len(b), maxDiff)
	v := make([]int32, 2*limit+3) // furthest x per diagonal, shifted by limit+1
	mid := limit + 1
	var trace [][]int32
	for d := 0; d <= limit; d++ {
		trace = append(trace, slices.Clone(v[mid-d:mid+d+1]))
		for k := -d; k <= d; k += 2 {
			x := int(v[mid+k-1]) + 1
			if k == -d || (k != d && v[mid+k-1] < v[mid+k+1]) {
				x = int(v[mid+k+1])
			}
			if d == 0 {
				x = 0
			}
			y := x - k
			for x < len(a) && y < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[mid+k] = int32(x)
			if x < len(a) || y < len(b) {
				continue
			}
			// Walk back and note the equal pairs.
			for ; d > 0; d-- {
				at := func(k int) int { return int(trace[d][k+d]) }
				k := x - y
				pk := k - 1
				if k == -d || (k != d && at(k-1) < at(k+1)) {
					pk = k + 1
				}
				px := at(pk)
				py := px - pk
				for x > px && y > py {
					x, y = x-1, y-1
					if x < len(a) && y < len(b) && a[x] == b[y] {
						out[offA+x] = offB + y
					}
				}
				x, y = px, py
			}
			for x > 0 && y > 0 {
				x, y = x-1, y-1
				out[offA+x] = offB + y
			}
			return true
		}
	}
	return false
}

// distance is how many characters differ between two texts, by lines.
func distance(a, b []uint16) int {
	la, lb := splitLines(a), splitLines(b)
	n := len(a) + len(b)
	for i, j := range match(la, lb) {
		if j >= 0 {
			n -= 2 * len(la[i])
		}
	}
	return n
}

// changesBetween returns the change set that turns a into b, in the JSON form
// of the editors, or nil if the texts are equal.
func changesBetween(a, b []uint16) json.RawMessage {
	if slices.Equal(a, b) {
		return nil
	}
	la, lb := splitLines(a), splitLines(b)
	partner := match(la, lb)
	var parts []any
	keep := 0
	flush := func() {
		if keep > 0 {
			parts = append(parts, keep)
			keep = 0
		}
	}
	replace := func(x, y []uint16) {
		// Leave out what is equal at both ends, but never half an emoji.
		n := 0
		for n < len(x) && n < len(y) && x[n] == y[n] {
			n++
		}
		if n > 0 && highSurrogate(x[n-1]) {
			n--
		}
		keep += n
		x, y = x[n:], y[n:]
		n = 0
		for n < len(x) && n < len(y) && x[len(x)-1-n] == y[len(y)-1-n] {
			n++
		}
		if n > 0 && lowSurrogate(x[len(x)-n]) {
			n--
		}
		x, y = x[:len(x)-n], y[:len(y)-n]
		if len(x) > 0 || len(y) > 0 {
			flush()
			part := []any{len(x)}
			if len(y) > 0 {
				for _, l := range strings.Split(s16(y), "\n") {
					part = append(part, l)
				}
			}
			parts = append(parts, part)
		}
		keep += n
	}
	i, j := 0, 0
	for k := 0; k <= len(la); k++ {
		p := len(lb)
		if k < len(la) {
			if p = partner[k]; p < 0 {
				continue
			}
		}
		replace(join(la[i:k]), join(lb[j:p]))
		if k < len(la) {
			keep += len(la[k])
		}
		i, j = k+1, p+1
	}
	flush()
	raw, _ := json.Marshal(parts)
	return raw
}

func highSurrogate(c uint16) bool { return c >= 0xD800 && c < 0xDC00 }
func lowSurrogate(c uint16) bool  { return c >= 0xDC00 && c < 0xE000 }
