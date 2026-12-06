package releases

import (
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// ValidateMigrationDeps checks the migration dependency graph of a ReleaseSpec before any
// planning (RL-FR-07). It mirrors crates/ir validate(): ids are unique, every
// dependsOn names a declared migration, and the graph (explicit dependsOn edges plus the
// implicit "after the previous migration" edge of a migration without dependsOn) is acyclic.
func ValidateMigrationDeps(ms []MigrationRef) error {
	pos := make(map[string]int, len(ms))
	for i, m := range ms {
		if _, dup := pos[m.ID]; dup {
			return domain.E(domain.CodeInvalidInput, "duplicate migration %s", m.ID)
		}
		pos[m.ID] = i
	}
	for _, m := range ms {
		if m.DependsOn == nil {
			continue
		}
		for _, d := range *m.DependsOn {
			if _, ok := pos[d]; !ok {
				return domain.E(domain.CodeInvalidInput, "migration %s depends on unknown %s", m.ID, d)
			}
		}
	}
	depsOf := func(i int) []int {
		if ms[i].DependsOn == nil {
			if i > 0 {
				return []int{i - 1}
			}
			return nil
		}
		out := make([]int, 0, len(*ms[i].DependsOn))
		for _, d := range *ms[i].DependsOn {
			out = append(out, pos[d])
		}
		return out
	}
	// Iterative DFS in the Rust engine's traversal order (0 unvisited, 1 on stack, 2 done).
	type frame struct {
		node int
		rest []int
	}
	color := make([]uint8, len(ms))
	for start := range ms {
		if color[start] != 0 {
			continue
		}
		stack := []frame{{start, depsOf(start)}}
		color[start] = 1
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if len(top.rest) == 0 {
				color[top.node] = 2
				stack = stack[:len(stack)-1]
				continue
			}
			next := top.rest[len(top.rest)-1]
			top.rest = top.rest[:len(top.rest)-1]
			switch color[next] {
			case 1:
				from := 0
				for i, f := range stack {
					if f.node == next {
						from = i
						break
					}
				}
				ids := make([]string, 0, len(stack)-from+1)
				for _, f := range stack[from:] {
					ids = append(ids, ms[f.node].ID)
				}
				ids = append(ids, ms[next].ID)
				return domain.E(domain.CodeInvalidInput, "migration dependency cycle: %s", strings.Join(ids, " -> "))
			case 0:
				color[next] = 1
				stack = append(stack, frame{next, depsOf(next)})
			}
		}
	}
	return nil
}
