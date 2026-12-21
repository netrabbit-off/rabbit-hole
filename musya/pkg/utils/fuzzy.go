package utils

import "strings"

func Normalize(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') ||
			r == ' ' ||
			(r >= 0x0400 && r <= 0x04FF) {
			b.WriteRune(r)
		} else {
			b.WriteRune(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func MaxDist(word string) int {
	n := len([]rune(word))
	switch {
	case n <= 3:
		return 0
	case n <= 6:
		return 1
	default:
		return 2
	}
}

func Levenshtein(a, b string) int {
	ar := []rune(a)
	br := []rune(b)
	if len(ar) == 0 {
		return len(br)
	}
	if len(br) == 0 {
		return len(ar)
	}
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := 0; j <= len(br); j++ {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(
				min(cur[j-1]+1, prev[j]+1),
				prev[j-1]+cost,
			)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

func ScoreField(field, normField, normQuery, lowerQuery string, normTokens []string) (int, int) {
	if field == "" {
		return 0, 0
	}

	if field == lowerQuery || normField == normQuery {
		return 300, len(normTokens)
	}

	score := 0
	if strings.HasPrefix(field, lowerQuery) || strings.HasPrefix(normField, normQuery) {
		score = max(score, 200)
	}
	if strings.Contains(field, lowerQuery) || strings.Contains(normField, normQuery) {
		score = max(score, 120)
	}

	fieldTokens := strings.Fields(normField)
	if len(fieldTokens) == 0 {
		return score, 0
	}

	matched := 0
	tokenScore := 0
	for _, qt := range normTokens {
		best := 0
		for _, ft := range fieldTokens {
			if ft == qt {
				best = max(best, 100)
				continue
			}
			if strings.HasPrefix(ft, qt) || strings.HasPrefix(qt, ft) {
				best = max(best, 70)
				continue
			}
			if strings.Contains(ft, qt) || strings.Contains(qt, ft) {
				best = max(best, 50)
				continue
			}
			d := Levenshtein(qt, ft)
			if d <= MaxDist(qt) {
				best = max(best, 40-d*8)
			}
		}
		if best > 0 {
			matched++
			tokenScore += best
		}
	}

	return score + tokenScore, matched
}
