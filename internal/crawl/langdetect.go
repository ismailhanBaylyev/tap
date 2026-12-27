package crawl

import "strings"

// turkmenStopwords are frequent Turkmen words in the Latin alphabet. Most of them
// are spelled differently in Turkish and Azerbaijani.
var turkmenStopwords = map[string]bool{
	"we": true, "bilen": true, "üçin": true, "boýunça": true, "hem-de": true,
	"ýa-da": true, "şeýle": true, "bolan": true, "bolup": true, "etmek": true,
	"edilýär": true, "berilýär": true, "geçirildi": true, "boldy": true,
	"ýyl": true, "ýylda": true, "aýyň": true, "güni": true, "sany": true,
	"türkmen": true, "türkmenistan": true, "türkmenistanyň": true,
	"welaýat": true, "welaýaty": true, "welaýatynyň": true, "etrap": true,
	"şäher": true, "şäheri": true, "döwlet": true, "milli": true,
	"prezident": true, "prezidenti": true, "hormatly": true, "täze": true,
	"uly": true, "işleri": true, "barada": true, "boýunca": true,
	"habarlar": true, "sahypa": true, "baş": true, "esasy": true,
}

// turkmenLetterScore scores letters typical of the Turkmen alphabet. ň and ý are
// the strongest signals: neither Turkish nor Azerbaijani uses ň.
func turkmenLetterScore(word string) int {
	score := 0
	if strings.ContainsRune(word, 'ň') {
		score += 3
	}
	if strings.ContainsRune(word, 'ý') {
		score += 2
	}
	if strings.ContainsAny(word, "şäž") {
		score++
	}
	return score
}

// DetectTurkmen reports whether the text contains Turkmen. The threshold asks for
// a noticeable share of Turkmen, not for single words: one "Türkmenistan" on an
// English page is not enough.
func DetectTurkmen(text string) bool {
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		return false
	}
	stopHits := 0
	letterScore := 0
	seen := map[string]bool{}
	for _, w := range words {
		w = strings.Trim(w, ".,;:!?()«»\"'“”—-")
		if w == "" {
			continue
		}
		if turkmenStopwords[w] && !seen[w] {
			seen[w] = true
			stopHits++
		}
		letterScore += turkmenLetterScore(w)
	}
	// Two independent signals, or a single very strong one.
	if stopHits >= 2 && letterScore >= 4 {
		return true
	}
	if stopHits >= 4 || letterScore >= 12 {
		return true
	}
	return false
}
