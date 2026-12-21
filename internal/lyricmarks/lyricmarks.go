// Package lyricmarks reads the markings artists put in lyrics, the way
// song-writing tools such as Suno write them:
//
//	[Verse 1]
//	[whispered] I know you're there (you're there)
//
// A line that is only square-bracketed tags is a section label (Intro, Chorus,
// Guitar solo); it is not sung, so it never has a time. Square brackets inside
// a line are cues, also not sung. Parentheses are backing vocals: sung, and
// kept.
//
// The front end reads lines the same way (web/src/lib/lyrics.ts).
package lyricmarks

import "strings"

// tags calls fn with each [tag] in s and returns what is left outside them.
// An unclosed "[" is ordinary text.
func tags(s string, fn func(tag string)) string {
	var rest strings.Builder
	for {
		a := strings.IndexByte(s, '[')
		if a < 0 {
			break
		}
		b := strings.IndexByte(s[a+1:], ']')
		if b < 0 {
			break
		}
		rest.WriteString(s[:a])
		rest.WriteByte(' ')
		if fn != nil {
			fn(s[a+1 : a+1+b])
		}
		s = s[a+1+b+1:]
	}
	rest.WriteString(s)
	return rest.String()
}

// IsSection reports whether a line is only [tags], such as "[Chorus]" or
// "[Verse 2] [Female vocals]".
func IsSection(line string) bool {
	found := false
	rest := tags(line, func(t string) {
		if strings.TrimSpace(t) != "" {
			found = true
		}
	})
	return found && strings.TrimSpace(rest) == ""
}

// Sung is the part of a line that is sung: the line without its [cues], with
// spaces tidied. A section label has none.
func Sung(line string) string {
	return strings.Join(strings.Fields(tags(line, nil)), " ")
}
