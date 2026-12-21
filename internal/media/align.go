package media

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Matching what the speech recogniser heard against the artist's own lyrics.
//
// The recogniser gets many sung words wrong, but it rarely gets the order
// wrong, and most words it gets right. So both sides are cut into units
// (words, or single characters in scripts written without spaces), the two
// sequences are aligned with the order kept (a weighted longest common
// subsequence, where words that are nearly the same count for less), and each
// line starts when its first matched unit was heard.

// heardUnit is one unit the recogniser heard and when it started.
type heardUnit struct {
	Text string
	Ms   int
}

// LineSuggestion is the suggested start of one line of lyrics. Sure is false
// when the line was found only in part, or not at all (TimeMs nil); the
// editor asks the artist to check those.
type LineSuggestion struct {
	TimeMs *int32 `json:"timeMs"`
	Sure   bool   `json:"sure"`
}

const (
	// DTW times come out about a quarter of a second after a word starts
	// (measured with whisper.cpp v1.9.6, small and base models). Showing a
	// line slightly early reads better than slightly late.
	alignLeadMs = 150
	// Above this many units on either side the alignment table would grow
	// past what a worker should hold (bytes: lyrics × heard).
	maxAlignUnits = 6000
)

var (
	errNothingHeard = errors.New("no singing could be made out in this track")
	errNoMatch      = errors.New("the words heard in the track did not match the lyrics")
	errTooManyWords = errors.New("the lyrics or the track are too long to sync automatically")
)

