package docgen

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CLI renders the command reference from the cobra command tree.
func CLI(root *cobra.Command) string {
	var b strings.Builder
	b.WriteString(header("the cobra command tree (internal/cli)"))
	b.WriteString("# CLI reference\n\n")
	fmt.Fprintf(&b, "%s\n\n", root.Long)
	b.WriteString("Every command accepts `-h`/`--help`; `rolloutlab --version` prints the version. Exit codes and\n")
	b.WriteString("verdicts are listed in [exit codes and verdicts](exit-codes.md), environment variables in\n")
	b.WriteString("[configuration](config.md).\n\n")
	b.WriteString("## Global flags\n\n")
	b.WriteString(flagTable(root.PersistentFlags()))
	var cmds []*cobra.Command
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		subs := append([]*cobra.Command{}, c.Commands()...)
		sort.Slice(subs, func(i, j int) bool { return subs[i].Name() < subs[j].Name() })
		for _, s := range subs {
			if s.Hidden || s.Name() == "help" || s.Name() == "completion" {
				continue
			}
			cmds = append(cmds, s)
			walk(s)
		}
	}
	walk(root)
	b.WriteString("## Commands\n\n| Command | Purpose |\n|---|---|\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "| [`%s`](#%s) | %s |\n", c.CommandPath(), anchor(c.CommandPath()), cell(c.Short))
	}
	b.WriteString("\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "## %s\n\n", c.CommandPath())
		if c.Short != "" {
			fmt.Fprintf(&b, "%s.\n\n", strings.TrimSuffix(c.Short, "."))
		}
		fmt.Fprintf(&b, "```text\n%s\n```\n\n", useLine(c))
		if c.Long != "" {
			fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(c.Long))
		}
		if fs := c.NonInheritedFlags(); fs.HasAvailableFlags() {
			b.WriteString(flagTable(fs))
		}
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func useLine(c *cobra.Command) string {
	line := c.CommandPath()
	if i := strings.IndexByte(c.Use, ' '); i > 0 {
		line += c.Use[i:]
	}
	if c.HasAvailableSubCommands() && !c.Runnable() {
		return line + " <command>"
	}
	if c.HasAvailableLocalFlags() || c.HasAvailableInheritedFlags() {
		line += " [flags]"
	}
	return line
}

func anchor(s string) string {
	return strings.ReplaceAll(strings.ToLower(s), " ", "-")
}

func flagTable(fs *pflag.FlagSet) string {
	var rows []string
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		name := "--" + f.Name
		if f.Shorthand != "" {
			name = "-" + f.Shorthand + ", " + name
		}
		def := f.DefValue
		switch {
		case f.Value.Type() == "bool" && def == "false":
			def = ""
		case f.Value.Type() == "string" && def == "":
			def = ""
		case def == "[]":
			def = ""
		}
		req := ""
		if ann := f.Annotations[cobra.BashCompOneRequiredFlag]; len(ann) > 0 && ann[0] == "true" {
			req = " (required)"
		}
		rows = append(rows, fmt.Sprintf("| `%s` | %s | %s | %s%s |", name, f.Value.Type(), code(def), cell(f.Usage), req))
	})
	if len(rows) == 0 {
		return ""
	}
	return "| Flag | Type | Default | Description |\n|---|---|---|---|\n" + strings.Join(rows, "\n") + "\n\n"
}
