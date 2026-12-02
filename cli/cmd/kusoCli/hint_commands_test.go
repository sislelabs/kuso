package kusoCli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// hintRe finds a command line inside a message: "kuso", then words, %s
// verbs, <placeholders> and flags up to the end of the line or a quote.
var hintRe = regexp.MustCompile("kuso ((?:[a-z][a-z0-9-]*|%[sdvq]|<[^<>\n]+>|--?[a-z][a-z0-9-]*(?:=\\S*)?|\\S+)(?: +(?:[a-z][a-z0-9-]*|%[sdvq]|<[^<>\n]+>|--?[a-z][a-z0-9-]*(?:=\\S*)?|\"[^\"]*\"))*)")

// Agents copy the commands kuso prints as they stand: each may pass only
// flags the command has and no more positional arguments than it takes
// (AG-5: a hint passed the tag positionally to a command that takes --tag).
// The server's and the MCP server's messages print them too.
func TestPrintedCommandsParse(t *testing.T) {
	var names []string
	for _, root := range []string{".", "../../../server-go/internal", "../../../mcp/internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				names = append(names, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	fset := token.NewFileSet()
	for _, name := range names {
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, line := range strings.Split(s, "\n") {
				for _, m := range hintRe.FindAllStringSubmatch(line, -1) {
					if msg := checkHint(m[1]); msg != "" {
						t.Errorf("%s: %q: %s", fset.Position(lit.Pos()), "kuso "+m[1], msg)
					}
				}
			}
			return true
		})
	}
}

func hintTokens(s string) []string {
	var out []string
	for s = strings.TrimSpace(s); s != ""; s = strings.TrimSpace(s) {
		end := strings.IndexByte(s, ' ')
		switch s[0] {
		case '<':
			end = strings.IndexByte(s, '>') + 1
		case '"':
			end = strings.IndexByte(s[1:], '"') + 2
		}
		if end <= 0 || end > len(s) {
			end = len(s)
		}
		out = append(out, s[:end])
		s = s[end:]
	}
	return out
}

// checkHint reports a printed command that can't work as printed: a flag
// the command doesn't have, or more positional arguments than it takes.
// Fewer is not reported: the pattern stops at a path or a quote, and prose
// names commands without their arguments.
func checkHint(line string) string {
	toks := hintTokens(line)
	cmd := rootCmd
	i := 0
	for ; i < len(toks); i++ {
		next := findSub(cmd, toks[i])
		if next == nil {
			break
		}
		cmd = next
	}
	rest := toks[i:]
	if cmd == rootCmd || strings.Contains(cmd.Use, " -- ") || len(rest) > 0 && plainWord(rest[0]) && (cmd.HasSubCommands() || cmd.Args != nil && cmd.Args(cmd, []string{"x"}) != nil) {
		return "" // prose such as "kuso is …" or "kuso user list instead"
	}
	var args []string
	placeholder := false
	for j := 0; j < len(rest); j++ {
		tok := rest[j]
		if !strings.HasPrefix(tok, "-") || len(tok) == 1 {
			if placeholder && plainWord(tok) {
				break // "kuso revision undo %s %s for a config change"
			}
			placeholder = placeholder || strings.HasPrefix(tok, "%") || strings.HasPrefix(tok, "<")
			args = append(args, tok)
			continue
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(tok, "-"), "=")
		if name == "help" || name == "h" {
			continue
		}
		var f *pflag.Flag
		if strings.HasPrefix(tok, "--") {
			if f = cmd.Flags().Lookup(name); f == nil {
				f = cmd.InheritedFlags().Lookup(name)
			}
		} else if f = cmd.Flags().ShorthandLookup(name); f == nil {
			f = cmd.InheritedFlags().ShorthandLookup(name)
		}
		if f == nil {
			return "no flag " + tok
		}
		if !hasValue && f.NoOptDefVal == "" {
			j++
		}
	}
	if cmd.Args == nil || cmd.Args(cmd, args) == nil {
		return ""
	}
	for more := append(args, "x"); len(more) <= len(args)+6; more = append(more, "x") {
		if cmd.Args(cmd, more) == nil {
			return ""
		}
	}
	return cmd.Args(cmd, args).Error()
}

func plainWord(tok string) bool {
	return regexp.MustCompile(`^[a-z]+$`).MatchString(tok)
}

func findSub(cmd *cobra.Command, name string) *cobra.Command {
	for _, c := range cmd.Commands() {
		if c.Name() == name || c.HasAlias(name) {
			return c
		}
	}
	return nil
}
