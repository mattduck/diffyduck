package structure

import (
	tree_sitter "github.com/tree-sitter/go-tree-sitter"
)

// pythonExtractor extracts structure from Python source code.
type pythonExtractor struct{}

// Python structural node types and their display kind prefixes.
var pythonStructuralTypes = map[string]string{
	"function_definition": "def",
	"class_definition":    "class",
}

// Extract implements languageExtractor for Python.
func (p *pythonExtractor) Extract(tree *tree_sitter.Tree, content []byte) []Entry {
	if tree == nil {
		return nil
	}

	root := tree.RootNode()
	w := pythonWalker{content: content, hasErrors: root.HasError()}
	w.walkNode(root)
	return w.entries
}

// pythonParents are the nodes that can have a definition somewhere below them:
// blocks, compound statements and their clauses. Expressions and simple
// statements can't, and are most of the tree. If a new version of the grammar
// adds one, it must be added here; TestPythonParents_MatchGrammar checks.
var pythonParents = map[string]bool{
	"module":               true,
	"block":                true,
	"decorated_definition": true,
	"function_definition":  true,
	"class_definition":     true,
	"if_statement":         true,
	"elif_clause":          true,
	"else_clause":          true,
	"for_statement":        true,
	"while_statement":      true,
	"try_statement":        true,
	"except_clause":        true,
	"finally_clause":       true,
	"with_statement":       true,
	"match_statement":      true,
	"case_clause":          true,
}

// pythonWalker collects the structural entries of one tree.
type pythonWalker struct {
	content []byte
	// hasErrors is true if the source has syntax errors. An error can have
	// definitions below it, and can be anywhere, so nodes with an error in
	// them are walked too.
	hasErrors bool
	entries   []Entry
}

// walkNode collects the entries of node and what is below it.
func (w *pythonWalker) walkNode(node *tree_sitter.Node) {
	nodeType := node.Kind()

	// Handle decorated definitions (functions/classes with @decorators).
	if nodeType == "decorated_definition" {
		// The actual function/class is in the "definition" field. The
		// decorators are not walked.
		defNode := node.ChildByFieldName("definition")
		if defNode == nil {
			return
		}
		kind, ok := pythonStructuralTypes[defNode.Kind()]
		if !ok {
			w.walkNode(defNode)
			return
		}
		if entry := extractPythonEntry(defNode, kind, w.content); entry != nil {
			// Use the decorated_definition's span (includes decorators)
			entry.StartLine = int(node.StartPosition().Row) + 1
			entry.EndLine = int(node.EndPosition().Row) + 1
			w.entries = append(w.entries, *entry)
		}
		w.walkChildren(defNode) // nested ones, e.g. methods in decorated classes
		return
	}

	if kind, ok := pythonStructuralTypes[nodeType]; ok {
		if entry := extractPythonEntry(node, kind, w.content); entry != nil {
			w.entries = append(w.entries, *entry)
		}
	}
	w.walkChildren(node)
}

// walkChildren walks the children of node that can have definitions.
func (w *pythonWalker) walkChildren(node *tree_sitter.Node) {
	cursor := node.Walk()
	defer cursor.Close()
	for ok := cursor.GotoFirstChild(); ok; ok = cursor.GotoNextSibling() {
		child := cursor.Node()
		if pythonParents[child.Kind()] || w.hasErrors && child.HasError() {
			w.walkNode(child)
		}
	}
}

// extractPythonEntry extracts an Entry from a structural node.
func extractPythonEntry(node *tree_sitter.Node, kind string, content []byte) *Entry {
	nameNode := node.ChildByFieldName("name")
	if nameNode == nil {
		return nil
	}
	name := nameNode.Utf8Text(content)

	entry := &Entry{
		StartLine: int(node.StartPosition().Row) + 1,
		EndLine:   int(node.EndPosition().Row) + 1,
		Name:      name,
		Kind:      kind,
	}

	// Only functions have parameters and return types.
	if node.Kind() == "function_definition" {
		entry.Params = extractPythonParams(node, content)
		entry.ReturnType = extractPythonReturnType(node, content)
	}

	return entry
}

// extractPythonReturnType extracts the return type annotation from a function definition.
// Returns e.g., "None" or "" if no return type is specified.
func extractPythonReturnType(node *tree_sitter.Node, content []byte) string {
	returnTypeNode := node.ChildByFieldName("return_type")
	if returnTypeNode == nil {
		return ""
	}
	return normalizeWhitespace(returnTypeNode.Utf8Text(content))
}

// extractPythonParams extracts the parameters from a function definition.
// Walks the AST to extract only parameter nodes, filtering out comments.
func extractPythonParams(node *tree_sitter.Node, content []byte) []string {
	paramsNode := node.ChildByFieldName("parameters")
	if paramsNode == nil {
		return nil
	}

	var params []string
	childCount := paramsNode.ChildCount()
	for i := uint(0); i < uint(childCount); i++ {
		child := paramsNode.Child(i)
		kind := child.Kind()

		// Skip punctuation and comments.
		if kind == "(" || kind == ")" || kind == "," || kind == "comment" {
			continue
		}

		// Extract the parameter text, normalized for multiline cases.
		params = append(params, normalizeWhitespace(child.Utf8Text(content)))
	}

	return params
}
