package benchlab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// HoldoutSeed is the fixed, recorded seed of the holdout selection (benchmark version v1).
const HoldoutSeed int64 = 20261222

// HoldoutProcedure documents the selection; it is part of the manifest and of the commitment.
const HoldoutProcedure = "rolloutbench-lab holdout v1: group the catalogue by change family; a family " +
	"with n >= 2 cases contributes k = ceil(n/4) cases, a single-case family none. Within a family, " +
	"cases are ranked by SHA-256(\"<seed>:<case id>\") (hex, ascending); k times, the next case taken " +
	"is the first in rank order among those whose backend (runtime|store|broker|cache) and then store " +
	"are least represented in the holdout so far. The commitment is SHA-256 over the line " +
	"\"rolloutbench-lab-holdout v1 seed=<seed>\" followed by one line \"<id> <definition digest> <input digest>\" " +
	"per holdout case in id order. Holdout cases are never used by a tuning path (benchlab.Tuning)."

func rank(seed int64, id string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", seed, id)))
	return hex.EncodeToString(sum[:])
}

// SelectHoldout returns the ids of the holdout cases, sorted.
func SelectHoldout(cs []Case, seed int64) []string {
	byFamily := map[string][]Case{}
	var families []string
	for _, c := range cs {
		if _, ok := byFamily[c.Family]; !ok {
			families = append(families, c.Family)
		}
		byFamily[c.Family] = append(byFamily[c.Family], c)
	}
	sort.Strings(families)
	backends, stores := map[string]int{}, map[string]int{}
	var out []string
	for _, f := range families {
		group := byFamily[f]
		n := len(group)
		if n < 2 {
			continue
		}
		k := (n + 3) / 4
		sort.Slice(group, func(i, j int) bool { return rank(seed, group[i].ID) < rank(seed, group[j].ID) })
		taken := map[string]bool{}
		for range k {
			best := -1
			for i, c := range group {
				if taken[c.ID] {
					continue
				}
				if best < 0 {
					best = i
					continue
				}
				b := group[best]
				if backends[c.Base.Backend()] < backends[b.Base.Backend()] ||
					backends[c.Base.Backend()] == backends[b.Base.Backend()] && stores[storeOf(c.Base)] < stores[storeOf(b.Base)] {
					best = i
				}
			}
			c := group[best]
			taken[c.ID] = true
			backends[c.Base.Backend()]++
			stores[storeOf(c.Base)]++
			out = append(out, c.ID)
		}
	}
	sort.Strings(out)
	return out
}

func storeOf(b Base) string {
	if b.Cache != "" {
		return b.Cache
	}
	return b.Store
}

// DefinitionDigest is SHA-256 over the canonical JSON of the case definition (expected outcome
// included), so any change to a case or its expectation is visible.
func DefinitionDigest(c Case) string {
	b, err := json.Marshal(c)
	if err != nil {
		panic(err) // a Case is plain data
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Commitment is the SHA-256 commitment to the holdout: ids with their definition and input digests.
func Commitment(seed int64, holdout []string, defDigest, inputDigest map[string]string) string {
	ids := append([]string(nil), holdout...)
	sort.Strings(ids)
	var b strings.Builder
	fmt.Fprintf(&b, "rolloutbench-lab-holdout v1 seed=%d\n", seed)
	for _, id := range ids {
		fmt.Fprintf(&b, "%s %s %s\n", id, defDigest[id], inputDigest[id])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ErrHoldoutInTuning is returned when a tuning path asks for a holdout case.
type ErrHoldoutInTuning struct{ IDs []string }

func (e *ErrHoldoutInTuning) Error() string {
	return "holdout cases may not be used in a tuning or development path: " + strings.Join(e.IDs, ", ")
}

// Tuning returns the development cases a tuning path may use: the requested ids (all development
// cases when ids is empty). Asking for any holdout case is refused, never silently filtered.
func Tuning(cs []Case, holdout map[string]bool, ids []string) ([]Case, error) {
	var bad []string
	for _, id := range ids {
		if holdout[id] {
			bad = append(bad, id)
		}
	}
	if len(bad) > 0 {
		return nil, &ErrHoldoutInTuning{IDs: bad}
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []Case
	for _, c := range cs {
		if holdout[c.ID] || len(ids) > 0 && !want[c.ID] {
			continue
		}
		out = append(out, c)
	}
	if len(ids) > 0 && len(out) != len(want) {
		return nil, fmt.Errorf("unknown case ids among %v", ids)
	}
	return out, nil
}
