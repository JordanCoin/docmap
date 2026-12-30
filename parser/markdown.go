package parser

import (
	"regexp"
	"strings"
)

// Parse parses markdown content into a Document using goldmark (CommonMark +
// GFM + Obsidian extensions) and derives the legacy Section tree and
// cross-file Reference list from the resulting typed AST.
func Parse(content string) *Document {
	doc := &Document{Source: content}
	source := []byte(content)

	// Build the typed AST first; everything below is derived from it.
	doc.Nodes = parseWithGoldmark(source)

	// Derive the legacy heading-only Section tree.
	doc.Sections, doc.TotalTokens = sectionsFromNodes(doc.Nodes)

	// Collect cross-file .md links from the AST for the references view.
	doc.References = referencesFromNodes(doc.Nodes)

	return doc
}

// sectionsFromNodes flattens the top-level AST in document order, turning
// every Heading into a Section and attaching the blocks that follow it
// (until the next heading) as that section's content, notables, and stats.
func sectionsFromNodes(nodes []Node) ([]*Section, int) {
	var all []*Section
	var current *Section
	var contentBuf strings.Builder

	finalize := func(endLine int) {
		if current == nil {
			return
		}
		raw := strings.TrimSpace(contentBuf.String())
		current.Content = raw
		current.KeyTerms = extractKeyTerms(raw)
		if current.LineEnd == 0 {
			current.LineEnd = endLine
		}
		contentBuf.Reset()
	}

	for _, n := range nodes {
		if h, ok := n.(*Heading); ok {
			finalize(h.LineStart() - 1)
			current = &Section{
				Level:     h.Level,
				Title:     h.Title,
				LineStart: h.LineStart(),
				Tokens:    h.Tokens(),
			}
			all = append(all, current)
			continue
		}
		if current == nil {
			// Blocks before the first heading (frontmatter, intro paragraphs)
			// are ignored by the legacy Section view.
			continue
		}
		contentBuf.WriteString(nodeRaw(n))
		contentBuf.WriteString("\n")
		current.Tokens += n.Tokens()
		current.LineEnd = n.LineEnd()

		nots, refs, stats := collectNotables(n)
		current.Notables = append(current.Notables, nots...)
		current.Refs = append(current.Refs, refs...)
		current.Stats.add(stats)
	}
	finalize(0)

	roots := buildTree(all)

	// Parent sections' LineEnd only reflects their own direct content,
	// stopping where the first child subsection begins. Extend LineEnd so
	// each section covers its entire subtree — this makes AtLine and
	// section-bounded searches work correctly.
	for _, r := range roots {
		extendSectionRange(r)
	}

	return roots, rootTokens(roots)
}

// extendSectionRange recursively pulls up the deepest LineEnd from a
// section's descendants so parents enclose every child.
func extendSectionRange(s *Section) {
	for _, child := range s.Children {
		extendSectionRange(child)
		if child.LineEnd > s.LineEnd {
			s.LineEnd = child.LineEnd
		}
	}
}

// add accumulates counts from other into s.
func (s *NotableStats) add(other NotableStats) {
	s.Tasks += other.Tasks
	s.TasksChecked += other.TasksChecked
	s.WikiLinks += other.WikiLinks
	s.WikiEmbeds += other.WikiEmbeds
	s.Mentions += other.Mentions
	s.IssueRefs += other.IssueRefs
	s.CommitRefs += other.CommitRefs
	s.Emojis += other.Emojis
}

