package matcher

import "testing"

func TestScore(t *testing.T) {
	positive := []string{"golang", "backend engineer", "remote", "staff engineer"}
	negative := []string{"internship", "junior", "unpaid", "trainee"}

	cases := []struct {
		name      string
		text      string
		threshold int
		want      bool
	}{
		{
			name:      "clear match",
			text:      "We're hiring a Staff Engineer (Remote) to work on our Golang backend.",
			threshold: 1,
			want:      true,
		},
		{
			name:      "negative keyword vetoes despite positive hits",
			text:      "Unpaid internship for a junior Golang backend engineer, remote.",
			threshold: 1,
			want:      false,
		},
		{
			name:      "below threshold",
			text:      "We use remote work tools.",
			threshold: 2,
			want:      false,
		},
		{
			name:      "no keywords at all",
			text:      "Happy Friday everyone!",
			threshold: 1,
			want:      false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := Score(c.text, positive, negative, c.threshold)
			if res.Matched != c.want {
				t.Errorf("Score(%q) matched=%v, want %v (score=%d positive=%v negative=%v)",
					c.text, res.Matched, c.want, res.Score, res.Positive, res.Negative)
			}
		})
	}
}
