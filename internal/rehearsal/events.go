package rehearsal

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// Channel topology, encodings, out-of-order delivery, old-format corpora and cache conventions
// from the approved contracts (RL-FR-16, RL-FR-17).

// corpusBase offsets the sequence numbers of replayed corpus events past any planned request.
const corpusBase = 1_000_000

// corpusDecl is an old-format corpus declared by the contract that writes Class on Channel.
type corpusDecl struct {
	Channel, Class, File string
	Entries              []map[string]any
}

// cacheDecl is a cache channel's key convention.
type cacheDecl struct {
	KeyPattern string
	Flags      bool
}

// seedEntry is one old-shape cache entry the lab writes before the old revision starts.
type seedEntry struct {
	Channel, Key, Value string
}

// channelTopology is what the lab needs to drive channels as the contracts declare them.
type channelTopology struct {
	routes     map[string]lab.ChannelRoute
	codecs     *workload.Codecs
	outOfOrder map[string]bool
	// readers maps an event channel to the service versions that consume it.
	readers map[string][]inventory.VersionUsage
	corpora []corpusDecl
	caches  map[string]cacheDecl
	seeds   []seedEntry
	// problems are contract features the lab cannot honour (UNSUPPORTED, never PASS).
	problems []string
}

// newChannelTopology derives routes, codecs, out-of-order channels, readers, corpora and cache
// conventions from the approved contracts summarised in the inventory. corpora maps a corpus file
// to its parsed entries (Env.Corpora).
func newChannelTopology(inv *inventory.Inventory, corpora map[string][]map[string]any) channelTopology {
	t := channelTopology{routes: map[string]lab.ChannelRoute{}, codecs: &workload.Codecs{KeyFields: map[string]string{}},
		outOfOrder: map[string]bool{}, readers: map[string][]inventory.VersionUsage{}, caches: map[string]cacheDecl{}}
	if inv == nil {
		return t
	}
	usage := append([]inventory.VersionUsage(nil), inv.Usage...)
	sort.SliceStable(usage, func(i, j int) bool {
		if usage[i].Service != usage[j].Service {
			return usage[i].Service < usage[j].Service
		}
		return usage[i].Version < usage[j].Version
	})
	ooo := map[string][2]int{} // channel -> (contracts, contracts allowing out-of-order)
	seenBinding := map[string]bool{}
	seenCorpus := map[string]bool{}
	for _, u := range usage {
		for _, c := range u.Channels {
			if c.Kind == "cache" {
				d := t.caches[c.Channel]
				if c.KeyPattern != "" && d.KeyPattern == "" {
					d.KeyPattern = c.KeyPattern
				}
				d.Flags = d.Flags || c.Flags
				t.caches[c.Channel] = d
				if u.Version == "old" {
					for _, s := range c.Seed {
						t.seeds = append(t.seeds, seedEntry{Channel: c.Channel, Key: lab.KeyFor(c.Channel, c.KeyPattern, s.Key), Value: seedValue(s.Value)})
					}
				}
				continue
			}
			if c.Kind != "queue" {
				continue
			}
			n := ooo[c.Channel]
			n[0]++
			if c.OutOfOrderAllowed {
				n[1]++
			}
			ooo[c.Channel] = n
			r := t.routes[c.Channel]
			if c.Exchange != nil && r.Exchange == "" {
				r.Exchange, r.ExchangeType = c.Exchange.Name, c.Exchange.Type
			}
			if c.Writes != "" {
				if c.RoutingKey != "" {
					if r.RoutingKeys == nil {
						r.RoutingKeys = map[string]string{}
					}
					r.RoutingKeys[c.Writes] = c.RoutingKey
				}
				if c.Encoding == "avro" {
					e, err := workload.NewAvroEncoding(c.AvroSchema)
					if err != nil {
						t.codecs.SetBroken(c.Channel, c.Writes, err)
						t.problems = append(t.problems, fmt.Sprintf("event class %s on %s (%s@%s): %v", c.Writes, c.Channel, u.Service, u.Version, err))
					} else if _, dup := t.codecs.Avro(c.Channel, c.Writes); !dup {
						t.codecs.SetAvro(c.Channel, c.Writes, e)
					}
				}
				if c.Corpus != "" && !seenCorpus[c.Corpus] {
					seenCorpus[c.Corpus] = true
					entries, ok := corpora[c.Corpus]
					if !ok {
						t.problems = append(t.problems, fmt.Sprintf("corpus %s of %s@%s was not loaded", c.Corpus, u.Service, u.Version))
					} else {
						t.corpora = append(t.corpora, corpusDecl{Channel: c.Channel, Class: c.Writes, File: c.Corpus, Entries: entries})
					}
				}
			}
			if c.KeyField != "" && t.codecs.KeyFields[c.Channel] == "" {
				t.codecs.KeyFields[c.Channel] = c.KeyField
			}
			if c.Partitions > r.Partitions {
				r.Partitions = c.Partitions
			}
			if len(c.Reads) > 0 || c.Writes == "" {
				t.readers[c.Channel] = append(t.readers[c.Channel], inventory.VersionUsage{Service: u.Service, Version: u.Version})
				if c.ConsumerGroup != "" && !contains(r.Groups, c.ConsumerGroup) {
					r.Groups = append(r.Groups, c.ConsumerGroup)
				}
				q := c.Queue
				if q == "" {
					q = c.Channel
				}
				key := c.BindingKey
				if key == "" {
					key = c.Channel
				}
				if k := c.Channel + "\x00" + q + "\x00" + key; !seenBinding[k] {
					seenBinding[k] = true
					r.Bindings = append(r.Bindings, lab.Binding{Queue: q, Key: key})
				}
			}
			t.routes[c.Channel] = r
		}
	}
	for ch, r := range t.routes {
		if r.ExchangeType == "fanout" {
			for i := range r.Bindings {
				r.Bindings[i].Key = ""
			}
		}
		if r.Exchange == "" && len(r.Bindings) > 0 {
			// Without an exchange the default exchange routes by queue name: the channel's queue.
			r.Bindings = nil
		}
		t.routes[ch] = r
	}
	for ch, n := range ooo {
		if n[0] > 0 && n[0] == n[1] {
			t.outOfOrder[ch] = true
		}
	}
	return t
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// seedValue renders a seed value: strings as is, objects as JSON (keys sorted).
func seedValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// reorder swaps every adjacent pair of a window's events on channels whose contracts all allow
// out-of-order delivery (RL-FR-16). The runner delivers events in slice order, so delivery order
// is a pure function of the plan. It returns the channels whose events were reordered.
func reorder(reqs []workload.Request, allowed map[string]bool) []string {
	idx := map[string][]int{}
	for i, q := range reqs {
		if q.Kind == "publish" && !q.Corpus && allowed[q.Channel] {
			idx[q.Channel] = append(idx[q.Channel], i)
		}
	}
	var out []string
	for ch, is := range idx {
		if len(is) < 2 {
			continue
		}
		for k := 0; k+1 < len(is); k += 2 {
			a, b := is[k], is[k+1]
			reqs[a], reqs[b] = reqs[b], reqs[a]
			reqs[a].Reordered, reqs[b].Reordered = true, true
		}
		out = append(out, ch)
	}
	sort.Strings(out)
	return out
}

// corpusRequests returns the replay of every corpus not yet replayed whose channel has a new
// reader version active in this window (the consumers under test). Entries are delivered in file
// order, encoded with the writer's encoding, without ledger acks.
func (t channelTopology) corpusRequests(step int, phase string, active map[string][]string, replayed map[string]bool) ([]workload.Request, []string) {
	var out []workload.Request
	var files []string
	seq := corpusBase
	for _, c := range t.corpora {
		if replayed[c.File] || !t.newReaderActive(c.Channel, active) {
			continue
		}
		replayed[c.File] = true
		files = append(files, c.File)
		for _, e := range c.Entries {
			out = append(out, workload.Request{Seq: seq, Step: step, Phase: phase, Actor: "corpus", Action: c.File, Kind: "publish",
				Channel: c.Channel, EventClass: c.Class, Body: e, Corpus: true})
			seq++
		}
	}
	return out, files
}

// newReaderActive reports whether a new version of a reader of the channel is active.
func (t channelTopology) newReaderActive(channel string, active map[string][]string) bool {
	for _, r := range t.readers[channel] {
		if r.Version != "new" {
			continue
		}
		for _, v := range active[r.Service] {
			if v == r.Version {
				return true
			}
		}
	}
	return false
}

// unreplayedCorpora lists declared corpora a completed run never replayed (UNSUPPORTED).
func (s *session) unreplayedCorpora() []string {
	var out []string
	for _, c := range s.topo.corpora {
		if !s.replayed[c.File] {
			out = append(out, fmt.Sprintf("corpus %s (%s on %s) was never replayed: no new reader version of the channel became active", c.File, c.Class, c.Channel))
		}
	}
	return out
}

// shapeWindow applies the contract-driven event shaping to a window's requests: out-of-order
// delivery and corpus replay. It returns the requests to run.
func (s *session) shapeWindow(step int, phase string, reqs []workload.Request, active map[string][]string) []workload.Request {
	if chs := reorder(reqs, s.topo.outOfOrder); len(chs) > 0 {
		s.env.emit(s.trace, Event{Kind: "events.reordered", Step: step, Detail: "adjacent events swapped (contracts allow out-of-order delivery) on " + strings.Join(chs, ", ")})
	}
	if s.replayed == nil {
		s.replayed = map[string]bool{}
	}
	extra, files := s.topo.corpusRequests(step, phase, active, s.replayed)
	if len(files) > 0 {
		s.env.emit(s.trace, Event{Kind: "events.corpus", Step: step, Detail: fmt.Sprintf("replaying %d old-format events from %s to new consumers", len(extra), strings.Join(files, ", "))})
	}
	return append(reqs, extra...)
}

// seedCache writes the old-shape entries of old-version cache contracts (RL-FR-17) before the old
// revision starts. Without a driven cache they are UNSUPPORTED.
func (s *session) seedCache(ctx context.Context) error {
	if len(s.topo.seeds) == 0 {
		return nil
	}
	if s.cache == nil {
		s.trace.Unsupported = append(s.trace.Unsupported, fmt.Sprintf("%d old-shape cache seed entries: the lab has no Redis-protocol or Memcached cache", len(s.topo.seeds)))
		return nil
	}
	chs := map[string]bool{}
	for _, e := range s.topo.seeds {
		if err := s.cache.Set(ctx, e.Key, e.Value); err != nil {
			return fmt.Errorf("seed cache %s: %w", e.Key, err)
		}
		chs[e.Channel] = true
	}
	s.env.emit(s.trace, Event{Kind: "cache.seeded", Detail: fmt.Sprintf("%d old-shape entries written to %s (%s)", len(s.topo.seeds), strings.Join(sortedKeys(chs), ", "), s.cache.Engine())})
	return nil
}

// flagKeys returns the cache keys a flag is stored under: one per cache channel whose contract
// declares flags, rendered with that contract's key pattern (RL-FR-17). No key is assumed.
func (t channelTopology) flagKeys(name string) []string {
	var out []string
	chs := make([]string, 0, len(t.caches))
	for ch := range t.caches {
		chs = append(chs, ch)
	}
	sort.Strings(chs)
	for _, ch := range chs {
		if d := t.caches[ch]; d.Flags {
			out = append(out, lab.KeyFor(ch, d.KeyPattern, name))
		}
	}
	return out
}

// loadCorpora reads the corpus files named by approved event contracts (RL-FR-16).
func loadCorpora(reg *releases.Registry, inv *inventory.Inventory) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	if inv == nil || reg == nil {
		return out, nil
	}
	for _, u := range inv.Usage {
		for _, c := range u.Channels {
			if c.Corpus == "" || out[c.Corpus] != nil {
				continue
			}
			entries, err := reg.Corpus(c.Corpus)
			if err != nil {
				return nil, fmt.Errorf("corpus %s: %w", c.Corpus, err)
			}
			out[c.Corpus] = entries
		}
	}
	return out, nil
}
