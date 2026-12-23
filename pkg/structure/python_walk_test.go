package structure

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_python "github.com/tree-sitter/tree-sitter-python/bindings/go"
)

// walkAllPython is the reference for pythonWalker: it visits every node of the
// tree except decorators.
func walkAllPython(node, parent *tree_sitter.Node, content []byte, entries *[]Entry) {
	if node.Kind() == "decorated_definition" {
		if def := node.ChildByFieldName("definition"); def != nil {
			if kind, ok := pythonStructuralTypes[def.Kind()]; ok {
				if entry := extractPythonEntry(def, kind, content); entry != nil {
					entry.StartLine = int(node.StartPosition().Row) + 1
					entry.EndLine = int(node.EndPosition().Row) + 1
					*entries = append(*entries, *entry)
				}
			}
			walkAllPython(def, node, content, entries)
		}
		return
	}
	if kind, ok := pythonStructuralTypes[node.Kind()]; ok && (parent == nil || parent.Kind() != "decorated_definition") {
		if entry := extractPythonEntry(node, kind, content); entry != nil {
			*entries = append(*entries, *entry)
		}
	}
	for i := uint(0); i < uint(node.ChildCount()); i++ {
		walkAllPython(node.Child(i), node, content, entries)
	}
}

// comparePythonWalks fails the test if the two walks differ, and returns the
// entries and whether the source has syntax errors.
func comparePythonWalks(t *testing.T, parser *tree_sitter.Parser, source string) ([]Entry, bool) {
	t.Helper()
	content := []byte(source)
	tree := parser.Parse(content, nil)
	defer tree.Close()
	var want []Entry
	walkAllPython(tree.RootNode(), nil, content, &want)
	got := (&pythonExtractor{}).Extract(tree, content)
	require.Equal(t, want, got, source)
	return got, tree.RootNode().HasError()
}

func newPythonParser(t *testing.T) *tree_sitter.Parser {
	parser := tree_sitter.NewParser()
	t.Cleanup(parser.Close)
	require.NoError(t, parser.SetLanguage(tree_sitter.NewLanguage(tree_sitter_python.Language())))
	return parser
}

// pythonCompounds holds every place in Python that takes a block, as the lines
// before each block.
var pythonCompounds = [][]string{
	{"if a:", "elif b:", "else:"},
	{"for x in y:", "else:"},
	{"async for x in y:"},
	{"while a:", "else:"},
	{"try:", "except A:", "except (B, C) as e:", "except:", "else:", "finally:"},
	{"try:", "except* A:"},
	{"with a as b, c:"},
	{"async with a:"},
	{"def f(a, b=lambda x: x):"},
	{"async def f() -> None:"},
	{"class C(B, metaclass=M):"},
	{"@d", "def f():"},
	{"@d(a, k=[1])", "@e", "class C:"},
}

// nestPython writes a definition inside every block of every compound
// statement, nested to depth, and returns how many it wrote.
func nestPython(b *strings.Builder, indent string, depth int) int {
	n := 0
	body := func(indent string) {
		n++
		fmt.Fprintf(b, "%sx = [f(a) for a in b if a]\n%sdef g%d(p: int = 1) -> str: return p\n", indent, indent, depth)
		if depth > 1 {
			n += nestPython(b, indent, depth-1)
		}
	}
	for _, lines := range pythonCompounds {
		for _, line := range lines {
			b.WriteString(indent + line + "\n")
			if strings.HasPrefix(line, "def") || strings.HasPrefix(line, "async def") || strings.HasPrefix(line, "class") {
				n++
			}
			if !strings.HasPrefix(line, "@") {
				body(indent + "    ")
			}
		}
	}
	b.WriteString(indent + "match a:\n" + indent + "    case [1, *_] if b:\n")
	body(indent + "        ")
	b.WriteString(indent + "    case _:\n")
	body(indent + "        ")
	return n
}

func TestPythonExtractor_FindsDefinitionsInEveryBlock(t *testing.T) {
	var b strings.Builder
	want := nestPython(&b, "", 2)
	entries, hasErrors := comparePythonWalks(t, newPythonParser(t), b.String())
	require.False(t, hasErrors, "the test source should be valid")
	require.Len(t, entries, want)
}

// TestPythonExtractor_SyntaxErrors breaks valid source in many places, as an
// error can put a definition below any node.
func TestPythonExtractor_SyntaxErrors(t *testing.T) {
	var b strings.Builder
	nestPython(&b, "", 1)
	source := b.String()
	parser := newPythonParser(t)
	rng := rand.New(rand.NewSource(1))
	broken := 0
	for n := 0; n < 500; n++ {
		at := rng.Intn(len(source))
		cut := min(at+rng.Intn(12), len(source))
		insert := []string{"", "(", "[", "{", "\"\"\"", "'", "=", ")", ":", "\n", "def ", "class ", "@", "<<<<<<< HEAD\n", "x = ("}[rng.Intn(15)]
		if _, hasErrors := comparePythonWalks(t, parser, source[:at]+insert+source[cut:]); hasErrors {
			broken++
		}
	}
	require.Greater(t, broken, 150)
	for _, s := range []string{"", "x = (\ndef f():\n    pass\n", "foo(a, def f(): pass)\n", "@d\nx = 1\n", "@d\n", "class\n", "def (a): pass\n"} {
		comparePythonWalks(t, parser, s)
	}
}

// TestPythonParents_MatchGrammar checks pythonParents against the node types of
// the grammar version in go.mod: it must hold exactly those that can have a
// definition below them. A grammar update that adds a compound statement fails
// here, where the walk would otherwise miss the definitions inside it.
func TestPythonParents_MatchGrammar(t *testing.T) {
	// The file is part of the grammar's module, but isn't compiled into it.
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/tree-sitter/tree-sitter-python").Output()
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "src", "node-types.json"))
	require.NoError(t, err)

	type ref struct{ Type string }
	type children struct{ Types []ref }
	var nodes []struct {
		Type     string
		Fields   map[string]children
		Children children
		Subtypes []ref // set on supertypes, which stand for any of these
	}
	require.NoError(t, json.Unmarshal(data, &nodes))

	// Definitions, then whatever can have one of those as a child, and so on.
	holds := map[string]bool{}
	for kind := range pythonStructuralTypes {
		holds[kind] = true
	}
	supertypes := map[string]bool{}
	for grew := true; grew; {
		grew = false
		for _, n := range nodes {
			below := append(append([]ref{}, n.Children.Types...), n.Subtypes...)
			for _, field := range n.Fields {
				below = append(below, field.Types...)
			}
			supertypes[n.Type] = len(n.Subtypes) > 0
			for _, child := range below {
				if holds[child.Type] && !holds[n.Type] {
					holds[n.Type] = true
					grew = true
				}
			}
		}
	}
	for kind := range holds {
		if supertypes[kind] {
			delete(holds, kind) // never a node in a tree
		}
	}
	require.Equal(t, holds, pythonParents)
}