// collectNotables walks root and classifies descendants into per-instance
// notables, inline references, and aggregated counts (stats). Callouts,
// tables, and definition lists are treated as atomic units: their children
// are not traversed, so a wiki link inside a callout won't be counted twice.
func collectNotables(root Node) ([]Node, []Node, NotableStats) {
	var notables, refs []Node
	var stats NotableStats

	Walk(root, func(n Node) bool {
		switch v := n.(type) {
		case *Callout:
			notables = append(notables, v)
			return false
		case *Table:
			notables = append(notables, v)
			return false
		case *CodeBlock:
			notables = append(notables, v)
			return false
		case *MathBlock:
			notables = append(notables, v)
			return false
		case *HTMLBlock:
			notables = append(notables, v)
			return false
		case *FootnoteDef:
			notables = append(notables, v)
			return false
		case *DefinitionList:
			notables = append(notables, v)
			return false
		case *LinkRefDef:
			notables = append(notables, v)
			return false
		case *TaskItem:
			stats.Tasks++
			if v.Checked {
				stats.TasksChecked++
			}
			return true
		case *WikiLink:
			stats.WikiLinks++
			refs = append(refs, v)
			return true
		case *WikiEmbed:
			stats.WikiEmbeds++
			refs = append(refs, v)
			return true
		case *Mention:
			stats.Mentions++
			refs = append(refs, v)
			return true
		case *IssueRef:
			stats.IssueRefs++
			refs = append(refs, v)
			return true
		case *CommitRef:
			stats.CommitRefs++
			refs = append(refs, v)
			return true
		case *Emoji:
			stats.Emojis++
			refs = append(refs, v)
			return true
		}
		return true
	})
	return notables, refs, stats
}

// referencesFromNodes walks the AST and returns every Link whose target is
// a local .md file (with any #anchor stripped).
func referencesFromNodes(nodes []Node) []Reference {
	var out []Reference
	for _, root := range nodes {
		Walk(root, func(n Node) bool {
			l, ok := n.(*Link)
			if !ok {
				return true
			}
			target := l.URL
			if idx := strings.Index(target, "#"); idx >= 0 {
				target = target[:idx]
			}
			if !strings.HasSuffix(target, ".md") {
				return true
			}
			out = append(out, Reference{
				Text:   l.Text,
				Target: target,
				Line:   l.LineStart(),
			})
			return true
		})
	}
	return out
}

// nodeRaw returns the original markdown source fragment for a node so the
// legacy key-term extractor can still scan for **bold** and `code` markers.
// For container nodes it concatenates the raw source of each descendant.
func nodeRaw(n Node) string {
	switch v := n.(type) {
	case *Paragraph:
		return v.Raw
	case *CodeBlock:
		return v.Code
	case *MathBlock:
		return v.TeX
	case *HTMLBlock:
		return v.Raw
	case *Frontmatter:
		return v.Raw
	case *Heading:
		return v.Title
	}
	// Containers: concatenate children's raw text.
	var b strings.Builder
	for _, child := range n.Children() {
		b.WriteString(nodeRaw(child))
		b.WriteString("\n")
	}
	return b.String()
}

// Document represents a parsed markdown document.
//
// The legacy Sections tree is heading-only and is what the renderer
// currently consumes. Nodes holds the richer typed AST produced by the
// new goldmark-based parser (frontmatter, tables, callouts, code blocks,
// Obsidian wiki links, etc.) once it lands. Both exist side-by-side
// during the migration so existing callers keep working.
type Document struct {
	Filename    string
	Source      string // original file text; used by --expand to dump real markdown
	TotalTokens int
	Sections    []*Section
	References  []Reference // Links to other .md files
	Nodes       []Node      // Typed AST (populated by the new parser)

	sourceLines []string // lazy cache for SourceSpan; split once per document
}

// Reference represents a link to another markdown file
type Reference struct {
	Text   string // Link text
	Target string // Target file path
	Line   int    // Line number where reference appears
}

// Section represents a heading and the content that follows it up to the
// next same-or-higher heading.
//
// Notables lists the discoverable block nodes inside this section that an
// agent might want to jump to directly — callouts, tables, code blocks,
// math blocks, HTML blocks, footnote definitions, definition lists. It is
// populated one-per-instance so the renderer can print each as its own line.
//
// Refs lists the inline references counted in Stats (wiki links, embeds,
// mentions, issues, commits, emoji) for the --type drill-down.
//
// Stats aggregates counts of things that would be noisy per-instance
// (task list items, Obsidian wiki links, Obsidian embeds). They are
// rendered as a single summary line per section.
type Section struct {
	Level     int // 1 = #, 2 = ##, etc.
	Title     string
	Content   string   // raw content (excluding children)
	Tokens    int      // estimated tokens for this section
	KeyTerms  []string // extracted key concepts
	Children  []*Section
	Parent    *Section
	LineStart int
	LineEnd   int
	Notables  []Node
	Refs      []Node
	Stats     NotableStats
}

