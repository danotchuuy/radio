package catalog

import (
	"strings"
	"unicode"
)

// Standard recording and product identifiers, the groundwork for DDEX
// reporting and delivery. Both are optional; artists who distribute
// elsewhere already have them from their distributor.

// cleanISRC accepts an International Standard Recording Code with or without
// dashes or spaces (CC-XXX-YY-NNNNN) and returns it in the 12-character
// stored form: a two-letter country code, three letters or digits for the
// registrant, two digits for the year and five for the recording.
func cleanISRC(in string) (string, error) {
	s := strip(in)
	// Upper-case ASCII only: strings.ToUpper would turn a few other letters
	// (such as ſ) into A–Z.
	ok := len(s) == 12
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	s = string(b)
	for i, r := range s {
		if !ok {
			break
		}
		switch {
		case i < 2:
			ok = r >= 'A' && r <= 'Z'
		case i < 5:
			ok = (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		default:
			ok = r >= '0' && r <= '9'
		}
	}
	if !ok {
		return "", invalid("isrc must look like CC-XXX-YY-NNNNN: a two-letter country code, three letters or digits, then seven digits.")
	}
	return s, nil
}

// cleanUPC accepts a 12-digit UPC-A or 13-digit EAN-13 barcode number, with
// or without spaces or dashes, and checks its check digit.
func cleanUPC(in string) (string, error) {
	s := strip(in)
	if len(s) != 12 && len(s) != 13 {
		return "", invalid("upc must be the 12 or 13 digits of the release's barcode.")
	}
	sum := 0
	for i, r := range s {
		if r < '0' || r > '9' {
			return "", invalid("upc must be the 12 or 13 digits of the release's barcode.")
		}
		// Weights 3 and 1 alternate from the right, the check digit weighing 1.
		w := 1
		if (len(s)-1-i)%2 == 1 {
			w = 3
		}
		sum += int(r-'0') * w
	}
	if sum%10 != 0 {
		return "", invalid("That upc's check digit is wrong: look at the number under the barcode again.")
	}
	return s, nil
}

func strip(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
