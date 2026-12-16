package messages

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The catalog is held to what its callers rely on: every key a caller names
// exists, every value a message needs is passed by name and no other, and
// every message is still named by somebody. Callers are found by reading the
// source — Go calls, page templates and embedded scripts — so a renamed key
// or a placeholder added to one side fails here rather than rendering as
// "{title}" on a page nobody opened in a test.

const repoRoot = "../.."

// reference is one place a message is named.
type reference struct {
	key   string
	names []string // value names passed, in order
	where string
	// checked is false where the caller fills placeholders itself (embedded
	// scripts), so only the key's existence is checked.
	checked bool
	// html is true where the message is rendered as markup (HTML, msgHTML).
	html bool
}

func TestCatalogReferences(t *testing.T) {
	refs := goReferences(t)
	refs = append(refs, templateReferences(t)...)
	refs = append(refs, scriptReferences(t)...)
	if len(refs) < 500 {
		t.Fatalf("found only %d message references; the source scan is broken", len(refs))
	}
	used := map[string]bool{}
	for _, ref := range refs {
		used[ref.key] = true
		placeholders, isPlural, ok := Placeholders(ref.key)
		if !ok {
			t.Errorf("%s: unknown message key %q", ref.where, ref.key)
			continue
		}
		if !ref.checked {
			// An embedded script receives one literal, so it cannot choose
			// a plural form; it needs a whole message per case instead.
			if isPlural {
				t.Errorf("%s: %q is a plural message, which an embedded script cannot use", ref.where, ref.key)
			}
			continue
		}
		if HasMarkup(ref.key) && !ref.html {
			t.Errorf("%s: %q contains markup, so render it with msgHTML or messages.HTML", ref.where, ref.key)
		}
		passed := map[string]bool{}
		for _, name := range ref.names {
			if passed[name] {
				t.Errorf("%s: %q passes %q twice", ref.where, ref.key, name)
			}
			passed[name] = true
		}
		for name := range placeholders {
			if !passed[name] {
				t.Errorf("%s: %q needs a value named %q", ref.where, ref.key, name)
			}
		}
		for name := range passed {
			if !placeholders[name] && !(isPlural && name == CountArg) {
				t.Errorf("%s: %q has no placeholder named %q", ref.where, ref.key, name)
			}
		}
		if isPlural && !passed[CountArg] {
			t.Errorf("%s: plural message %q needs a %q value", ref.where, ref.key, CountArg)
		}
	}
	var unused []string
	for _, key := range Keys() {
		if !used[key] {
			unused = append(unused, key)
		}
	}
	sort.Strings(unused)
	for _, key := range unused {
		t.Errorf("message %q is not used; remove it", key)
	}
}

var (
	printfVerb  = regexp.MustCompile(`%(\[\d+\])?[-+#0]?\d*(\.\d+)?[sdqvfxXtTeEgGcbopU]`)
	fragmentKey = regexp.MustCompile(`(Prefix|Suffix|Before|After|Middle|Lead|Tail|Line\d)$`)
)

// TestCatalogMessagesAreWholeSentences rejects the shapes a sentence takes when
// it has been cut into pieces for code to glue back together: a value that
// starts or ends with a space, or a key named for one end of a sentence. A
// translator cannot reorder pieces, so a sentence is one message with
// placeholders, and markup inside it goes through msgHTML. Printf verbs are
// rejected too: values are named, {title}, so a translation can reorder them.
func TestCatalogMessagesAreWholeSentences(t *testing.T) {
	for key, e := range english {
		forms := e.messages()
		if fragmentKey.MatchString(key) {
			t.Errorf("%q is named as a piece of a sentence", key)
		}
		for _, message := range forms {
			if message != strings.TrimSpace(message) && !strings.HasSuffix(message, "\n") {
				t.Errorf("%q starts or ends with a space, so it is a piece of a sentence: %q", key, message)
			}
			if printfVerb.MatchString(message) {
				t.Errorf("%q uses a printf verb; name the value instead, as {name}: %q", key, message)
			}
		}
	}
}

// A translator sees a key and an English sentence, and neither says who reads
// it, where, or what a value will be: "Open" may be a verb on a button or an
// adjective in a status. Every entry therefore carries a description that
// names each of its placeholders, and a message is not added without one.
func TestCatalogEntriesDescribeThemselves(t *testing.T) {
	for key, e := range english {
		if strings.TrimSpace(e.description) == "" {
			t.Errorf("%q has no description for its translator", key)
		} else if e.description != strings.TrimSpace(e.description) {
			t.Errorf("%q: its description starts or ends with a space", key)
		}
		names, _, _ := Placeholders(key)
		for name := range names {
			if !strings.Contains(e.description, "{"+name+"}") {
				t.Errorf("%q: its description does not say what {%s} is", key, name)
			}
		}
	}
}

// Each catalog file holds one audience's copy, and a key says which by its
// first segment, so a translator can take the files one at a time. Keys are
// dotted lowerCamel segments: the area, then what the message is.
func TestCatalogFilesHoldTheirOwnKeys(t *testing.T) {
	prefixes := map[string]string{
		"en.cli.json":       "cmd.",
		"en.runtime.json":   "runtime.",
		"en.server.json":    "server.",
		"en.templates.json": "templates.",
	}
	segment := regexp.MustCompile(`^[a-z][A-Za-z0-9]*$`)
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range entries {
		prefix, ok := prefixes[file.Name()]
		if !ok {
			t.Errorf("%s: no key prefix is assigned to this catalog file", file.Name())
			continue
		}
		data, err := files.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(data, &keys); err != nil {
			t.Fatal(err)
		}
		for key := range keys {
			if !strings.HasPrefix(key, prefix) {
				t.Errorf("%s: %q belongs in the catalog for %q keys", file.Name(), key, strings.SplitN(key, ".", 2)[0])
			}
			for _, part := range strings.Split(key, ".") {
				if !segment.MatchString(part) {
					t.Errorf("%s: %q: segment %q is not lowerCamel", file.Name(), key, part)
				}
			}
		}
	}
}

