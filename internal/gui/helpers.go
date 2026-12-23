package gui

import "fmt"

// humanBytes renders binary sizes: "512 B", "1.5 KiB", "2.0 GiB".
func humanBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(1024), 0
	for u := n / 1024; u >= 1024; u /= 1024 {
		div *= 1024
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// short16 returns the first 16 chars of s (or all of it if shorter) — used to
// abbreviate infohashes/pubkeys in dense list rows.
func short16(s string) string {
	if len(s) > 16 {
		return s[:16]
	}
	return s
}

// short8 returns the first 8 chars of s.
func short8(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// plural renders a count with its noun: "1 peer", "3 peers".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// humanDuration renders seconds as the two largest units: "45s", "3m 20s",
// "2h 5m", "4d 3h".
func humanDuration(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", max(sec, 0))
	case sec < 3600:
		return fmt.Sprintf("%dm %ds", sec/60, sec%60)
	case sec < 86400:
		return fmt.Sprintf("%dh %dm", sec/3600, sec%3600/60)
	default:
		return fmt.Sprintf("%dd %dh", sec/86400, sec%86400/3600)
	}
}

// matches renders a result count: "1 match", "3 matches".
func matches(n int) string {
	if n == 1 {
		return "1 match"
	}
	return fmt.Sprintf("%d matches", n)
}
