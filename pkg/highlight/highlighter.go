package highlight

import (
	"runtime"
	"slices"
	"sort"
	"sync"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/mattduck/diffyduck/pkg/structure"
)

// MaxJobs is how many files a Highlighter works on at once: half the cores,
// which leaves the rest for the UI and the terminal.
func MaxJobs() int {
	return max(1, runtime.GOMAXPROCS(0)/2)
}

// Highlighter provides syntax highlighting for source code. It is safe for
// concurrent use. At most MaxJobs calls work at once, over all languages, and
// others wait their turn, except HighlightWithStructureNow.
type Highlighter struct {
	theme     Theme
	registry  *Registry
	extractor *structure.Extractor

	// slots holds an entry for each running job that counts towards MaxJobs.
	slots chan struct{}

	// closing is closed by Close, and jobs counts the calls it must wait for.
	closing   chan struct{}
	closeOnce sync.Once
	jobs      sync.WaitGroup

	// mu guards the fields below. It is held to borrow or return a parser and
	// to compile a query, and never while parsing.
	mu     sync.Mutex
	closed bool
	// parsers holds the idle parsers of each language. A parser can't be used
	// by two jobs at once, so each job takes one out, or makes one if there
	// is none, and puts it back afterwards.
	parsers map[string][]*tree_sitter.Parser
	// queries holds one compiled query per language, which jobs share. It is
	// nil for a query that doesn't compile.
	queries map[string]*tree_sitter.Query
}

// New creates a new Highlighter with the default theme.
func New() *Highlighter {
	return NewWithTheme(DefaultTheme())
}

// NewWithTheme creates a new Highlighter with a custom theme.
func NewWithTheme(theme Theme) *Highlighter {
	return &Highlighter{
		theme:     theme,
		registry:  NewRegistry(),
		extractor: structure.NewExtractor(),
		slots:     make(chan struct{}, MaxJobs()),
		closing:   make(chan struct{}),
		parsers:   make(map[string][]*tree_sitter.Parser),
		queries:   make(map[string]*tree_sitter.Query),
	}
}

// Theme returns the highlighter's theme.
func (h *Highlighter) Theme() Theme {
	return h.theme
}

// SupportsFile returns true if the highlighter supports the given filename
// (based on extension, exact filename, or filename predicate match).
// Cannot detect shebang-based languages since it has no content to inspect.
func (h *Highlighter) SupportsFile(filename string) bool {
	return h.registry.ForFile(filename) != nil
}

// Highlight returns spans for the given source code.
// Returns nil if the language is not supported, or after Close.
func (h *Highlighter) Highlight(filename string, content []byte) ([]Span, error) {
	spans, _ := h.run(filename, content, job{spans: true})
	return spans, nil
}

// HighlightWithStructure returns both highlight spans and structure map for the given source code.
// This parses the file once and extracts both, which is more efficient than calling
// Highlight and structure extraction separately.
// Returns (nil, nil, nil) if the language is not supported, or after Close.
func (h *Highlighter) HighlightWithStructure(filename string, content []byte) ([]Span, *structure.Map, error) {
	spans, structMap := h.run(filename, content, job{spans: true, structure: true})
	return spans, structMap, nil
}

// HighlightWithStructureNow is HighlightWithStructure for a file the user is
// waiting for: it doesn't queue behind other jobs or count towards MaxJobs.
func (h *Highlighter) HighlightWithStructureNow(filename string, content []byte) ([]Span, *structure.Map, error) {
	spans, structMap := h.run(filename, content, job{spans: true, structure: true, now: true})
	return spans, structMap, nil
}

// ExtractStructure returns only the structure map for the given source code,
// without computing highlight spans. Returns nil if the language is not
// supported, or after Close.
func (h *Highlighter) ExtractStructure(filename string, content []byte) *structure.Map {
	_, structMap := h.run(filename, content, job{structure: true})
	return structMap
}

// job says what to work out for a file, and whether to do it outside MaxJobs.
type job struct {
	spans, structure, now bool
}

// run does one job: it parses the file and works out what the job asks for.
func (h *Highlighter) run(filename string, content []byte, j job) ([]Span, *structure.Map) {
	cfg := h.registry.ForFileWithContent(filename, content)
	if cfg == nil {
		return nil, nil // Unknown language
	}
	if !h.begin(j.now) {
		return nil, nil // closed
	}
	defer h.end(j.now)

	var query *tree_sitter.Query
	if j.spans {
		if query = h.query(cfg); query == nil {
			return nil, nil
		}
	}
	parser := h.borrowParser(cfg)
	if parser == nil {
		return nil, nil
	}
	tree := parser.Parse(content, nil)
	h.returnParser(cfg, parser) // the tree doesn't need it
	if tree == nil {
		return nil, nil
	}
	defer tree.Close()

	var spans []Span
	if j.spans {
		// Merge overlapping spans - later captures in the query override earlier ones
		// The result is kept for as long as the file is shown, so it is
		// copied to drop the room MergeSpans allocated and didn't use.
		spans = slices.Clone(MergeSpans(h.runQuery(tree.RootNode(), query, content)))
	}
	var structMap *structure.Map
	if j.structure {
		structMap = h.extractor.Extract(tree, content, cfg.Name)
	}
	return spans, structMap
}