// NotableStats aggregates counts of constructs that would be noisy if
// listed per-instance under a section.
type NotableStats struct {
	Tasks        int
	TasksChecked int
	WikiLinks    int
	WikiEmbeds   int
	Mentions     int
	IssueRefs    int
	CommitRefs   int
	Emojis       int
}

// Token estimation: ~4 chars per token (rough approximation)
func estimateTokens(s string) int {
	return len(s) / 4
}

// buildTree organizes flat sections into a tree based on heading levels
func buildTree(sections []*Section) []*Section {
	if len(sections) == 0 {
		return nil
	}

	var roots []*Section
	var stack []*Section

	for _, section := range sections {
		// Pop stack until we find a parent with lower level
		for len(stack) > 0 && stack[len(stack)-1].Level >= section.Level {
			stack = stack[:len(stack)-1]
		}

		if len(stack) == 0 {
			roots = append(roots, section)
		} else {
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, section)
			section.Parent = parent
		}

		stack = append(stack, section)
	}

	// Calculate cumulative tokens (including children)
	for _, root := range roots {
		calculateCumulativeTokens(root)
	}

	return roots
}

// rootTokens is a document's token total. Section counts are cumulative
// (each includes its children), so only the roots are summed; summing every
// section counts nested text once per ancestor.
func rootTokens(roots []*Section) int {
	total := 0
	for _, r := range roots {
		total += r.Tokens
	}
	return total
}

func calculateCumulativeTokens(s *Section) int {
	total := s.Tokens
	for _, child := range s.Children {
		total += calculateCumulativeTokens(child)
	}
	s.Tokens = total
	return total
}

// extractKeyTerms pulls out bold text, code, and quoted terms
func extractKeyTerms(content string) []string {
	var terms []string
	seen := make(map[string]bool)

	// Bold text: **term** or __term__
	boldRe := regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	for _, match := range boldRe.FindAllStringSubmatch(content, -1) {
		term := match[1]
		if term == "" {
			term = match[2]
		}
		term = strings.TrimSpace(term)
		if term != "" && !seen[term] && len(term) < 50 {
			terms = append(terms, term)
			seen[term] = true
		}
	}

	// Inline code: `term`
	codeRe := regexp.MustCompile("`([^`]+)`")
	for _, match := range codeRe.FindAllStringSubmatch(content, 10) {
		term := strings.TrimSpace(match[1])
		if term != "" && !seen[term] && len(term) < 40 {
			terms = append(terms, term)
			seen[term] = true
		}
	}

	// Limit terms
	if len(terms) > 5 {
		terms = terms[:5]
	}

	return terms
}

// GetSection finds the section that best matches name (case-insensitive).
// See FindSections for what "best" means.
func (d *Document) GetSection(name string) *Section {
	if found := d.FindSections(name); len(found) > 0 {
		return found[0]
	}
	return nil
}

// FindSections returns every section matching name, best first: an exact
// title, then a title that starts with name, then one that merely contains
// it; document order within each rank. A first-substring match is the wrong
// default when a paper titled "… Smudgeplot …" also has a section called
// "Smudgeplot".
//
// name may be a breadcrumb, "Parent > Child": the last part is matched
// against the title and the earlier parts, in order, against its ancestors.
func (d *Document) FindSections(name string) []*Section {
	parts := strings.Split(strings.ToLower(name), ">")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	leaf := parts[len(parts)-1]
	if leaf == "" {
		return nil
	}
	ancestors := parts[:len(parts)-1]
	var ranked [3][]*Section
	for _, s := range d.GetAllSections() {
		title := strings.ToLower(strings.TrimSpace(s.Title))
		rank := -1
		switch {
		case title == leaf:
			rank = 0
		case strings.HasPrefix(title, leaf):
			rank = 1
		case strings.Contains(title, leaf):
			rank = 2
		}
		if rank < 0 || !ancestorsMatch(s, ancestors) {
			continue
		}
		ranked[rank] = append(ranked[rank], s)
	}
	return append(append(ranked[0], ranked[1]...), ranked[2]...)
}