func goReferences(t *testing.T) []reference {
	var refs []reference
	walk(t, func(path string) bool { return strings.HasSuffix(path, ".go") }, func(path string, src []byte) {
		if strings.HasPrefix(filepath.ToSlash(path), "internal/messages/") {
			return
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || pkg.Name != "messages" {
				return true
			}
			where := fset.Position(call.Pos()).String()
			switch sel.Sel.Name {
			case "Text", "HTML":
			case "ScriptLiteral":
				if key, ok := stringLiteral(call.Args, 1); ok {
					refs = append(refs, reference{key: key, where: where})
				} else {
					t.Errorf("%s: message keys must be string literals", where)
				}
				return true
			default:
				return true
			}
			key, ok := stringLiteral(call.Args, 1)
			if !ok && call.Ellipsis.IsValid() {
				return true // a wrapper forwarding its caller's key, such as the template msg func
			}
			if !ok {
				t.Errorf("%s: message keys must be string literals", where)
				return true
			}
			ref := reference{key: key, where: where, checked: true, html: sel.Sel.Name == "HTML"}
			if call.Ellipsis.IsValid() {
				t.Errorf("%s: pass message values by name, not as a spread slice", where)
				return true
			}
			for i := 2; i < len(call.Args); i += 2 {
				name, ok := stringLiteral(call.Args, i)
				if !ok {
					t.Errorf("%s: value names must be string literals", where)
					return true
				}
				ref.names = append(ref.names, name)
			}
			if (len(call.Args)-2)%2 != 0 {
				t.Errorf("%s: values must be name/value pairs", where)
			}
			refs = append(refs, ref)
			return true
		})
	})
	return refs
}

func stringLiteral(args []ast.Expr, i int) (string, bool) {
	if i >= len(args) {
		return "", false
	}
	lit, ok := args[i].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

var templateCall = regexp.MustCompile(`\b(msg|msgHTML)\s+"([^"]+)"`)

func templateReferences(t *testing.T) []reference {
	var refs []reference
	walk(t, func(path string) bool { return strings.HasSuffix(path, ".tmpl") }, func(path string, src []byte) {
		text := string(src)
		for _, m := range templateCall.FindAllStringSubmatchIndex(text, -1) {
			key := text[m[4]:m[5]]
			where := path + ":" + strconv.Itoa(strings.Count(text[:m[0]], "\n")+1)
			args, ok := templateArgs(text[m[1]:])
			if !ok {
				t.Errorf("%s: cannot read the arguments of %q", where, key)
				continue
			}
			ref := reference{key: key, where: where, checked: true, html: text[m[2]:m[3]] == "msgHTML"}
			if len(args)%2 != 0 {
				t.Errorf("%s: %q values must be name/value pairs", where, key)
				continue
			}
			for i := 0; i < len(args); i += 2 {
				name, err := strconv.Unquote(args[i])
				if err != nil {
					t.Errorf("%s: %q value names must be string literals, got %s", where, key, args[i])
					continue
				}
				ref.names = append(ref.names, name)
			}
			refs = append(refs, ref)
		}
	})
	return refs
}

// templateArgs splits the arguments that follow a message key into tokens,
// stopping at the action's end or at the parenthesis closing a sub-expression.
func templateArgs(rest string) ([]string, bool) {
	var args []string
	depth := 0
	start := -1
	inQuote := false
	flush := func(i int) {
		if start >= 0 {
			args = append(args, strings.TrimSpace(rest[start:i]))
			start = -1
		}
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if inQuote {
			if c == '\\' {
				i++
			} else if c == '"' {
				inQuote = false
			}
			continue
		}
		switch {
		case c == '"':
			inQuote = true
			if start < 0 {
				start = i
			}
		case c == '(':
			if start < 0 {
				start = i
			}
			depth++
		case c == ')':
			if depth == 0 {
				flush(i)
				return args, true
			}
			depth--
		case strings.HasPrefix(rest[i:], "}}") && depth == 0:
			flush(i)
			return args, true
		case (c == ' ' || c == '\t' || c == '\n') && depth == 0:
			flush(i)
		default:
			if start < 0 {
				start = i
			}
		}
	}
	return nil, false
}

func scriptReferences(t *testing.T) []reference {
	var refs []reference
	walk(t, func(path string) bool {
		return strings.HasSuffix(path, ".js") || strings.HasSuffix(path, ".mjs") || strings.HasSuffix(path, ".go")
	}, func(path string, src []byte) {
		for _, key := range ScriptReferences(string(src)) {
			refs = append(refs, reference{key: key, where: path})
		}
	})
	return refs
}

// walk visits the source files under internal and cmd, skipping tests,
// generated assets and dependencies.
func walk(t *testing.T, want func(string) bool, visit func(path string, src []byte)) {
	t.Helper()
	for _, dir := range []string{"internal", "cmd"} {
		root := filepath.Join(repoRoot, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case "node_modules", "testdata", "assets":
					return filepath.SkipDir
				}
				return nil
			}
			if !want(path) || strings.HasSuffix(path, "_test.go") || strings.Contains(path, ".test.") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repoRoot, path)
			visit(rel, src)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
