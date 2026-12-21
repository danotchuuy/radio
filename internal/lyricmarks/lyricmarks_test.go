package lyricmarks

import "testing"

func TestIsSection(t *testing.T) {
	for line, want := range map[string]bool{
		"[Chorus]":                     true,
		"  [Verse 1]  ":                true,
		"[Verse 2] [Female vocals]":    true,
		"[Verse 2: soft, breathy]":     true,
		"[Guitar solo]":                true,
		"[]":                           false,
		"[ ]":                          false,
		"":                             false,
		"Rain on the window":           false,
		"[whispered] I know":           false,
		"(Oh, oh, oh)":                 false,
		"[Chorus":                      false,
		"Chorus]":                      false,
		"I said [spoken] you know why": false,
	} {
		if got := IsSection(line); got != want {
			t.Errorf("IsSection(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestSung(t *testing.T) {
	for line, want := range map[string]string{
		"[Chorus]":                        "",
		"[whispered] I know you're there": "I know you're there",
		"I said [spoken] you know why":    "I said you know why",
		"Hold on (hold on)":               "Hold on (hold on)",
		"Open [ bracket":                  "Open [ bracket",
		"  Rain   on the window ":         "Rain on the window",
		"Line [cue]end":                   "Line end",
	} {
		if got := Sung(line); got != want {
			t.Errorf("Sung(%q) = %q, want %q", line, got, want)
		}
	}
}
