package inventory

import (
	"strings"
)

// DatabaseImage names the engine and version of a database image reference from its repository
// and tag (RL-FR-11, RL-NFR-16): "postgres:16.10-bookworm" is ("postgres", "16.10"),
// "docker.io/library/mysql:8.4.6" is ("mysql", "8.4.6"). The version is "" when the tag does not
// start with a version (latest, digest-only references); engine is "" for unknown repositories.
func DatabaseImage(image string) (engine, version string) {
	r := strings.ToLower(image)
	if i := strings.Index(r, "@"); i >= 0 {
		r = r[:i]
	}
	repo, tag := r, ""
	if i := strings.LastIndex(r, ":"); i > strings.LastIndex(r, "/") {
		repo, tag = r[:i], r[i+1:]
	}
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	switch repo {
	case "postgres", "postgis":
		engine = "postgres"
	case "mysql":
		engine = "mysql"
	case "mariadb":
		engine = "mariadb"
	default:
		return "", ""
	}
	end := 0
	for end < len(tag) && (tag[end] >= '0' && tag[end] <= '9' || (tag[end] == '.' && end > 0)) {
		end++
	}
	return engine, strings.TrimRight(tag[:end], ".")
}

// Major is the major version of a dotted version ("16.10" is "16"; "" stays "").
func Major(version string) string {
	major, _, _ := strings.Cut(version, ".")
	return major
}

// DatabaseEngine is the engine of the topology database ("" when there is none or it is not a
// known engine).
func (inv *Inventory) DatabaseEngine() string {
	for _, s := range inv.Infrastructure {
		if s.Role == "database" {
			e, _ := DatabaseImage(s.Image)
			return e
		}
	}
	return ""
}
