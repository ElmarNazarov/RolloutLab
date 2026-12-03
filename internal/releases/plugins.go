package releases

import (
	"context"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// PluginPin activates an administrator-installed plugin for a project (RL-FR-33). The digest pins
// the exact installed tree; any other version or content is refused.
type PluginPin struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

// AdapterOutput is what a migration adapter produces: plain SQL that the trusted engine analyzes
// statically and executes in the lab like any approved sql recipe. Adapters never run commands.
type AdapterOutput struct {
	SQL              string `json:"sql"`
	Rollback         string `json:"rollback,omitempty"`
	NonTransactional bool   `json:"nonTransactional,omitempty"`
	Plugin           string `json:"plugin"` // name@version
	PluginDigest     string `json:"pluginDigest"`
}

// MigrationAdapter turns one migration file of a tool-specific format into AdapterOutput.
type MigrationAdapter interface {
	Transform(ctx context.Context, src []byte) (AdapterOutput, error)
}

// PluginResolver returns the adapters (by recipe kind) of an installed plugin matching the pin.
type PluginResolver interface {
	Resolve(pin PluginPin) (map[string]MigrationAdapter, error)
}

var (
	resolverMu     sync.RWMutex
	pluginResolver PluginResolver
)

// SetPluginResolver installs the host's plugin store (boot). nil disables plugins.
func SetPluginResolver(r PluginResolver) {
	resolverMu.Lock()
	defer resolverMu.Unlock()
	pluginResolver = r
}

func currentResolver() PluginResolver {
	resolverMu.RLock()
	defer resolverMu.RUnlock()
	return pluginResolver
}

var builtinKinds = map[string]bool{"sql": true, "backfill": true}

// activatePlugins resolves pinned plugins and transforms every recipe whose kind they handle.
func (r *Registry) activatePlugins() error {
	if len(r.Project.Plugins) == 0 {
		return nil
	}
	res := currentResolver()
	adapters := map[string]MigrationAdapter{}
	for _, pin := range r.Project.Plugins {
		if res == nil {
			return domain.E(domain.CodePolicyDenied, "project pins plugin %s@%s but this host has no plugin store; an administrator must install it", pin.Name, pin.Version)
		}
		as, err := res.Resolve(pin)
		if err != nil {
			return err
		}
		for kind, a := range as {
			if builtinKinds[kind] {
				return domain.E(domain.CodePolicyDenied, "plugin %s may not replace the built-in %s recipe kind", pin.Name, kind)
			}
			if _, dup := adapters[kind]; dup {
				return domain.E(domain.CodeConflict, "two pinned plugins handle recipe kind %s", kind)
			}
			adapters[kind] = a
		}
	}
	for _, rc := range r.Project.Recipes {
		a, ok := adapters[rc.Kind]
		if !ok {
			continue
		}
		if rc.File == "" {
			return domain.E(domain.CodeInvalidInput, "recipe %s: %s recipe requires file", rc.ID, rc.Kind)
		}
		f, err := r.ReadFile(rc.File)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := a.Transform(ctx, f.Data)
		cancel()
		if err != nil {
			return domain.E(domain.CodeInvalidInput, "recipe %s: adapter %s: %v", rc.ID, rc.Kind, err)
		}
		r.Adapted[rc.ID] = out
	}
	return nil
}