// noSpaceScript reports scripts written without spaces between words: each
// character is a unit of its own.
func noSpaceScript(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// splitUnits cuts s into lower-case units and calls emit with each and the
// byte offset where it starts. Apostrophes join ("don't" is "dont") and
// punctuation separates.
func splitUnits(s string, emit func(unit string, at int)) {
	var b strings.Builder
	start := -1
	flush := func() {
		if b.Len() > 0 {
			emit(b.String(), start)
		}
		b.Reset()
		start = -1
	}
	for i, r := range s {
		switch {
		case r == '\'' || r == '’' || r == 'ʼ' || unicode.Is(unicode.Mn, r):
			continue
		case noSpaceScript(r):
			flush()
			emit(string(r), i)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if start < 0 {
				start = i
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			flush()
		}
	}
	flush()
}

// alignLyrics suggests a start for every line. Blank lines get no time and
// count as sure: there is nothing to check.
func alignLyrics(lines []string, heard []heardUnit) ([]LineSuggestion, error) {
	if len(heard) == 0 {
		return nil, errNothingHeard
	}
	// Lyric units, each with its line.
	var lyric []string
	var lineOf []int
	firstUnit := make([]int, len(lines)+1)
	for li, line := range lines {
		firstUnit[li] = len(lyric)
		splitUnits(line, func(u string, _ int) {
			lyric = append(lyric, u)
			lineOf = append(lineOf, li)
		})
	}
	firstUnit[len(lines)] = len(lyric)
	if len(lyric) == 0 {
		return nil, errNoMatch
	}
	if len(lyric) > maxAlignUnits || len(heard) > maxAlignUnits {
		return nil, errTooManyWords
	}

	match := alignUnits(lyric, heard)

	heardUsed := make([]bool, len(heard))
	for _, j := range match {
		if j >= 0 {
			heardUsed[j] = true
		}
	}

	out := make([]LineSuggestion, len(lines))
	prev := int32(-1)
	timed := 0
	for li := range lines {
		a, b := firstUnit[li], firstUnit[li+1]
		if a == b {
			// Blank, or only punctuation and symbols: nothing to time.
			out[li] = LineSuggestion{Sure: strings.TrimSpace(lines[li]) == ""}
			continue
		}
		k := a
		for k < b && match[k] < 0 {
			k++
		}
		if k == b {
			continue // not heard at all: left for the artist
		}
		matched := 0
		for i := a; i < b; i++ {
			if match[i] >= 0 {
				matched++
			}
		}
		// The line's first units were not matched, but the recogniser may
		// still have heard them as something else ("grey" as "rain"), or
		// split or joined them ("lamplight" as "lamp light"). Step back over
		// unmatched heard units just before the first match, about as many
		// letters as the unmatched lyric units have.
		j := match[k]
		budget := 1
		for i := a; i < k; i++ {
			budget += utf8.RuneCountInString(lyric[i])
		}
		for j > 0 && !heardUsed[j-1] {
			n := utf8.RuneCountInString(heard[j-1].Text)
			if n > budget {
				break
			}
			budget -= n
			j--
		}
		t := int32(max(heard[j].Ms-alignLeadMs, 0))
		sure := k == a && matched*2 >= b-a
		if t < prev {
			t, sure = prev, false
		}
		prev = t
		out[li] = LineSuggestion{TimeMs: &t, Sure: sure}
		timed++
	}
	if timed == 0 {
		return nil, errNoMatch
	}
	return out, nil
}

// alignUnits returns, for each lyric unit, the index of the heard unit it
// matched, or -1. The alignment keeps both orders and maximises the total
// similarity of matched pairs.
func alignUnits(lyric []string, heard []heardUnit) []int {
	// Score pairs by vocabulary, not by position: songs repeat words.
	lv, lid := intern(len(lyric), func(i int) string { return lyric[i] })
	hv, hid := intern(len(heard), func(i int) string { return heard[i].Text })
	sim := make([]int32, len(lv)*len(hv))
	for a, x := range lv {
		for b, y := range hv {
			sim[a*len(hv)+b] = similarity(x, y)
		}
	}

	n, m := len(lyric), len(heard)
	const (
		fromDiag = iota
		fromUp   // lyric unit unmatched
		fromLeft // heard unit unmatched
	)
	dir := make([]uint8, (n+1)*(m+1))
	prev := make([]int32, m+1)
	cur := make([]int32, m+1)
	for j := 1; j <= m; j++ {
		dir[j] = fromLeft
	}
	for i := 1; i <= n; i++ {
		cur[0] = 0
		dir[i*(m+1)] = fromUp
		row := sim[lid[i-1]*len(hv):]
		for j := 1; j <= m; j++ {
			best, d := prev[j], uint8(fromUp)
			if cur[j-1] > best {
				best, d = cur[j-1], fromLeft
			}
			if s := row[hid[j-1]]; s > 0 && prev[j-1]+s >= best {
				best, d = prev[j-1]+s, fromDiag
			}
			cur[j] = best
			dir[i*(m+1)+j] = d
		}
		prev, cur = cur, prev
	}

	match := make([]int, n)
	for i := range match {
		match[i] = -1
	}
	for i, j := n, m; i > 0 && j > 0; {
		switch dir[i*(m+1)+j] {
		case fromDiag:
			match[i-1] = j - 1
			i, j = i-1, j-1
		case fromUp:
			i--
		default:
			j--
		}
	}
	return match
}

// intern gives each distinct string an id.
func intern(n int, at func(int) string) (vocab []string, ids []int) {
	seen := map[string]int{}
	ids = make([]int, n)
	for i := range n {
		s := at(i)
		id, ok := seen[s]
		if !ok {
			id = len(vocab)
			seen[s] = id
			vocab = append(vocab, s)
		}
		ids[i] = id
	}
	return vocab, ids
}

// similarity scores a pair of units: 0 for no match. Longer words count for
// more, so a run of "the" and "and" cannot outweigh a real word; words of
// three or more letters that are nearly the same ("colour", "color") count
// for less than an exact match.
func similarity(a, b string) int32 {
	la, lb := utf8.RuneCountInString(a), utf8.RuneCountInString(b)
	if a == b {
		return int32(4 + min(la, 6))
	}
	if la < 3 || lb < 3 || abs(la-lb) > 2 {
		return 0
	}
	d := levenshtein([]rune(a), []rune(b))
	if float64(d) > 0.3*float64(max(la, lb)) {
		return 0
	}
	return int32(2 + min(la, lb, 6)/2)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func levenshtein(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
