// Package report writes measured results into the README. It is how numbers
// get there; nobody types them.
package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"tidegate/sim/bench"
	"tidegate/sim/evalset"
	"tidegate/sim/replays"
)

// Update replaces the text between "<!-- results:NAME -->" and
// "<!-- /results -->" for every section. Missing results leave a blank table.
func Update(readme, dir string) error {
	b, err := os.ReadFile(readme)
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(b), "\r\n", "\n")
	for name, render := range map[string]func(string) (string, error){
		"replays": replayTable, "numbers": numbers, "storms": storms, "faults": faults, "risk": riskTable,
	} {
		out, err := render(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		open, end := "<!-- results:"+name+" -->\n", "<!-- /results -->"
		start := strings.Index(text, open)
		if start < 0 {
			return fmt.Errorf("%s has no section %q", readme, open)
		}
		start += len(open)
		stop := strings.Index(text[start:], end)
		if stop < 0 {
			return fmt.Errorf("section %s is never closed", name)
		}
		text = text[:start] + out + text[start+stop:]
	}
	return os.WriteFile(readme, []byte(text), 0o644)
}

// load reads one result file. found is false when it was never measured.
func load(dir, name string, v any) (found bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, name+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(b, v)
}

func table(head []string, rows [][]string) string {
	var b strings.Builder
	line := func(cells []string) { b.WriteString("| " + strings.Join(cells, " | ") + " |\n") }
	line(head)
	line(strings.Split(strings.Repeat("---,", len(head)-1)+"---", ","))
	for _, r := range rows {
		line(r)
	}
	return b.String()
}

func thousands(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func replayTable(dir string) (string, error) {
	var rows [][]string
	for _, rp := range replays.All {
		var rs []replays.Result
		if _, err := load(dir, "replay-"+rp.Name, &rs); err != nil {
			return "", err
		}
		for _, r := range rs {
			recovery := "not within " + fmt.Sprintf("%.0f s", r.WindowSec)
			switch {
			case r.Exposed == 0:
				recovery = "never broken"
			case r.Recovered:
				recovery = fmt.Sprintf("%.1f s", r.RecoverySec)
			}
			rows = append(rows, []string{"`" + rp.Name + "`", string(r.Mode), fmt.Sprintf("%d of %d (%.0f%%)", r.Exposed, r.Fleet, 100*float64(r.Exposed)/float64(r.Fleet)),
				thousands(r.Failed), thousands(r.Silent), recovery})
		}
	}
	return table([]string{"Replay", "Mode", "Servers exposed", "Failed requests", "Wrong answers", "Time to recover"}, rows), nil
}

func numbers(dir string) (string, error) {
	var rows [][]string
	add := func(what, value, command string) { rows = append(rows, []string{what, value, "`" + command + "`"}) }

	var fa bench.FalseAlarms
	found, err := load(dir, "false-alarms", &fa)
	if err != nil {
		return "", err
	}
	v := ""
	if found {
		v = fmt.Sprintf("%d of %d harmless rollouts stopped", fa.FalseAlarms, fa.Rollouts)
	}
	add("False alarms", v, "tidegate-sim false-alarms")

	var fo bench.FanOut
	if found, err = load(dir, "fanout", &fo); err != nil {
		return "", err
	}
	v = ""
	if found {
		v = fmt.Sprintf("p50 %.0f ms, p99 %.0f ms, slowest %.0f ms, to %s agents", fo.P50Ms, fo.P99Ms, fo.MaxMs, thousands(int64(fo.Agents)))
	}
	add("Delivery of an approved 16 KiB version", v, "tidegate-sim fanout")

	var f bench.Failover
	if found, err = load(dir, "failover", &f); err != nil {
		return "", err
	}
	v = ""
	if found {
		v = fmt.Sprintf("p50 %.1f s, slowest %.1f s (lease %.0f s); %d of %d rollouts skipped or repeated a wave", f.P50Sec, f.MaxSec, f.LeaseTTLSec, f.WavesSkipped, f.Runs)
	}
	add("Takeover after the driving replica is killed", v, "tidegate-sim failover")
	return table([]string{"What", "Result", "Command"}, rows), nil
}

func storms(dir string) (string, error) {
	var rows [][]string
	var fo bench.FanOut
	if _, err := load(dir, "fanout", &fo); err != nil {
		return "", err
	}
	for _, r := range fo.Reconnect {
		rows = append(rows, []string{fmt.Sprintf("%s agents reconnect", thousands(int64(fo.Agents))), r.Backoff, fmt.Sprintf("%.1f s", r.AllBackSec), fmt.Sprintf("%.0f", r.Attempts), fmt.Sprintf("%.0f", r.Rejected)})
	}
	var st []bench.Stampede
	if _, err := load(dir, "stampede", &st); err != nil {
		return "", err
	}
	for _, s := range st {
		back := fmt.Sprintf("%.1f s", s.AllUpSec)
		if s.AllUpSec < 0 {
			back = "not within the limit"
		}
		rows = append(rows, []string{fmt.Sprintf("%s servers restart, datastore serves %d reads/s", thousands(int64(s.Servers)), s.CapacityRPS), s.Retry, back, thousands(int64(s.Reads)), thousands(int64(s.Reads - s.Servers))})
	}
	return table([]string{"Situation", "Retry", "All back after", "Attempts", "Refused"}, rows), nil
}

// queryError is the part of a message that names local ports.
var queryError = regexp.MustCompile(`: Post "[^"]*": [^)]*`)

func faults(dir string) (string, error) {
	var fs []bench.Fault
	if _, err := load(dir, "faults", &fs); err != nil {
		return "", err
	}
	var rows [][]string
	for _, f := range fs {
		result := "as designed"
		if !f.OK {
			result = "**not as designed**"
		}
		rows = append(rows, []string{f.Name, queryError.ReplaceAllString(f.Observed, ""), result})
	}
	return table([]string{"Fault", "Observed", "Result"}, rows), nil
}

func riskTable(dir string) (string, error) {
	var r evalset.Result
	found, err := load(dir, "risk", &r)
	if err != nil {
		return "", err
	}
	row := func(name string, q *evalset.Quality) []string {
		if q == nil {
			return []string{name, "", "", ""}
		}
		return []string{name, fmt.Sprintf("%.1f of %d", q.InTop, r.Harmful), fmt.Sprintf("%.0f%%", 100*q.Overall), fmt.Sprintf("%.0f%%", 100*q.SameKey)}
	}
	rows := [][]string{{"Random order", "4.0 of 20", "50%", "50%"}}
	if found {
		rows = append(rows, row("Plain score", &r.Plain))
	}
	rows = append(rows, row("Plain score and LLM review", r.Reviewed))
	return table([]string{"Order by", "Harmful changes in the riskiest 20%", "Harmful scored above harmless, all pairs", "Same, on the same key"}, rows), nil
}
