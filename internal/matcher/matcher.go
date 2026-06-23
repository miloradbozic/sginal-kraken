package matcher

import "strings"

type Result struct {
	Matched  bool
	Score    int
	Positive []string
	Negative []string
}

// Score checks text against the configured keyword lists. Any negative
// keyword hit rejects the message outright (junior/internship postings stay
// out regardless of how many positive keywords also appear). Otherwise the
// message matches if the positive hit count reaches threshold.
func Score(text string, positive, negative []string, threshold int) Result {
	lower := strings.ToLower(text)

	var pos, neg []string
	for _, kw := range negative {
		if kw == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(kw)) {
			neg = append(neg, kw)
		}
	}
	for _, kw := range positive {
		if kw == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(kw)) {
			pos = append(pos, kw)
		}
	}

	r := Result{Score: len(pos), Positive: pos, Negative: neg}
	if len(neg) > 0 {
		r.Matched = false
		return r
	}
	if threshold <= 0 {
		threshold = 1
	}
	r.Matched = len(pos) >= threshold
	return r
}