// ancestorsMatch reports whether want, outermost first, appears in order
// among s's ancestor titles.
func ancestorsMatch(s *Section, want []string) bool {
	i := len(want) - 1
	for p := s.Parent; p != nil && i >= 0; p = p.Parent {
		if strings.Contains(strings.ToLower(p.Title), want[i]) {
			i--
		}
	}
	return i < 0
}

// SuggestSections returns up to limit section titles that share a word with
// name, for "did you mean" output when a lookup finds nothing.
func (d *Document) SuggestSections(name string, limit int) []string {
	var words []string
	for _, w := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 0x7F)
	}) {
		if len(w) >= 3 {
			words = append(words, w)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range d.GetAllSections() {
		if len(out) >= limit {
			break
		}
		title := strings.ToLower(s.Title)
		for _, w := range words {
			// A shared word, or a shared four-letter stem ("installing" ~ "install").
			if strings.Contains(title, w) || (len(w) >= 5 && strings.Contains(title, w[:4])) {
				if !seen[s.Title] {
					seen[s.Title] = true
					out = append(out, s.Title)
				}
				break
			}
		}
	}
	return out
}

// SourceSpan returns the original source for the inclusive 1-based line
// range. Empty when Source was not captured (PDF) or the range is invalid.
// Lines are split once per document and reused across calls.
func (d *Document) SourceSpan(start, end int) string {
	if d == nil || d.Source == "" {
		return ""
	}
	lines := d.cachedSourceLines()
	if start < 1 {
		start = 1
	}
	if end < 1 || end > len(lines) {
		end = len(lines)
	}
	if start > end {
		return ""
	}
	return strings.Join(lines[start-1:end], "\n")
}

func (d *Document) cachedSourceLines() []string {
	if d.sourceLines == nil {
		d.sourceLines = strings.Split(d.Source, "\n")
	}
	return d.sourceLines
}

// Summary walks the typed AST once and returns inventory counts for every
// notable construct in the document. Used by the renderer to draw the
// file header's content summary.
func (d *Document) Summary() ContentSummary {
	var s ContentSummary
	for _, root := range d.Nodes {
		Walk(root, func(n Node) bool {
			switch v := n.(type) {
			case *Callout:
				s.Callouts++
				return false
			case *Table:
				s.Tables++
				return false
			case *CodeBlock:
				s.CodeBlocks++
				return false
			case *MathBlock:
				s.MathBlocks++
				return false
			case *HTMLBlock:
				raw := strings.TrimSpace(v.Raw)
				if !strings.HasPrefix(raw, "<!--") && !strings.HasPrefix(raw, "</") {
					s.HTMLBlocks++
				}
				return false
			case *FootnoteDef:
				s.Footnotes++
				return false
			case *DefinitionList:
				s.DefLists++
				return false
			case *LinkRefDef:
				s.LinkRefDefs++
				return false
			case *TaskItem:
				s.Tasks++
				if v.Checked {
					s.TasksChecked++
				}
			case *WikiLink:
				s.WikiLinks++
			case *WikiEmbed:
				s.WikiEmbeds++
			case *Mention:
				s.Mentions++
			case *IssueRef:
				s.IssueRefs++
			case *CommitRef:
				s.CommitRefs++
			case *Emoji:
				s.Emojis++
			}
			return true
		})
	}
	return s
}

// GetAllSections returns a flat list of all sections
func (d *Document) GetAllSections() []*Section {
	var all []*Section
	var collect func([]*Section)
	collect = func(sections []*Section) {
		for _, s := range sections {
			all = append(all, s)
			collect(s.Children)
		}
	}
	collect(d.Sections)
	return all
}
