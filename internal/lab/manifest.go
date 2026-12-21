package lab

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
)

// Labs use a fixed, ephemeral database identity. Repository credentials are never reused.
const (
	DBUser = "app"
	DBName = "app"
	DBHost = "postgres"
)

// DSN is the database URL valid for services inside the lab network.
func DSN() string { return dsnFor(DBHost) }

func dsnFor(host string) string {
	return (&url.URL{Scheme: "postgresql", User: url.UserPassword(DBUser, LabSecretValue), Host: host + ":5432", Path: DBName}).String() + "?sslmode=disable"
}

// WorkerDSN is the database URL the worker uses for this lab. It names the lab's own database
// container, so a worker attached to several lab networks never reaches another lab's database.
func (l *Lab) WorkerDSN() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, in := range l.Instances {
		if in.Role == "database" {
			if in.Engine == EngineMySQL {
				return mysqlDSN("mysql", in.Host)
			}
			return dsnFor(in.Host)
		}
	}
	return DSN()
}

var urlEnv = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*://`)

// keywordDSN matches key=value credential assignments inside a value: libpq keyword DSNs
// ("host=x user=y password=z"), option strings ("-Dspring.datasource.password=z", "-Dpassword=z",
// "--password=z") and URL query parameters ("?token=z"). The key may follow a separator
// (. - _ ; & ?) or a JVM -D.
var keywordDSN = regexp.MustCompile(`(?i)(^|[\s.;&?_-]|-D)(password|passwd|pwd|sslpassword|secret|token|api[_-]?key|access[_-]?key|private[_-]?key)\s*=`)