// begin waits for a job's turn, unless it is to run now. It returns false if
// the highlighter is closed first. Otherwise end must be called.
func (h *Highlighter) begin(now bool) bool {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	h.jobs.Add(1) // under mu, so that Close either sees it or stops it here
	h.mu.Unlock()
	if now {
		return true
	}
	select {
	case h.slots <- struct{}{}:
	case <-h.closing:
		h.jobs.Done()
		return false
	}
	// With both ready, select picks either, so check again.
	select {
	case <-h.closing:
		h.end(now)
		return false
	default:
		return true
	}
}

func (h *Highlighter) end(now bool) {
	if !now {
		<-h.slots
	}
	h.jobs.Done()
}

// borrowParser returns a parser for the language that no other job is using,
// or nil if the language can't be loaded.
func (h *Highlighter) borrowParser(cfg *LanguageConfig) *tree_sitter.Parser {
	h.mu.Lock()
	if idle := h.parsers[cfg.Name]; len(idle) > 0 {
		parser := idle[len(idle)-1]
		h.parsers[cfg.Name] = idle[:len(idle)-1]
		h.mu.Unlock()
		return parser
	}
	h.mu.Unlock()

	parser := tree_sitter.NewParser()
	if err := parser.SetLanguage(cfg.Language()); err != nil {
		parser.Close()
		return nil
	}
	return parser
}

func (h *Highlighter) returnParser(cfg *LanguageConfig, parser *tree_sitter.Parser) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.parsers[cfg.Name] = append(h.parsers[cfg.Name], parser)
}

// query returns the language's compiled highlight query, or nil if it doesn't
// compile.
func (h *Highlighter) query(cfg *LanguageConfig) *tree_sitter.Query {
	h.mu.Lock()
	defer h.mu.Unlock()
	query, ok := h.queries[cfg.Name]
	if !ok {
		var err *tree_sitter.QueryError
		if query, err = tree_sitter.NewQuery(cfg.Language(), cfg.HighlightQuery); err != nil {
			query = nil // log would be nice but just skip highlighting
		}
		h.queries[cfg.Name] = query
	}
	return query
}

// spanWithOrder tracks capture order for stable sorting.
// When multiple patterns match the same node (e.g., @variable and @function both
// matching an identifier), we need "last match wins" semantics. Since sort.Slice
// isn't stable, we track the order captures were produced and use it as a tiebreaker.
type spanWithOrder struct {
	Span
	order int
}

// runQuery executes the highlight query and collects spans, sorted by start
// position and then by capture order, as MergeSpans needs them.
func (h *Highlighter) runQuery(node *tree_sitter.Node, query *tree_sitter.Query, content []byte) []Span {
	var spansOrdered []spanWithOrder

	cursor := tree_sitter.NewQueryCursor()
	defer cursor.Close()

	captures := cursor.Captures(query, node, content)
	captureNames := query.CaptureNames()

	order := 0
	for {
		match, captureIdx := captures.Next()
		if match == nil {
			break
		}

		// captureIdx is the index into match.Captures for the current capture.
		if captureIdx >= uint(len(match.Captures)) {
			continue
		}

		capture := match.Captures[captureIdx]
		captureName := captureNames[capture.Index]
		cat := CategoryForCapture(captureName)
		if cat == CategoryNone {
			continue
		}

		spansOrdered = append(spansOrdered, spanWithOrder{
			Span: Span{
				Start:    int(capture.Node.StartByte()),
				End:      int(capture.Node.EndByte()),
				Category: cat,
			},
			order: order,
		})
		order++
	}

	// Sort by start position, then by capture order (later captures come last).
	sort.Slice(spansOrdered, func(i, j int) bool {
		if spansOrdered[i].Start != spansOrdered[j].Start {
			return spansOrdered[i].Start < spansOrdered[j].Start
		}
		return spansOrdered[i].order < spansOrdered[j].order
	})

	// Extract just the spans
	spans := make([]Span, len(spansOrdered))
	for i, s := range spansOrdered {
		spans[i] = s.Span
	}

	return spans
}

// Close waits for the jobs that are running, then releases all resources held
// by the highlighter. Jobs still waiting for their turn, and later calls,
// return nothing.
func (h *Highlighter) Close() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closed = true
		close(h.closing)
		h.mu.Unlock()
		h.jobs.Wait()

		h.mu.Lock()
		defer h.mu.Unlock()
		for _, idle := range h.parsers {
			for _, parser := range idle {
				parser.Close()
			}
		}
		for _, query := range h.queries {
			if query != nil {
				query.Close()
			}
		}
		h.parsers = nil
		h.queries = nil
	})
}
