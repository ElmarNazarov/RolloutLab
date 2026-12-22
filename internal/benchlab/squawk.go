package benchlab

import (
	"bufio"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// SquawkImage is the static linter baseline, pinned by digest as in benchmarks/oss/comparison.
const SquawkImage = "ghcr.io/sbdchd/squawk:2.75.0@sha256:5c1fddeee26b652888ab773080539962ee39376a40b427be50109d973d167261"

// squawkHygiene are rules squawk reports on every migration file (timeouts), not about the change.
var squawkHygiene = []string{"require-lock-timeout", "require-statement-timeout"}

// squawkBreaking are the rules about compatibility with running code.
var squawkBreaking = []string{"ban-drop-column", "ban-drop-table", "renaming-column", "renaming-table", "adding-required-field",
	"adding-not-nullable-field", "ban-drop-not-null", "changing-column-type", "ban-drop-database"}

var squawkLine = regexp.MustCompile(`^\S+:\d+:\d+: (?:warning|error): ([a-z0-9-]+)\b`)

// ParseSquawk reads squawk's gcc reporter output into an arm outcome: the distinct rules found,
// whether any is more than timeout hygiene (Flagged) and whether any is a compatibility rule.
func ParseSquawk(out string) ArmOutcome {
	a := ArmOutcome{Status: StatusOK, Tool: SquawkImage, Findings: []string{}}
	seen := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		m := squawkLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m == nil || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		a.Findings = append(a.Findings, m[1])
		if !slices.Contains(squawkHygiene, m[1]) {
			a.Flagged = true
		}
		if slices.Contains(squawkBreaking, m[1]) {
			a.Breaking = true
		}
	}
	sort.Strings(a.Findings)
	return a
}
