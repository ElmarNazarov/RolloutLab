package releases

import (
	"path"
	"regexp"
	"strings"
)

// Flyway SQL migration file kinds (RL-FR-13).
const (
	FlywayVersioned  = "versioned"
	FlywayRepeatable = "repeatable"
	FlywayUndo       = "undo"
)

// FlywayFile is a classified Flyway SQL migration file name.
type FlywayFile struct {
	Kind string
	// Version is the dotted version of a versioned (V) or undo (U) script ("" for repeatable).
	Version string
	// Script is the base file name Flyway records in its schema history.
	Script string
}

var reFlywayFile = regexp.MustCompile(`^([VUR])([0-9]+(?:[._][0-9]+)*)?__[A-Za-z0-9][A-Za-z0-9_.-]*\.sql$`)

// ParseFlywayFile classifies a Flyway SQL file name: V<version>__<desc>.sql (versioned),
// U<version>__<desc>.sql (undo of that version) and R__<desc>.sql (repeatable). Callback and Java
// migrations, and names without the mandatory parts, return false.
func ParseFlywayFile(file string) (FlywayFile, bool) {
	base := path.Base(file)
	m := reFlywayFile.FindStringSubmatch(base)
	if m == nil {
		return FlywayFile{}, false
	}
	f := FlywayFile{Version: strings.ReplaceAll(m[2], "_", "."), Script: base}
	switch m[1] {
	case "V":
		f.Kind = FlywayVersioned
	case "U":
		f.Kind = FlywayUndo
	default:
		f.Kind = FlywayRepeatable
	}
	if (f.Kind == FlywayRepeatable) != (f.Version == "") {
		return FlywayFile{}, false
	}
	return f, true
}
