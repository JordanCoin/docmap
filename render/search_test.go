package render

import (
	"strings"
	"testing"

	"github.com/JordanCoin/docmap/parser"
)

func searchDocs() []*parser.Document {
	a := parser.Parse("# Guide\n\nUse github for hosting.\n\n## Hub files\n\nA hub is imported by many.\nEvery hub matters.\n\n## Other\n\nThe hub again.\n")
	a.Filename = "a.md"
	b := parser.Parse("# Notes\n\n```bash\necho hi\n```\n\n## More\n\n```go\nfmt.Println()\n```\n")
	b.Filename = "b.md"
	c := parser.Parse("# Empty\n\nprose only\n")
	c.Filename = "c.md"
	return []*parser.Document{a, b, c}
}

func TestSearchResultsShowLinesAndRank(t *testing.T) {
	docs := searchDocs()
	found := RankSearchResults(FindSearchResults(docs, "hub"))
	var order []string
	for _, r := range found {
		order = append(order, r.Section.Title)
	}
	// Title match first, then whole-word matches, then "github".
	if got := strings.Join(order, "|"); got != "Hub files|Other|Guide" {
		t.Fatalf("rank order = %q", got)
	}
	if found[0].Count != 3 || !found[0].TitleMatch || !found[0].WholeWord {
		t.Fatalf("top result = %+v", found[0])
	}
	if found[2].WholeWord {
		t.Fatal(`"github" is not a whole-word match for "hub"`)
	}

	out := captureTree(t, func() { SearchResults(docs, "hub") })
	for _, want := range []string{
		"3 sections match 'hub' · 5 lines",
		"a.md > Guide > Hub files (",
		":7  A hub is imported by many.",
		":8  Every hub matters.",
		":3  Use github for hosting.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("search output missing %q:\n%s", want, out)
		}
	}
	// Document order is still what FindSearchResults returns (--compact, --json).
	if first := FindSearchResults(docs, "hub")[0].Section.Title; first != "Guide" {
		t.Fatalf("FindSearchResults should keep document order, got %q first", first)
	}
}

func TestSearchResultsCapsLongLists(t *testing.T) {
	var b strings.Builder
	b.WriteString("# Top\n\n")
	for i := 0; i < maxSearchSections+7; i++ {
		b.WriteString("## Part\n\nneedle here\n\n")
	}
	doc := parser.Parse(b.String())
	doc.Filename = "big.md"
	out := captureTree(t, func() { SearchResults([]*parser.Document{doc}, "needle") })
	if !strings.Contains(out, "… 7 more sections") || strings.Count(out, "needle here") != maxSearchSections {
		t.Fatalf("expected %d shown and 7 hidden:\n%s", maxSearchSections, out)
	}
}

func TestTypeFilterDocs(t *testing.T) {
	docs := searchDocs()
	out := captureTree(t, func() { TypeFilterDocs(docs, "code", "", "") })
	if !strings.Contains(out, "2 code blocks in 1 of 3 files") {
		t.Fatalf("missing total:\n%s", out)
	}
	if !strings.Contains(out, "echo hi") || !strings.Contains(out, "fmt.Println()") {
		t.Fatalf("code rows should preview their first line:\n%s", out)
	}
	if strings.Contains(out, "a.md") || strings.Contains(out, "c.md") {
		t.Fatalf("documents without the construct must be skipped:\n%s", out)
	}
	out = captureTree(t, func() { TypeFilterDocs(docs, "code", "go", "") })
	if strings.Contains(out, "echo hi") || !strings.Contains(out, "1 code block") {
		t.Fatalf("--lang go:\n%s", out)
	}
	out = captureTree(t, func() { TypeFilterDocs(docs, "math", "", "") })
	if !strings.Contains(out, "No math blocks found in 3 files.") {
		t.Fatalf("empty result:\n%s", out)
	}
}

func TestResolveRefTarget(t *testing.T) {
	cases := []struct{ from, target, want string }{
		{"docs/a.md", "../README.md", "README.md"},
		{"docs/a.md", "b.md", "docs/b.md"},
		{"docs/a.md", "./sub/c.md", "docs/sub/c.md"},
		{"README.md", "docs/a.md", "docs/a.md"},
		{"README.md", "../outside.md", "../outside.md"},
		{"docs/a.md", "https://example.com/x.md", "https://example.com/x.md"},
		{"docs/a.md", "/abs/x.md", "/abs/x.md"},
	}
	for _, c := range cases {
		if got := resolveRefTarget(c.from, c.target); got != c.want {
			t.Errorf("resolveRefTarget(%q, %q) = %q, want %q", c.from, c.target, got, c.want)
		}
	}
}