// credentialValue matches values that are credentials whatever their key: private keys, JWTs and
// well-known access-key shapes.
var credentialValue = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(AKIA|ASIA)[0-9A-Z]{12,}\b|\bgh[pousr]_[A-Za-z0-9]{20,}\b|\bxox[abprs]-[A-Za-z0-9-]{10,}\b|\bsk_live_[A-Za-z0-9]{10,}\b|\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]*`)

// credentialParam reports whether a URL query parameter name carries a credential.
func credentialParam(k string) bool {
	return secretKey.MatchString(k) || keywordDSN.MatchString(k+"=")
}

// embeddedCredential reports whether v carries a credential in its value (URL userinfo password,
// keyword DSN password, key material) and returns the embedded password when it can tell.
func embeddedCredential(v string) (string, bool) {
	if urlEnv.MatchString(v) {
		if u, err := url.Parse(v); err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok {
				return pw, true
			}
		}
	}
	if m := keywordDSN.FindStringIndex(v); m != nil {
		rest := strings.TrimLeft(v[m[1]:], " ")
		if i := strings.IndexAny(rest, " \t&;"); i >= 0 {
			rest = rest[:i]
		}
		return strings.Trim(rest, "'"), true
	}
	if credentialValue.MatchString(v) {
		return v, true
	}
	if jsonCredential(v) || opaqueToken(v) {
		return v, true
	}
	return "", false
}

// jsonCredential reports whether v is a JSON document with a non-empty value under a key that
// names a credential, at any depth (RL-NFR-12).
func jsonCredential(v string) bool {
	t := strings.TrimSpace(v)
	if !strings.HasPrefix(t, "{") && !strings.HasPrefix(t, "[") {
		return false
	}
	var doc any
	if json.Unmarshal([]byte(t), &doc) != nil {
		return false
	}
	var walk func(x any, depth int) bool
	walk = func(x any, depth int) bool {
		if depth > 32 {
			return true // pathological nesting: treat as opaque
		}
		switch n := x.(type) {
		case map[string]any:
			for k, val := range n {
				if s, ok := val.(string); ok && s != "" && s != LabSecretValue && (secretKey.MatchString(k) || jsonSecretKey.MatchString(k)) {
					return true
				}
				if walk(val, depth+1) {
					return true
				}
			}
		case []any:
			for _, val := range n {
				if walk(val, depth+1) {
					return true
				}
			}
		case string:
			return opaqueToken(n) || credentialValue.MatchString(n)
		}
		return false
	}
	return walk(doc, 0)
}

// jsonSecretKey adds camelCase credential names (apiKey, accessKey, clientSecret) to secretKey.
var jsonSecretKey = regexp.MustCompile(`(?i)(apikey|accesskey|clientsecret|privatekey|bearer)`)

// opaqueToken reports values that look like generated secrets whatever their key: at least 32
// characters of a token alphabet (base64 or base64url) mixing upper case, lower case and digits.
// Hex digests, UUIDs, paths, host names and ordinary words do not qualify (RL-NFR-12).
func opaqueToken(v string) bool {
	if len(v) < 32 || len(v) > 4096 || v[0] == '/' || v[0] == '-' {
		return false // paths and option strings are configuration
	}
	var upper, lower, digit bool
	for _, r := range v {
		switch {
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		case r == '+' || r == '/' || r == '=' || r == '_' || r == '-':
		default:
			return false
		}
	}
	return upper && lower && digit
}

func hasCredential(v string) bool {
	_, ok := embeddedCredential(v)
	return ok
}

// labURL rewrites a URL that points at an in-lab host; ok is false for every other URL.
// Database URLs become the lab DSN; broker URLs get the ephemeral lab identity; cache and
// service URLs lose any userinfo. Repository credentials never survive.
func labURL(v string, hosts map[string]string) (string, bool) {
	return labURLFor(v, hosts, EnginePostgres)
}

// labURLFor is labURL for a lab whose database runs dbEngine (RL-FR-11).
func labURLFor(v string, hosts map[string]string, dbEngine string) (string, bool) {
	u, err := url.Parse(v)
	if err != nil {
		return "", false
	}
	role, ok := hosts[u.Hostname()]
	if !ok {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch role {
	case "database":
		if dbEngine == EngineMySQL {
			return mysqlDSN(u.Scheme, DBHostMySQL), true
		}
		return DSN(), true
	case "broker":
		// The lab broker only knows the ephemeral identity (no guest account), so every broker
		// URL gets it, with or without userinfo in the repository value.
		u.User = url.UserPassword(DBUser, LabSecretValue)
	default:
		u.User = nil
	}
	// Credentials passed as query parameters (?password=, ?token=) never survive.
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if credentialParam(k) {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}

// rewriteEnv keeps non-secret configuration and rewrites URLs that point at lab hosts (see
// labURL). Every other URL, every value that embeds a credential and every credential-looking key
// is dropped or replaced by the ephemeral lab secret (no egress anyway; avoids leaking real
// endpoints and repository credentials, RL-FR-11, RL-NFR-12).
func rewriteEnv(env map[string]string, hosts map[string]string) (map[string]string, []string) {
	return rewriteEnvFor(env, hosts, EnginePostgres)
}

// rewriteEnvFor is rewriteEnv for a lab whose database runs dbEngine.
func rewriteEnvFor(env map[string]string, hosts map[string]string, dbEngine string) (map[string]string, []string) {
	out := map[string]string{}
	var dropped []string
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := env[k]
		switch {
		case urlEnv.MatchString(v):
			if nv, ok := labURLFor(v, hosts, dbEngine); ok {
				out[k] = nv
			} else {
				dropped = append(dropped, k)
			}
		case hasCredential(v):
			dropped = append(dropped, k)
		case secretKey.MatchString(k):
			out[k] = LabSecretValue
		default:
			out[k] = v
		}
	}
	return out, dropped
}

// UnknownNotePrefix starts every Build note about a topology component that is not modelled in
// the lab (out-of-scope job, unsupported role, unpinned out-of-scope image). Such a component was
// never rehearsed: callers must treat these notes as UNKNOWN coverage, never as pass (RL-FR-11).
const UnknownNotePrefix = "UNKNOWN: "

// Unmodeled returns the notes that name a component missing from the lab (see UnknownNotePrefix).
func Unmodeled(notes []string) []string {
	var out []string
	for _, n := range notes {
		if strings.HasPrefix(n, UnknownNotePrefix) {
			out = append(out, n)
		}
	}
	return out
}

// FixedVersion is the version label of out-of-scope services: they run unchanged (one replica)
// next to the services under test so in-scope services can reach them.
const FixedVersion = "fixed"

// Build creates the manifest for a release: one template per service version plus infrastructure.
// images maps a topology image reference to its immutable digest reference.
func Build(labID, project string, inv *inventory.Inventory, images map[string]string, leaseSeconds int) (Manifest, []string, error) {
	m := Manifest{APIVersion: ManifestVersion, LabID: labID, Project: project, LeaseSeconds: leaseSeconds}
	m.Network.Internal = true
	var notes []string
	pinned := func(img string) (string, error) {
		if strings.Contains(img, "@sha256:") || strings.HasPrefix(img, "sha256:") {
			return img, nil
		}
		if d, ok := images[img]; ok {
			return d, nil
		}
		return "", domain.E(domain.CodeInvalidInput, "image %s is not pinned to a digest", img)
	}
	// hosts maps every name reachable inside the lab to its role (infra, out-of-scope services and
	// the stable service alias of in-scope services).
	hosts := map[string]string{}
	for _, s := range inv.Infrastructure {
		hosts[s.Name] = s.Role
	}
	for _, s := range inv.Services {
		hosts[s.Name] = "service"
	}
	hasDB := false
	// The database engine decides the lab container, the DSN services get and the probes
	// (RL-FR-11); an engine without a lab implementation is UNSUPPORTED, never run as another.
	dbEngine := EnginePostgres
	for _, s := range inv.Infrastructure {
		if s.Role == "database" {
			e, err := databaseEngine(s.Image)
			if err != nil {
				return m, nil, domain.Wrap(domain.CodeUnsupported, err, "database %s", s.Name)
			}
			dbEngine = e
			break
		}
	}
	for _, s := range inv.Infrastructure {
		switch s.Role {
		case "database", "broker", "cache":
		case "service", "worker":
			// Out-of-scope application services run unchanged at a fixed version (RL-FR-11).
			img, err := pinned(s.Image)
			if err != nil {
				notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"out-of-scope %s %s not started in the lab: %v", s.Role, s.Name, err))
				delete(hosts, s.Name)
				continue
			}
			env, dropped := rewriteEnvFor(s.Env, hosts, dbEngine)
			for _, k := range dropped {
				notes = append(notes, fmt.Sprintf("%s@%s: env %s dropped (external endpoint or credential)", s.Name, FixedVersion, k))
			}
			m.Containers = append(m.Containers, ContainerDecl{Name: s.Name, Image: img, ImageRef: s.Image, Role: s.Role, Service: s.Name, Version: FixedVersion,
				Env: env, Port: s.Port, Health: s.Health, Protocol: s.Protocol, MemoryMB: 512, CPUs: 1, Tmpfs: scratch(s.Writable)})
			continue
		default:
			notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"out-of-scope %s %s is not modeled in the lab (role %q not supported)", kindOf(s.Role), s.Name, s.Role))
			delete(hosts, s.Name)
			continue
		}
		img, err := pinned(s.Image)
		if err != nil {
			return m, nil, err
		}
		c := ContainerDecl{Name: s.Name, Image: img, ImageRef: s.Image, Role: s.Role, MemoryMB: 1024, CPUs: 2, Tmpfs: scratch(s.Writable)}
		switch s.Role {
		case "database":
			if hasDB {
				return m, nil, domain.E(domain.CodeUnsupported, "more than one database in topology")
			}
			hasDB = true
			databaseDecl(&c, dbEngine)
		case "broker":
			c.Port = 5672
			// Broker URLs are rewritten to this identity (labURL).
			c.Env = map[string]string{"RABBITMQ_DEFAULT_USER": DBUser, "RABBITMQ_DEFAULT_PASS": LabSecretValue}
			if isApacheKafka(s.Image) {
				// Single-node KRaft broker on the lab network (RL-FR-16): broker and controller in
				// one process, replication factor 1; the entrypoint renders its configuration into
				// a tmpfs (the rootfs is read-only) and the data directory is a capped tmpfs.
				c.Engine = EngineKafka
				c.Port = KafkaPort
				c.MemoryMB = 1536
				c.Env = kafkaEnv(c.Name)
				c.Tmpfs = append(c.Tmpfs, append(kafkaWritable, kafkaNativeDir)...)
			} else if imageIs(s.Image, "rabbitmq") {
				// The management API delivers workload events to lab channels (RL-FR-16). The
				// plugins file lives on the data tmpfs: the root filesystem is read-only.
				c.Engine = EngineRabbitMQ
				c.Env["RABBITMQ_ENABLED_PLUGINS_FILE"] = "/var/lib/rabbitmq/enabled_plugins"
				c.Env["RABBITMQ_ENABLED_PLUGINS"] = "rabbitmq_management"
			} else {
				notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"out-of-scope broker %s (image %s) is neither a RabbitMQ nor an apache/kafka broker: lab events are not delivered to it", s.Name, s.Image))
			}
		case "cache":
			c.Port = 6379
			switch {
			case imageIs(s.Image, "redis") || imageIs(s.Image, "valkey"):
				c.Engine = EngineRedis
			case imageIs(s.Image, "memcached"):
				c.Engine = EngineMemcached
				c.Port = MemcachedPort
			default:
				notes = append(notes, fmt.Sprintf(UnknownNotePrefix+"out-of-scope cache %s (image %s) is neither a Redis-protocol cache nor Memcached: seeding, flag mirroring and invalidation are not exercised", s.Name, s.Image))
			}
		}
		m.Containers = append(m.Containers, c)
	}
	for _, s := range inv.Services {
		if s.Port <= 0 {
			// RL-FR-11: replicas under test are probed for readiness over HTTP; without a port the
			// probe can never succeed, so refuse the manifest instead of waiting for a deadline.
			return m, nil, domain.E(domain.CodeUnsupported, "%s %s declares no rolloutlab.io/port: the lab probes readiness over HTTP (add rolloutlab.io/port and rolloutlab.io/health)", s.Kind, s.Name)
		}
		for _, side := range []struct {
			label, image string
			env          map[string]string
		}{{"old", s.OldImage, s.OldEnv}, {"new", s.NewImage, s.NewEnv}} {
			if side.label == "new" && s.NewImage == s.OldImage {
				continue
			}
			img, err := pinned(side.image)
			if err != nil {
				return m, nil, err
			}
			env, dropped := rewriteEnvFor(side.env, hosts, dbEngine)
			for _, k := range dropped {
				notes = append(notes, fmt.Sprintf("%s@%s: env %s dropped (external endpoint or credential)", s.Name, side.label, k))
			}
			role := "service"
			if s.Kind == "worker" {
				role = "worker"
			}
			m.Containers = append(m.Containers, ContainerDecl{
				Name: s.Name + "-" + side.label, Image: img, ImageRef: side.image, Role: role, Service: s.Name, Version: side.label,
				Env: env, Port: s.Port, Health: s.Health, Protocol: s.Protocol, MemoryMB: 512, CPUs: 1, Tmpfs: scratch(s.Writable),
			})
		}
	}
	if err := m.Validate(); err != nil {
		return m, nil, err
	}
	return m, notes, nil
}

// imageIs reports whether an image reference names the given repository (last path element,
// before tag or digest), e.g. "docker.io/library/rabbitmq:4.0-alpine" is "rabbitmq".
func imageIs(ref, repo string) bool {
	r := strings.ToLower(ref)
	if i := strings.Index(r, "@"); i >= 0 {
		r = r[:i]
	}
	if i := strings.LastIndex(r, "/"); i >= 0 {
		r = r[i+1:]
	}
	if i := strings.Index(r, ":"); i >= 0 {
		r = r[:i]
	}
	return r == repo
}

// imageRepo returns the repository path of an image reference without registry host, tag or
// digest, e.g. "docker.io/apache/kafka:3.9.0" is "apache/kafka".
func imageRepo(ref string) string {
	r := strings.ToLower(ref)
	if i := strings.Index(r, "@"); i >= 0 {
		r = r[:i]
	}
	if i := strings.LastIndex(r, ":"); i > strings.LastIndex(r, "/") {
		r = r[:i]
	}
	if parts := strings.SplitN(r, "/", 2); len(parts) == 2 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		r = parts[1]
	}
	return r
}

// isApacheKafka reports the Apache Kafka images whose entrypoint the lab knows how to harden
// (RL-FR-16). Other Kafka-compatible images stay UNKNOWN.
func isApacheKafka(ref string) bool {
	r := imageRepo(ref)
	return r == "apache/kafka" || r == "apache/kafka-native"
}

// scratch is /tmp plus the paths the workload declares writable (RL-FR-11): each becomes a
// size-capped tmpfs over the read-only rootfs.
func scratch(writable []string) []string {
	out := []string{"/tmp"}
	for _, p := range writable {
		if p != "/tmp" {
			out = append(out, p)
		}
	}
	return out
}

func kindOf(role string) string {
	if role == "job" {
		return "job"
	}
	return "workload"
}
