package matcher

import "strings"

type Result struct {
	Matched         bool
	Score           int
	Positive        []string
	Negative        []string
	LocationExclude []string
}

// Score checks text against the configured keyword lists. A hit in either
// negative list rejects the message outright (junior/internship postings,
// or region-locked "remote" postings, stay out regardless of how many
// positive keywords also appear) — locationExclude is tracked separately
// from negative purely so callers can report *why* a message was excluded.
// Otherwise the message matches if the positive hit count reaches threshold.
func Score(text string, positive, negative, locationExclude []string, threshold int) Result {
	lower := strings.ToLower(text)

	contains := func(keywords []string) []string {
		var hits []string
		for _, kw := range keywords {
			if kw == "" {
				continue
			}
			if strings.Contains(lower, strings.ToLower(kw)) {
				hits = append(hits, kw)
			}
		}
		return hits
	}

	locExc := contains(locationExclude)
	neg := contains(negative)
	pos := contains(positive)

	r := Result{Score: len(pos), Positive: pos, Negative: neg, LocationExclude: locExc}
	if len(locExc) > 0 || len(neg) > 0 {
		r.Matched = false
		return r
	}
	if threshold <= 0 {
		threshold = 1
	}
	r.Matched = len(pos) >= threshold
	return r
}