func TestRefsTreeInlinePaths(t *testing.T) {
	guide := parser.Parse("# Guide\n\nSee `docs/other.md`, `./other.md#start`, and `../README.md`.\n")
	guide.Filename = "docs/guide.md"
	other := parser.Parse("# Other\n\nRead `guide.md`. Also [guide](guide.md).\n")
	other.Filename = "docs/other.md"
	docs := []*parser.Document{guide, other, {Filename: "README.md"}, {Filename: "guide.md"}}

	out := captureTree(t, func() { RefsTree(docs, ".") })
	if !containsAll(out, "1 link between docs", "└──▶ docs/guide.md") || strings.Contains(out, "(mention)") {
		t.Fatalf("links only:\n%s", out)
	}
	out = captureTree(t, func() { RefsTreeWithMentions(docs, ".", true) })
	if !containsAll(out, "1 link, 2 mentions", "├──▷ docs/other.md (mention)", "└──▷ README.md (mention)", "└──▶ docs/guide.md") ||
		strings.Contains(out, "HUBS:") {
		t.Fatalf("resolved and deduplicated paths:\n%s", out)
	}
}

func TestRefsTreeCodeContexts(t *testing.T) {
	for _, tt := range []struct{ name, input string }{
		{"heading", "# See `other.md`"},
		{"table header", "| `other.md` |\n| --- |\n| next |"},
		{"table cell", "| Path |\n| --- |\n| **`other.md`** |"},
		{"root dot", "See `./docs/other.md`"},
		{"root parent", "See `docs/old/../other.md`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			guide := parser.Parse(tt.input + "\n")
			guide.Filename = "docs/guide.md"
			docs := []*parser.Document{guide, {Filename: "docs/other.md"}}
			out := captureTree(t, func() { RefsTreeWithMentions(docs, ".", true) })
			if !containsAll(out, "0 links, 1 mention", "└──▷ docs/other.md (mention)") {
				t.Fatalf("expected a mention from %s:\n%s", tt.name, out)
			}
		})
	}
}

func TestInlinePathContext(t *testing.T) {
	doc := parser.Parse("# Root `b.md`\n\n| Path |\n| --- |\n| [`b.md`](b.md) |\n")
	doc.Filename = "a.md"
	docs := []*parser.Document{doc, {Filename: "b.md"}}
	out := captureTree(t, func() { RefsTreeWithMentions(docs, ".", true) })
	if !containsAll(out, "1 link, 0 mentions", "└──▶ b.md") {
		t.Errorf("table link should take precedence:\n%s", out)
	}
	out = captureTree(t, func() { AtLine(doc, 1) })
	if !containsAll(out, "heading L1", "level=1", "Root b.md") {
		t.Errorf("lost heading context:\n%s", out)
	}
}

func TestRefsTreeMentionsOnly(t *testing.T) {
	doc := parser.Parse("# Guide\n\n`self.md` `missing.md` `cat b.md` `https://host/b.md` or b.md.\n\n```\n`b.md`\n```\n")
	doc.Filename = "self.md"
	docs := []*parser.Document{doc, {Filename: "b.md"}}
	out := captureTree(t, func() { RefsTreeWithMentions(docs, ".", true) })
	if !strings.Contains(out, "No Markdown links or inline-code path mentions") {
		t.Fatalf("unexpected mention:\n%s", out)
	}
	docs[0] = parser.Parse("- See `b.md`\n")
	docs[0].Filename = "self.md"
	out = captureTree(t, func() { RefsTree(docs, ".") })
	if !containsAll(out, "links only", "--include-mentions") {
		t.Fatalf("missing hint:\n%s", out)
	}
	out = captureTree(t, func() { RefsTreeWithMentions(docs, ".", true) })
	if !containsAll(out, "0 links, 1 mention", "└──▷ b.md (mention)") {
		t.Fatalf("mentions only:\n%s", out)
	}
}

func TestSectionNotFoundSuggests(t *testing.T) {
	doc := parser.Parse("# Tool\n\n## Installing\n\nx\n\n## Usage notes\n\ny\n")
	doc.Filename = "r.md"
	out := captureTree(t, func() { ExpandSection(doc, "install guide") })
	if !strings.Contains(out, "Section 'install guide' not found") || !strings.Contains(out, "closest:\n  Installing") {
		t.Fatalf("suggestion output:\n%s", out)
	}
	out = captureTree(t, func() { ExpandSection(doc, "zzz") })
	if !strings.Contains(out, "sections here:\n  Installing\n  Usage notes") {
		t.Fatalf("outline fallback:\n%s", out)
	}
}
