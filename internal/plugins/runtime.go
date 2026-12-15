package plugins

import (
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RuntimeAdapterSpec declares a runtime adapter (runtime-adapter/v1): a local container engine
// that speaks a built-in driver protocol (v1: the Docker Engine API, for example rootless Docker or
// Podman's compatible service). It carries no code: the trusted host driver runs the lab with the
// same isolation (internal networks, read-only rootfs, dropped capabilities, leases, reaper). Only
// local unix sockets are accepted, so a plugin can never point the lab at a remote engine.
type RuntimeAdapterSpec struct {
	Kind      string   `json:"kind"`
	Driver    string   `json:"driver"`    // docker-api
	Endpoints []string `json:"endpoints"` // unix:///abs/path; one "*" path segment allowed (e.g. /run/user/*/podman/podman.sock)
	Rootless  bool     `json:"rootless,omitempty"`
}

// RuntimeAdapter is a validated runtime adapter.
type RuntimeAdapter struct {
	Spec   RuntimeAdapterSpec
	Plugin string
	Digest string
}

func checkRuntimeAdapter(s RuntimeAdapterSpec) error {
	if s.Driver != "docker-api" {
		return fmt.Errorf("runtime adapter %s: driver %q is not supported (docker-api)", s.Kind, s.Driver)
	}
	if len(s.Endpoints) == 0 {
		return fmt.Errorf("runtime adapter %s: no endpoints", s.Kind)
	}
	for _, e := range s.Endpoints {
		if err := localEndpoint(e); err != nil {
			return fmt.Errorf("runtime adapter %s: %v", s.Kind, err)
		}
	}
	return nil
}

// localEndpoint accepts only unix:///absolute/clean/path with at most one "*" segment.
func localEndpoint(e string) error {
	u, err := url.Parse(e)
	if err != nil || u.Scheme != "unix" || u.Host != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("endpoint %q: only local unix:///path sockets are allowed (no tcp, no remote engines)", e)
	}
	p := u.Path
	if !path.IsAbs(p) || path.Clean(p) != p || strings.Contains(p, "..") || len(p) > 200 {
		return fmt.Errorf("endpoint %q: path must be absolute and clean", e)
	}
	stars := 0
	for _, seg := range strings.Split(p, "/") {
		if strings.Contains(seg, "*") {
			if seg != "*" {
				return fmt.Errorf("endpoint %q: \"*\" must be a whole path segment", e)
			}
			stars++
		}
		if strings.ContainsAny(seg, "?[]\\") {
			return fmt.Errorf("endpoint %q: only \"*\" is allowed as a wildcard", e)
		}
	}
	if stars > 1 {
		return fmt.Errorf("endpoint %q: at most one \"*\" segment", e)
	}
	return nil
}

// Endpoint returns the first declared endpoint whose socket exists on this host (globs expanded in
// sorted order), or an error naming what was tried. exists is injected for tests.
func (a *RuntimeAdapter) Endpoint(exists func(string) bool) (string, error) {
	for _, e := range a.Spec.Endpoints {
		p := strings.TrimPrefix(e, "unix://")
		cands := []string{p}
		if strings.Contains(p, "*") {
			m, _ := filepath.Glob(p)
			slices.Sort(m)
			cands = m
		}
		for _, c := range cands {
			if exists(c) {
				return "unix://" + c, nil
			}
		}
	}
	return "", domain.E(domain.CodeUnsupported, "runtime adapter %s (%s): none of the endpoints %v exists on this host", a.Spec.Kind, a.Plugin, a.Spec.Endpoints)
}
