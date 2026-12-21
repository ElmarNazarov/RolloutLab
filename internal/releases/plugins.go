package releases

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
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

// ImportedContract is what a contract adapter produced for one contract.
type ImportedContract struct {
	API          *APIContract     `json:"api,omitempty"`
	Event        *ChannelContract `json:"event,omitempty"`
	Plugin       string           `json:"plugin"` // name@version
	PluginDigest string           `json:"pluginDigest"`
	SourceDigest string           `json:"sourceDigest"`
}

// ContractAdapter imports a foreign-format contract document (for example OpenAPI or AsyncAPI)
// into RolloutLab's api or event contract model. Adapters are pure data mappings.
type ContractAdapter interface {
	ContractKind() string
	Import(ctx context.Context, src []byte, c Contract) (ImportedContract, error)
}

// ContractResolver is implemented by plugin stores that also serve contract adapters.
type ContractResolver interface {
	ResolveContracts(pin PluginPin) (map[string]ContractAdapter, error)
}

var builtinKinds = map[string]bool{"sql": true, "backfill": true}

// builtinContractFormats are imported by the host itself into grpc contracts (RL-FR-15); a plugin
// may not claim them.
var builtinContractFormats = map[string]bool{grpcwire.FormatProto: true, grpcwire.FormatProtoset: true}

// importContracts fills api/event of contracts that name a foreign source document, using the
// contract adapters of pinned plugins. A contract whose format no pinned plugin handles stays
// unresolved (reported as missing input), never silently empty.
func (r *Registry) importContracts() error {
	need := false
	for _, c := range r.Contracts {
		if c.ContractKind == "grpc" {
			if c.Source == nil || !builtinContractFormats[c.Source.Format] {
				return domain.E(domain.CodeInvalidInput, "contract %s: grpc contracts are imported from source.format proto or protoset", c.ID)
			}
			if c.API != nil || c.Event != nil || c.DB != nil || c.Cache != nil {
				return domain.E(domain.CodeInvalidInput, "contract %s: a grpc contract carries no inline api/event/db/cache", c.ID)
			}
			continue
		}
		if c.Source != nil {
			need = true
			if c.API != nil || c.Event != nil {
				return domain.E(domain.CodeInvalidInput, "contract %s: source and inline api/event are exclusive", c.ID)
			}
			if c.ContractKind != "api" && c.ContractKind != "event" {
				return domain.E(domain.CodeInvalidInput, "contract %s: only api, event and grpc contracts can be imported from a source", c.ID)
			}
			if builtinContractFormats[c.Source.Format] {
				return domain.E(domain.CodeInvalidInput, "contract %s: source format %s imports grpc contracts only", c.ID, c.Source.Format)
			}
		}
	}
	ids := make([]string, 0, len(r.Contracts))
	for id := range r.Contracts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if c := r.Contracts[id]; c.ContractKind == "grpc" {
			if err := r.importGRPC(id, c); err != nil {
				return err
			}
		}
	}
	if !need {
		return nil
	}
	adapters := map[string]ContractAdapter{}
	if cr, ok := currentResolver().(ContractResolver); ok {
		for _, pin := range r.Project.Plugins {
			as, err := cr.ResolveContracts(pin)
			if err != nil {
				return err
			}
			for format, a := range as {
				if builtinContractFormats[format] {
					return domain.E(domain.CodePolicyDenied, "plugin %s may not replace the built-in %s contract format", pin.Name, format)
				}
				if _, dup := adapters[format]; dup {
					return domain.E(domain.CodeConflict, "two pinned plugins import contract format %s", format)
				}
				adapters[format] = a
			}
		}
	}
	for id, c := range r.Contracts {
		if c.Source == nil || c.ContractKind == "grpc" {
			continue
		}
		a, ok := adapters[c.Source.Format]
		if !ok {
			continue // resolve reports it as missing input
		}
		if a.ContractKind() != c.ContractKind {
			return domain.E(domain.CodeInvalidInput, "contract %s: format %s imports %s contracts, not %s", id, c.Source.Format, a.ContractKind(), c.ContractKind)
		}
		f, err := r.ReadFile(c.Source.File)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		im, err := a.Import(ctx, f.Data, c)
		cancel()
		if err != nil {
			return domain.E(domain.CodeInvalidInput, "contract %s: adapter %s: %v", id, c.Source.Format, err)
		}
		im.SourceDigest = f.Digest
		c.API, c.Event = im.API, im.Event
		r.Contracts[id] = c
		r.Imported[id] = im
	}
	return nil
}

// importGRPC parses a grpc contract's proto source or FileDescriptorSet with the built-in importer
// (RL-FR-15). The import digest binds every file read, so approval covers imported files too (RL-FR-05).
func (r *Registry) importGRPC(id string, c Contract) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	read := func(p string) ([]byte, error) {
		f, err := r.ReadFile(p)
		if err != nil {
			return nil, err
		}
		return f.Data, nil
	}
	var (
		model *grpcwire.Contract
		used  []string
		err   error
	)
	switch c.Source.Format {
	case grpcwire.FormatProto:
		model, used, err = grpcwire.ParseProto(ctx, c.Source.Root, c.Source.File, read)
	case grpcwire.FormatProtoset:
		var data []byte
		if data, err = read(c.Source.File); err == nil {
			model, err = grpcwire.ParseDescriptorSet(data)
			used = []string{c.Source.File}
		}
	}
	if err != nil {
		return domain.E(domain.CodeInvalidInput, "contract %s: %s source: %v", id, c.Source.Format, err)
	}
	parts := make([]string, 0, len(used))
	for _, p := range used {
		f, err := r.ReadFile(p)
		if err != nil {
			return err
		}
		parts = append(parts, f.Path+"@"+f.Digest)
	}
	sd, err := domain.Digest(parts)
	if err != nil {
		return err
	}
	c.GRPC = model
	r.Contracts[id] = c
	r.Imported[id] = ImportedContract{Plugin: grpcwire.ImporterID, PluginDigest: domain.SHA256([]byte(grpcwire.ImporterID)), SourceDigest: sd}
	return nil
}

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
