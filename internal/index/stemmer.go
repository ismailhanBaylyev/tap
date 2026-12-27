package index

import (
	"unicode"

	"github.com/kljensen/snowball/english"
	"github.com/kljensen/snowball/russian"
)

// StemToken reduces a token to its stem with Snowball. The alphabet decides the
// language: Cyrillic is Russian, Latin is English, anything else is returned as is.
// The token is already in lower case (see Tokenize).
func StemToken(token string) string {
	hasCyrillic := false
	hasLatin := false
	for _, r := range token {
		switch {
		case unicode.Is(unicode.Cyrillic, r):
			hasCyrillic = true
		case r >= 'a' && r <= 'z':
			hasLatin = true
		}
	}
	switch {
	case hasCyrillic && !hasLatin:
		return russian.Stem(token, false)
	case hasLatin && !hasCyrillic:
		return english.Stem(token, false)
	default:
		// Mixed or other alphabets (digits, Turkmen letters with diacritics) stay
		// untouched.
		return token
	}
}

// StemTokens stems a list of tokens.
func StemTokens(tokens []string) []string {
	out := make([]string, len(tokens))
	for i, t := range tokens {
		out[i] = StemToken(t)
	}
	return out
}
