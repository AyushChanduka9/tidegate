// Package textdiff shows what changed between two versions, line by line.
package textdiff

import (
	"encoding/json"
	"fmt"
	"strings"
)

const (
	around   = 2
	maxLines = 3000 // the table is quadratic, so very long files get a summary
)

// Diff returns removed lines with "-", added lines with "+" and a little
// context. JSON is indented first so a one-line file is still readable.
func Diff(a, b []byte) string {
	x, y := split(a), split(b)
	start := 0
	for start < len(x) && start < len(y) && x[start] == y[start] {
		start++
	}
	endX, endY := len(x), len(y)
	for endX > start && endY > start && x[endX-1] == y[endY-1] {
		endX--
		endY--
	}
	mx, my := x[start:endX], y[start:endY]
	if len(mx) > maxLines || len(my) > maxLines {
		return fmt.Sprintf("@@ %d lines replaced by %d lines, too many to list @@\n", len(mx), len(my))
	}
	if len(mx)+len(my) == 0 {
		return ""
	}
	var out strings.Builder
	emit := func(prefix string, lines []string) {
		for _, l := range lines {
			out.WriteString(prefix + l + "\n")
		}
	}
	fmt.Fprintf(&out, "@@ line %d @@\n", start+1)
	emit("  ", x[max(0, start-around):start])

	lcs := make([][]int, len(mx)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(my)+1)
	}
	for i := len(mx) - 1; i >= 0; i-- {
		for j := len(my) - 1; j >= 0; j-- {
			if mx[i] == my[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	i, j := 0, 0
	for i < len(mx) || j < len(my) {
		switch {
		case i < len(mx) && j < len(my) && mx[i] == my[j]:
			emit("  ", mx[i:i+1])
			i, j = i+1, j+1
		case j == len(my) || i < len(mx) && lcs[i+1][j] >= lcs[i][j+1]:
			emit("- ", mx[i:i+1])
			i++
		default:
			emit("+ ", my[j:j+1])
			j++
		}
	}
	emit("  ", x[endX:min(len(x), endX+around)])
	return out.String()
}

func split(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	var doc any
	if json.Unmarshal(b, &doc) == nil {
		if out, err := json.MarshalIndent(doc, "", "  "); err == nil {
			b = out
		}
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}
