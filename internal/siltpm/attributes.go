package siltpm

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

type filePolicy struct {
	Kind  string `json:"kind"`
	EOL   string `json:"eol"`
	Exec  string `json:"exec"`
	Merge string `json:"merge"`
}
type attributeRule struct {
	pattern string
	options []string
}
type fileRules []attributeRule

func readAttributes(root string) (fileRules, error) {
	name := filepath.Join(root, ".siltpmattributes")
	st, e := os.Lstat(name)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, fail(4, "expected a regular .siltpmattributes up to 1 MiB")
	}
	data, e := os.ReadFile(name)
	if e != nil {
		return nil, e
	}
	return parseAttributes(data)
}
func parseAttributes(data []byte) (fileRules, error) {
	var rules fileRules
	for i, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		pattern := strings.TrimPrefix(fields[0], "**/")
		if _, e := path.Match(pattern, ""); e != nil || len(fields) < 2 || pattern == "" {
			return nil, fail(2, "invalid .siltpmattributes rule at line %d", i+1)
		}
		for _, opt := range fields[1:] {
			switch opt {
			case "text", "binary", "eol=lf", "eol=crlf", "eol=keep", "exec=on", "exec=off", "merge=manual", "merge=text":
			default:
				return nil, fail(2, "unknown .siltpmattributes option %q at line %d", opt, i+1)
			}
		}
		rules = append(rules, attributeRule{pattern, fields[1:]})
	}
	return rules, nil
}
func (rules fileRules) policy(rel string) filePolicy {
	p := filePolicy{"auto", "keep", "keep", "text"}
	for _, r := range rules {
		file := rel
		if !strings.Contains(r.pattern, "/") {
			file = path.Base(rel)
		}
		if ok, _ := path.Match(strings.TrimPrefix(r.pattern, "/"), file); !ok {
			continue
		}
		for _, opt := range r.options {
			k, v, _ := strings.Cut(opt, "=")
			switch k {
			case "text", "binary":
				p.Kind = k
			case "eol":
				p.EOL = v
			case "exec":
				p.Exec = v
			case "merge":
				p.Merge = v
			}
		}
	}
	if p.Kind == "binary" {
		p.EOL = "keep"
		p.Merge = "manual"
	}
	return p
}
func (p filePolicy) normalize(b []byte) []byte {
	if p.EOL == "keep" || isBinary(b) {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	if p.EOL == "crlf" {
		b = bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))
	}
	return b
}
func (p filePolicy) indexMode(mode uint32) uint32 {
	switch p.EOL {
	case "lf":
		return mode | 1<<24
	case "crlf":
		return mode | 1<<25
	}
	return mode
}
func (a *App) attributeCommand(grp *cobra.Command) {
	a.projectCommand(grp, "attributes PATH", "Explain the native file rules for a project-relative path", cobra.ExactArgs(1), func(p *Project, c *cobra.Command, args []string) error {
		if p.Root == "" {
			return fail(3, "link a directory first")
		}
		rel := filepath.ToSlash(args[0])
		if e := vcsCheckPath(p.Root, rel); e != nil {
			return e
		}
		rules, e := readAttributes(p.Root)
		if e != nil {
			return e
		}
		v := rules.policy(rel)
		return a.out(v, "%s  %s  eol=%s  exec=%s  merge=%s", rel, v.Kind, v.EOL, v.Exec, v.Merge)
	})
}
