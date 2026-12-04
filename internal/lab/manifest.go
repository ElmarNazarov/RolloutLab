package lab

import (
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
			return dsnFor(in.Host)
		}
	}
	return DSN()
}

var urlEnv = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://`)

// rewriteEnv keeps non-secret configuration and replaces any URL pointing at a lab infra service
// with the lab DSN; every other URL is dropped (no egress anyway; avoids leaking real endpoints).
func rewriteEnv(env map[string]string, infra map[string]string) (map[string]string, []string) {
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
			u, err := url.Parse(v)
			if err == nil && infra[u.Hostname()] == "database" {
				out[k] = DSN()
			} else {
				dropped = append(dropped, k)
			}
		case secretKey.MatchString(k):
			out[k] = LabSecretValue
		default:
			out[k] = v
		}
	}
	return out, dropped
}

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
	infra := map[string]string{}
	for _, s := range inv.Infrastructure {
		infra[s.Name] = s.Role
	}
	hasDB := false
	for _, s := range inv.Infrastructure {
		img, err := pinned(s.Image)
		if err != nil {
			return m, nil, err
		}
		c := ContainerDecl{Name: s.Name, Image: img, Role: s.Role, MemoryMB: 1024, CPUs: 2}
		switch s.Role {
		case "database":
			if hasDB {
				return m, nil, domain.E(domain.CodeUnsupported, "more than one database in topology")
			}
			hasDB = true
			c.Name = DBHost
			c.Env = map[string]string{"POSTGRES_USER": DBUser, "POSTGRES_PASSWORD": LabSecretValue, "POSTGRES_DB": DBName}
			c.Port = 5432
			c.Command = []string{"postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "max_connections=200"}
		case "broker":
			c.Port = 5672
		case "cache":
			c.Port = 6379
		}
		m.Containers = append(m.Containers, c)
	}
	for _, s := range inv.Services {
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
			env, dropped := rewriteEnv(side.env, infra)
			for _, k := range dropped {
				notes = append(notes, fmt.Sprintf("%s@%s: env %s dropped (external endpoint)", s.Name, side.label, k))
			}
			role := "service"
			if s.Kind == "worker" {
				role = "worker"
			}
			m.Containers = append(m.Containers, ContainerDecl{
				Name: s.Name + "-" + side.label, Image: img, Role: role, Service: s.Name, Version: side.label,
				Env: env, Port: s.Port, Health: s.Health, MemoryMB: 512, CPUs: 1, Tmpfs: []string{"/tmp"},
			})
		}
	}
	if err := m.Validate(); err != nil {
		return m, nil, err
	}
	return m, notes, nil
}
