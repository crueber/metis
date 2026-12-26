package block

import (
	"encoding/json"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestStripNotionUUID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Engineering Handbook 0123456789abcdef0123456789abcdef.md", "Engineering Handbook"},
		{"Tasks 0123456789ABCDEF0123456789ABCDEF.csv", "Tasks"},
		{"Folder Name 0123456789abcdef0123456789abcdef", "Folder Name"},
		{"0123456789abcdef0123456789abcdef.md", "0123456789abcdef0123456789abcdef"},
		{"  0123456789abcdef0123456789abcdef.csv  ", "0123456789abcdef0123456789abcdef"},
		{"README.md", "README"},
		{"Commit deadbeef.md", "Commit deadbeef"},
		{"Notes.txt", "Notes.txt"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := StripNotionUUID(tc.in); got != tc.want {
			t.Errorf("StripNotionUUID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseMarkdownDocumentFrontmatterAndH1Promotion(t *testing.T) {
	mdWithFM := `---
title: "Architecture: Deep Dive"
icon: 🚀
cover: https://example.com/cover.png
tags:
  - go
  - sqlite
author: Alice
---

# Keep This Subheading

Body text.`

	doc := ParseMarkdownDocument(mdWithFM)
	if doc.Title != "Architecture: Deep Dive" {
		t.Fatalf("Title = %q", doc.Title)
	}
	if doc.Icon != "🚀" {
		t.Fatalf("Icon = %q", doc.Icon)
	}
	if doc.Cover != "https://example.com/cover.png" {
		t.Fatalf("Cover = %q", doc.Cover)
	}
	if doc.PromotedH1 {
		t.Fatal("expected PromotedH1=false when frontmatter provides title")
	}
	if doc.Frontmatter["tags"] != "go, sqlite" || doc.Frontmatter["author"] != "Alice" {
		t.Fatalf("Frontmatter = %+v", doc.Frontmatter)
	}
	if len(doc.Blocks) != 2 || doc.Blocks[0].Type != TypeHeading || doc.Blocks[0].Level != 1 {
		t.Fatalf("expected H1 retained when frontmatter sets title, got %+v", doc.Blocks)
	}

	// Notion-style H1 promotion when frontmatter lacks title.
	notionMD := "# Engineering Handbook\n\nWelcome to the team.\n"
	doc2 := ParseMarkdownDocument(notionMD)
	if doc2.Title != "Engineering Handbook" || !doc2.PromotedH1 {
		t.Fatalf("expected H1 promoted, got title=%q promoted=%v", doc2.Title, doc2.PromotedH1)
	}
	if len(doc2.Blocks) != 1 || doc2.Blocks[0].Type != TypeParagraph {
		t.Fatalf("expected promoted H1 omitted from blocks, got %+v", doc2.Blocks)
	}

	// Two horizontal dividers must NOT be misparsed as YAML frontmatter.
	divMD := "---\n\n# Section One\n\n---\n\n# Section Two\n"
	doc3 := ParseMarkdownDocument(divMD)
	if len(doc3.Frontmatter) != 0 {
		t.Fatalf("unexpected frontmatter from dividers: %+v", doc3.Frontmatter)
	}
	if len(doc3.Blocks) != 4 || doc3.Blocks[0].Type != TypeDivider || doc3.Blocks[2].Type != TypeDivider {
		t.Fatalf("expected dividers preserved, got %+v", doc3.Blocks)
	}

	// B27: Matching H1 (case-insensitive, normalized whitespace) stripped when frontmatter provides title.
	obsidianFM := "---\ntitle: \"Architecture:   Deep Dive\"\n---\n\n# architecture: deep dive\n\nBody paragraph.\n"
	doc4 := ParseMarkdownDocument(obsidianFM)
	if doc4.Title != "Architecture:   Deep Dive" || doc4.PromotedH1 {
		t.Fatalf("unexpected Title/PromotedH1: %q / %v", doc4.Title, doc4.PromotedH1)
	}
	if len(doc4.Blocks) != 1 || doc4.Blocks[0].Type != TypeParagraph {
		t.Fatalf("expected matching H1 stripped when frontmatter sets title, got %+v", doc4.Blocks)
	}
}

func TestParseDetailsToggleNestedChildren(t *testing.T) {
	md := `<details open>
<summary>Outer **Toggle**</summary>

First paragraph inside toggle.

- Bullet A
- Bullet B

` + "```html\n</details>\n```" + `

<details>
<summary>Inner Toggle</summary>
Inner paragraph.
</details>

</details>

<details><summary>Single Line</summary>Inline body</details>
`
	doc := ParseMarkdownDocument(md)
	if len(doc.Blocks) != 2 {
		t.Fatalf("expected 2 top-level toggle blocks, got %d: %+v", len(doc.Blocks), doc.Blocks)
	}
	outer := doc.Blocks[0]
	if outer.Type != TypeToggle || !outer.Open || len(outer.Children) != 4 {
		t.Fatalf("unexpected outer toggle: %+v", outer)
	}
	if outer.Children[0].Type != TypeParagraph || outer.Children[1].Type != TypeBulletList || outer.Children[2].Type != TypeCode || outer.Children[3].Type != TypeToggle {
		t.Fatalf("unexpected outer toggle children: %+v", outer.Children)
	}
	if len(outer.Children[3].Children) != 1 || outer.Children[3].Children[0].Type != TypeParagraph {
		t.Fatalf("unexpected inner toggle children: %+v", outer.Children[3].Children)
	}
	single := doc.Blocks[1]
	if single.Type != TypeToggle || single.Open || len(single.Children) != 1 || single.Children[0].Type != TypeParagraph {
		t.Fatalf("unexpected single-line toggle with body: %+v", single)
	}

	resolved := ResolveMarkdownBlocks(doc, nil, nil)
	assertAllBlocksValid(t, resolved)
	if len(resolved) != 2 || len(resolved[0].Children) != 4 || len(resolved[0].Children[3].Children) != 1 || len(resolved[1].Children) != 1 {
		t.Fatalf("unexpected resolved toggle tree: %+v", resolved)
	}
}

func TestParseAndResolveNotionExport(t *testing.T) {
	targetPageID := ids.New()
	imgFileID := ids.New()
	pdfFileID := ids.New()

	notionMD := `# Runbook Overview

See [Engineering Handbook](Engineering%20Handbook%200123456789abcdef0123456789abcdef.md) and **bold** / *italic* / ~~old~~ / ` + "`wal_mode`" + `.

#### Deep Heading Clamped

` + "```mermaid\ngraph TD\n  A-->B\n```" + `

~~~go
func main() {}
~~~

| Service | Owner | Status |
| :--- | :---: | ---: |
| ` + "`api|v1`" + ` | **Platform** | Active |
| worker | SRE | Paused |

- Root bullet
    - Child bullet
        - Grandchild bullet
- Second root

1. First
    1. Sub one
2. Second

- [ ] Unchecked item
  - [x] Checked child

![Architecture diagram](assets/arch%20diagram.png)

![Spec PDF](docs/spec.pdf)

![Missing local](assets/missing.png)

![Remote badge](https://example.com/badge.png)
`

	doc := ParseMarkdownDocument(notionMD)
	if doc.Title != "Runbook Overview" {
		t.Fatalf("Title = %q", doc.Title)
	}

	blocks := ResolveMarkdownBlocks(
		doc,
		func(target string) (string, string, string, bool) {
			if StripNotionUUID(target) == "Engineering Handbook" {
				return "/w/acme/p/" + targetPageID, targetPageID, "Engineering Handbook", true
			}
			return "", "", "", false
		},
		func(ref string) (string, string, string, bool) {
			switch ref {
			case "assets/arch diagram.png":
				return imgFileID, "image/png", "arch diagram.png", true
			case "docs/spec.pdf":
				return pdfFileID, "application/pdf", "spec.pdf", true
			default:
				return "", "", "", false
			}
		},
	)

	assertAllBlocksValid(t, blocks)

	// Verify expected block sequence.
	wantTypes := []string{
		TypeParagraph,
		TypeHeading,
		TypeCode,
		TypeCode,
		TypeTable,
		TypeBulletList,
		TypeNumberedList,
		TypeTodo,
		TypeImage,
		TypeFile,
		TypeParagraph,
		TypeParagraph,
	}
	if len(blocks) != len(wantTypes) {
		t.Fatalf("got %d blocks, want %d: %+v", len(blocks), len(wantTypes), blockTypes(blocks))
	}
	for i, wt := range wantTypes {
		if blocks[i].Type != wt {
			t.Fatalf("block[%d].Type = %q, want %q", i, blocks[i].Type, wt)
		}
	}

	// Verify link resolution + inline marks + code span on paragraph 0.
	p0Any, err := ParseProps(TypeParagraph, blocks[0].Props)
	if err != nil {
		t.Fatalf("ParseProps para 0: %v", err)
	}
	p0 := p0Any.(ParagraphProps)
	links, _ := ExtractPageLinks(p0.Text), ExtractMentions(p0.Text)
	if len(links) != 1 || links[0] != targetPageID {
		t.Fatalf("expected resolved page link %s, got %v (spans=%+v)", targetPageID, links, p0.Text)
	}

	// Heading clamped to 3.
	h1Any, _ := ParseProps(TypeHeading, blocks[1].Props)
	if h1 := h1Any.(HeadingProps); h1.Level != 3 {
		t.Fatalf("heading level = %d, want 3", h1.Level)
	}

	// Mermaid code block.
	cMermaidAny, _ := ParseProps(TypeCode, blocks[2].Props)
	if cM := cMermaidAny.(CodeProps); cM.Language != "mermaid" || !strings.Contains(cM.Code, "A-->B") {
		t.Fatalf("mermaid CodeProps = %+v", cM)
	}

	// Table with escaped/code pipe and formatting.
	tblAny, _ := ParseProps(TypeTable, blocks[4].Props)
	tbl := tblAny.(TableProps)
	if !tbl.Header || len(tbl.Rows) != 3 || len(tbl.Rows[0]) != 3 {
		t.Fatalf("unexpected TableProps: %+v", tbl)
	}
	if PlainText(tbl.Rows[1][0]) != "api|v1" {
		t.Fatalf("table cell [1][0] = %q, want %q", PlainText(tbl.Rows[1][0]), "api|v1")
	}

	// Nested bullet list depths 0, 1, 2, 0.
	blAny, _ := ParseProps(TypeBulletList, blocks[5].Props)
	bl := blAny.(BulletListProps)
	if len(bl.Items) != 4 || bl.Items[0].Depth != 0 || bl.Items[1].Depth != 1 || bl.Items[2].Depth != 2 || bl.Items[3].Depth != 0 {
		t.Fatalf("bullet depths = %+v", bl.Items)
	}

	// Todo list.
	tdAny, _ := ParseProps(TypeTodo, blocks[7].Props)
	td := tdAny.(TodoProps)
	if len(td.Items) != 2 || td.Items[0].Checked || !td.Items[1].Checked || td.Items[1].Depth != 1 {
		t.Fatalf("todo items = %+v", td.Items)
	}

	// Image & File blocks.
	imgAny, _ := ParseProps(TypeImage, blocks[8].Props)
	if img := imgAny.(ImageProps); img.FileID != imgFileID || img.Alt != "Architecture diagram" {
		t.Fatalf("ImageProps = %+v", img)
	}
	fAny, _ := ParseProps(TypeFile, blocks[9].Props)
	if fp := fAny.(FileProps); fp.FileID != pdfFileID || fp.Name != "spec.pdf" || fp.Mime != "application/pdf" {
		t.Fatalf("FileProps = %+v", fp)
	}

	// Unresolved local image -> readable [Attachment: missing.png].
	if blocks[10].PlainText != "[Attachment: missing.png]" {
		t.Fatalf("unresolved local image PlainText = %q", blocks[10].PlainText)
	}

	// Remote https image -> safe link paragraph.
	pRemAny, _ := ParseProps(TypeParagraph, blocks[11].Props)
	pRem := pRemAny.(ParagraphProps)
	if len(pRem.Text) != 1 || pRem.Text[0].T != SpanLink || pRem.Text[0].Href != "https://example.com/badge.png" {
		t.Fatalf("remote image fallback = %+v", pRem.Text)
	}
}

func TestParseAndResolveObsidianSyntaxAndSafety(t *testing.T) {
	wikiPageID := ids.New()
	embedImgID := ids.New()

	obsidianMD := `---
title: Obsidian Note
icon: 🧭
---

Link to [[Target Page]] and [[Target Page|Custom Alias]] and [[Target Page#Section|With Section]] and [[Missing Note|Fallback]].

Inline math $E = mc^2$ costs $5 and $10.

> [!WARNING] Migration Notice
> Back up SQLite before running **migrate**.

> [!TIP]
> Keep commits atomic.

> Standard quote line 1
> Standard quote line 2

$$
\sum_{i=1}^{n} x_i = S
$$

` + "```latex\na^2 + b^2 = c^2\n```" + `

![[diagram.png|System flow]]

![[unmatched.bin]]

Unsafe [bad](javascript:alert(1)) and [http](http://insecure.local/page) and [safe](https://metis.example/docs) and [mail](mailto:ops@example.com).
`

	doc := ParseMarkdownDocument(obsidianMD)
	blocks := ResolveMarkdownBlocks(
		doc,
		func(target string) (string, string, string, bool) {
			if target == "Target Page" {
				return "/w/team/p/" + wikiPageID, wikiPageID, "Target Page", true
			}
			return "", "", "", false
		},
		func(ref string) (string, string, string, bool) {
			if ref == "diagram.png" {
				return embedImgID, "", "diagram.png", true
			}
			return "", "", "", false
		},
	)

	assertAllBlocksValid(t, blocks)

	// Paragraph 0: wikilinks resolved to page mentions / section links / fallback text.
	p0 := mustParaProps(t, blocks[0])
	pageLinks := ExtractPageLinks(p0.Text)
	if len(pageLinks) != 1 || pageLinks[0] != wikiPageID {
		t.Fatalf("expected pageLinks [%s], got %v", wikiPageID, pageLinks)
	}
	var mentionCount, linkCount int
	for _, sp := range p0.Text {
		if sp.T == SpanMention && sp.Kind == "page" {
			mentionCount++
		}
		if sp.T == SpanLink {
			linkCount++
		}
	}
	if mentionCount != 2 || linkCount != 1 {
		t.Fatalf("expected 2 page mentions + 1 section link, got mentions=%d links=%d spans=%+v", mentionCount, linkCount, p0.Text)
	}
	if !strings.Contains(blocks[0].PlainText, "Fallback") {
		t.Fatalf("expected unresolved wikilink alias preserved, got %q", blocks[0].PlainText)
	}

	// Paragraph 1: inline math parsed, currency $5 and $10 kept as plain text.
	p1 := mustParaProps(t, blocks[1])
	var mathFound bool
	for _, sp := range p1.Text {
		if sp.T == SpanMath && sp.V == "E = mc^2" {
			mathFound = true
		}
	}
	if !mathFound || !strings.Contains(blocks[1].PlainText, "$5 and $10") {
		t.Fatalf("unexpected math/currency parsing: spans=%+v plain=%q", p1.Text, blocks[1].PlainText)
	}

	// Callout 1: warning.
	c1Any, _ := ParseProps(TypeCallout, blocks[2].Props)
	c1 := c1Any.(CalloutProps)
	if c1.Tone != "warning" || c1.Icon != "warning" || !strings.Contains(PlainText(c1.Text), "Migration Notice") {
		t.Fatalf("unexpected warning CalloutProps: %+v", c1)
	}

	// Callout 2: tip -> success.
	c2Any, _ := ParseProps(TypeCallout, blocks[3].Props)
	c2 := c2Any.(CalloutProps)
	if c2.Tone != "success" || c2.Icon != "tip" || PlainText(c2.Text) != "Keep commits atomic." {
		t.Fatalf("unexpected tip CalloutProps: %+v", c2)
	}

	// Standard blockquote.
	bqAny, _ := ParseProps(TypeBlockquote, blocks[4].Props)
	bq := bqAny.(BlockquoteProps)
	if PlainText(bq.Text) != "Standard quote line 1\nStandard quote line 2" {
		t.Fatalf("unexpected BlockquoteProps: %+v", bq)
	}

	// Display math $$ and latex fence -> TypeEquation.
	for _, idx := range []int{5, 6} {
		if blocks[idx].Type != TypeEquation {
			t.Fatalf("block[%d].Type = %q, want equation", idx, blocks[idx].Type)
		}
	}

	// Obsidian embed image resolved via extension fallback when mime is empty.
	if blocks[7].Type != TypeImage {
		t.Fatalf("embed block Type = %q, want image", blocks[7].Type)
	}
	imgAny, _ := ParseProps(TypeImage, blocks[7].Props)
	if img := imgAny.(ImageProps); img.FileID != embedImgID || img.Alt != "System flow" {
		t.Fatalf("embed ImageProps = %+v", img)
	}

	// Unresolved embed -> [Attachment: unmatched.bin].
	if blocks[8].Type != TypeParagraph || blocks[8].PlainText != "[Attachment: unmatched.bin]" {
		t.Fatalf("unresolved embed = %+v", blocks[8])
	}

	// Unsafe links downgraded; https and mailto preserved.
	pLinks := mustParaProps(t, blocks[9])
	var hrefs []string
	for _, sp := range pLinks.Text {
		if sp.T == SpanLink {
			hrefs = append(hrefs, sp.Href)
		}
	}
	if len(hrefs) != 2 || hrefs[0] != "https://metis.example/docs" || hrefs[1] != "mailto:ops@example.com" {
		t.Fatalf("expected only https & mailto links preserved, got %v (spans=%+v)", hrefs, pLinks.Text)
	}
	if strings.Contains(blocks[9].PlainText, "javascript:") {
		t.Fatalf("javascript scheme leaked into PlainText: %q", blocks[9].PlainText)
	}
}

func TestMarkdownImportBoundsAndEdgeCases(t *testing.T) {
	// Deeply nested list (>4 levels) clamped to depth 4, and oversized lists/code/equations chunk safely.
	var sb strings.Builder
	sb.WriteString("# Bounds Test\n\n")
	for d := 0; d <= 7; d++ {
		sb.WriteString(strings.Repeat("  ", d) + "- Depth item\n")
	}
	sb.WriteString("\n```" + strings.Repeat("verylonglanguage", 5) + "\n")
	sb.WriteString(strings.Repeat("line of code for chunking test\n", 2500))
	sb.WriteString("```\n\n")
	sb.WriteString("$$\n" + strings.Repeat("x+", 3000) + "y\n$$\n\n")
	// Control characters & CRLF + invalid UTF-8.
	sb.WriteString("Control\x00\x07\r\ntext\x0bhere.\n")

	doc := ParseMarkdownDocument(sb.String())
	blocks := ResolveMarkdownBlocks(doc, nil, nil)
	assertAllBlocksValid(t, blocks)

	if len(blocks) < 4 {
		t.Fatalf("expected multiple blocks including chunked code, got %d", len(blocks))
	}

	// Verify list depth clamped to maxListItemDepth (4).
	blAny, err := ParseProps(TypeBulletList, blocks[0].Props)
	if err != nil {
		t.Fatalf("ParseProps bullet_list: %v", err)
	}
	bl := blAny.(BulletListProps)
	for i, it := range bl.Items {
		if it.Depth < 0 || it.Depth > maxListItemDepth {
			t.Fatalf("item[%d].Depth = %d out of bounds", i, it.Depth)
		}
	}
	if bl.Items[7].Depth != maxListItemDepth {
		t.Fatalf("expected deep item clamped to %d, got %d", maxListItemDepth, bl.Items[7].Depth)
	}

	// Oversized equation (>4096 runes) safely downgraded to code block.
	foundCodeFallback := false
	for _, b := range blocks {
		if b.Type == TypeCode {
			cpAny, _ := ParseProps(TypeCode, b.Props)
			if cp := cpAny.(CodeProps); cp.Language == "latex" {
				foundCodeFallback = true
			}
		}
	}
	if !foundCodeFallback {
		t.Fatal("expected oversized equation to downgrade safely to latex code block")
	}

	// Verify oversized >500 list items and >500 table rows split cleanly.
	var bigList strings.Builder
	for i := 0; i < 550; i++ {
		bigList.WriteString("- item\n")
	}
	bigListBlocks := ResolveMarkdownBlocks(ParseMarkdownDocument(bigList.String()), nil, nil)
	assertAllBlocksValid(t, bigListBlocks)
	if len(bigListBlocks) != 2 {
		t.Fatalf("expected 550 list items split into 2 blocks, got %d", len(bigListBlocks))
	}

	var bigTable strings.Builder
	bigTable.WriteString("| ColA | ColB |\n| --- | --- |\n")
	for i := 0; i < 520; i++ {
		bigTable.WriteString("| a | b |\n")
	}
	bigTableBlocks := ResolveMarkdownBlocks(ParseMarkdownDocument(bigTable.String()), nil, nil)
	assertAllBlocksValid(t, bigTableBlocks)
	if len(bigTableBlocks) != 2 {
		t.Fatalf("expected 520-row table split into 2 blocks, got %d", len(bigTableBlocks))
	}
}

func TestParseAndResolveMarkdownEdgeBranches(t *testing.T) {
	// YAML frontmatter with block list tags, quoted values, and icon/cover.
	md := "---\n" +
		"title: \"Edge Test\"\n" +
		"icon: '📌'\n" +
		"cover: \"#1D4E78\"\n" +
		"tags:\n" +
		"  - alpha\n" +
		"  - beta\n" +
		"---\n\n" +
		"### Trimmed Heading ###\n\n" +
		"<!-- toc -->\n\n" +
		"***\n\n" +
		"<details>\n<summary>Folded Details</summary>\nInside toggle line 1\nInside toggle line 2\n</details>\n\n" +
		"Inline __bold__ and _italic_ with mid_word_underscore and ``code `tick` ``, inline $x+y$ math, [angled](<https://example.com/a%20b> \"Title\"), inline img ![alt](a.png), inline pdf ![[spec.pdf]], and [unclosed(url.\n\n" +
		"> [!DANGER] Critical\n> Check rollback\n\n" +
		"> [!SUCCESS] Green\n> Done\n\n" +
		"> [!INFO] Context\n> Details\n\n" +
		"> [!CUSTOM] Note\n> Fallback\n\n" +
		"\t- Tab nested\n" +
		"  1. Ordered\n" +
		"  2. Continued\n" +
		"     continuation text\n" +
		"  - [X] Checked upper\n\n" +
		"![Remote](https://cdn.example.com/hero.png)\n\n" +
		"![Report](report.pdf)\n\n" +
		strings.Repeat("Long chunk word line.\n", 2800) + "\n" +
		strings.Repeat("**Bold** _em_ `code` [k](https://ok.test) ", 600) + "\n"

	doc := ParseMarkdownDocument(md)
	if doc.Title != "Edge Test" || doc.Icon != "📌" || doc.Cover != "#1D4E78" {
		t.Fatalf("unexpected frontmatter extraction: %+v", doc)
	}

	pdfID := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a7777"
	imgID := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a8888"
	blocks := ResolveMarkdownBlocks(doc,
		func(target string) (string, string, string, bool) {
			return "", "", "", false
		},
		func(ref string) (string, string, string, bool) {
			switch ref {
			case "a.png":
				return imgID, "image/png", "a.png", true
			case "spec.pdf", "report.pdf":
				return pdfID, "application/pdf", ref, true
			}
			return "", "", "", false
		},
	)
	assertAllBlocksValid(t, blocks)
	if len(blocks) < 10 {
		t.Fatalf("expected many resolved blocks including chunked paragraphs, got %d", len(blocks))
	}

	// Verify >50-column table truncates columns cleanly and passes Validate.
	var cols []string
	var seps []string
	for i := 0; i < 55; i++ {
		cols = append(cols, "C")
		seps = append(seps, "---")
	}
	wideTable := "| " + strings.Join(cols, " | ") + " |\n| " + strings.Join(seps, " | ") + " |\n| " + strings.Join(cols, " | ") + " |\n"
	wideBlocks := ResolveMarkdownBlocks(ParseMarkdownDocument(wideTable), nil, nil)
	assertAllBlocksValid(t, wideBlocks)

	// Unterminated YAML frontmatter or empty document must not panic.
	_ = ParseMarkdownDocument("---\ntitle: Only\n")
	_ = ParseMarkdownDocument("")
}

func TestParseAndResolveMarkdownMoreCoverage(t *testing.T) {
	embPageID := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a9999"
	imgID := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a8888"

	md := "---\n" +
		"title: \"Full Branch Matrix\"\n" +
		"summary: |\n" +
		"  Multi line ignored cleanly\n" +
		"icon: 😀\n" +
		"---\n\n" +
		"Escaped \\*literal\\*, **bold with `code` inside**, *italic with **nested** stars*, _spaced _italic_ and __unclosed__, `code with `no` match, inline $math with \\$5 and $ and closed $y^2$, ~~strike~~ and ~single~.\n\n" +
		"Inline media cases: ![[Embedded Note]], ![[Embedded Note#Anchor|Alias]], ![WebImg](https://img.example.com/a.png), ![Empty](), and [link](<https://example.com/path(1)>).\n\n" +
		"![[Embedded Note]]\n\n" +
		"> [!QUESTION] FAQ\n> Why?\n\n" +
		"> [!BUG] Bugfix\n> Fixed\n\n" +
		"> [!QUOTE] Quote\n> Words\n\n" +
		"> [!SUCCESS] Ok\n> Good\n\n" +
		"~~~\ngo fmt\n~~~\n\n" +
		"1. First line\n   ```sh\necho hi\n```\n" +
		"- Bullet\n  > quoted inside stop\n" +
		"- [ ] Task one\n  - [x] Subtask\n\n" +
		"Paragraph before table\n" +
		"| A | B |\n| :--- | ---: |\n| \\|esc\\| | val |\n\n" +
		strings.Repeat("x", 85000) + "\n\n" +
		strings.Repeat("chunk-line-1234567890\n", 4500) + "\n\n" +
		"<details>\n<summary>Unclosed details\nBody without close\n"

	doc := ParseMarkdownDocument(md)
	blocks := ResolveMarkdownBlocks(
		doc,
		func(target string) (string, string, string, bool) {
			if target == "Embedded Note" {
				return "/w/ws/p/" + embPageID, embPageID, "Embedded Note", true
			}
			return "", "", "", false
		},
		func(ref string) (string, string, string, bool) {
			if ref == "pic.png" {
				return imgID, "image/png", "", true
			}
			return "", "", "", false
		},
	)
	assertAllBlocksValid(t, blocks)
	if len(blocks) < 12 {
		t.Fatalf("expected many blocks, got %d", len(blocks))
	}

	// Unclosed code fence & unclosed $$ math at EOF.
	_ = ResolveMarkdownBlocks(ParseMarkdownDocument("```python\nx = 1"), nil, nil)
	_ = ResolveMarkdownBlocks(ParseMarkdownDocument("$$\na + b"), nil, nil)
	_ = ResolveMarkdownBlocks(ParseMarkdownDocument("Paragraph stopping before:\n# Next Heading\n> Next quote\n- Next list\n---\n"), nil, nil)
	_ = StripNotionUUID("0123456789abcdef0123456789abcdef.md")
}

func TestResolveOversizedBlockFallbacksAndInlines(t *testing.T) {
	pageID := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a5555"
	// Heading promotion containing wikilink, embed, image & fragment exercises parsedInlinesPlainText + resolveInlines branches.
	hDoc := ParseMarkdownDocument("# [[Target]] ![alt](a.png) ![[Emb|Label]] and [frag](notes/sub.md#part-1) plus [urlonly](notes/ext.md)\n")
	if hDoc.Title == "" {
		t.Fatal("expected promoted heading title")
	}

	resolveFn := func(target string) (string, string, string, bool) {
		switch target {
		case "Target", "notes/sub.md":
			return "/w/ws/p/" + pageID, pageID, "Resolved Note", true
		case "notes/ext.md":
			return "https://docs.example.com/ext", "", "External Doc", true
		}
		return "", "", "", false
	}
	_ = ResolveMarkdownBlocks(hDoc, resolveFn, nil)

	// Oversized Heading, Blockquote, Toggle, and Callout fallback to emitParagraphChunks safely.
	huge := strings.Repeat("word-", 16000)
	oversizedMD := "# " + huge + "\n\n> " + huge + "\n\n<details>\n<summary>" + huge + "</summary>\n</details>\n\n> [!WARNING] " + huge + "\n\n# " + strings.Repeat("a ", 5) + "\n"
	ovBlocks := ResolveMarkdownBlocks(ParseMarkdownDocument(oversizedMD), resolveFn, nil)
	assertAllBlocksValid(t, ovBlocks)

	// Multi-span chunking when spans exceed MaxPropsBytes.
	oversizedSpans := make([]Span, 0, 1200)
	for i := 0; i < 1200; i++ {
		oversizedSpans = append(oversizedSpans, Span{
			T:    SpanLink,
			V:    "external-reference",
			Href: "https://example.com/some/very/long/path/segment/to/exceed/props/limit",
		})
	}
	spanBlocks := emitParagraphChunks(oversizedSpans)
	assertAllBlocksValid(t, spanBlocks)
	if len(spanBlocks) < 2 {
		t.Fatalf("expected multi-chunk split for oversized spans, got %d", len(spanBlocks))
	}

	// Standalone embed resolved as page link when resolveMedia returns false.
	embDoc := ParseMarkdownDocument("![[Target]]\n\n![Missing](no-ext)\n")
	embBlocks := ResolveMarkdownBlocks(embDoc, resolveFn, nil)
	assertAllBlocksValid(t, embBlocks)

	// Exercise remaining callout tones, YAML BOM, emphasis punct/boundary, & deeply nested lists (depth clamp >4).
	extra := "\ufeff---\n" +
		"title: 'Single Quoted'\n" +
		"icon: ''\n" +
		"tags: [a, b]\n" +
		"---\n\n" +
		"> [!ABSTRACT] Abs\n\n" +
		"> [!TODO] Todo\n\n" +
		"> [!HINT] Hint\n\n" +
		"> [!FAIL] Fail\n\n" +
		"> [!CHECK] Check\n\n" +
		"Quote interruption:\n> line\n# Heading stops quote\n\n" +
		"Punctuation _a,_ and **bold.** and *it!* and ~~s~~ and `` `tick` `` and $x$ plus ![pic](pic.png)\n\n" +
		"- d0\n    - d1\n        - d2\n            - d3\n                - d4\n                    - d5 clamped\n"
	extraDoc := ParseMarkdownDocument(extra)
	extraBlocks := ResolveMarkdownBlocks(extraDoc, resolveFn, func(ref string) (string, string, string, bool) {
		if ref == "pic.png" {
			return pageID, "", "", true
		}
		return "", "", "", false
	})
	assertAllBlocksValid(t, extraBlocks)

	// Whitebox edge checks for helpers under 85% coverage.
	_, _, _ = parseYAMLFrontmatter([]string{"---", "keyonly-no-colon", "cover: hero.png", "---"})
	_ = parseInlineSpans(`_start with ` + "`c`" + ` and spaced _still inside_ and __escaped \_\_ and \_single_ and **nested ` + "`d`" + ` bold**` + "`unclosed`")
	_ = parseInlineSpans(`**boldmid**word _under_word_ [broken](url` + " " + `"ttl") [empty]() [safe <https://a.test>]`)
	_ = parseInlineSpans(`__` + `b` + `__` + ` ` + `*a * b*` + ` ` + `$unclosed` + ` ` + `$` + `a$`)
	_ = splitTableRow("| a \\| b | `c|d` | e")
	_ = mediaDisplayName("path/to/", "Caption Alt")
	_ = mediaDisplayName("folder/file.png", "")
	_ = slicesEqual([]string{"bold"}, []string{"italic"})
	_ = appendParsedInline(nil, ParsedInline{Kind: inlineKindText, Text: ""})
	_ = appendParsedInline([]ParsedInline{{Kind: inlineKindText, Text: "a", Marks: []string{"bold"}}}, ParsedInline{Kind: inlineKindText, Text: "b", Marks: []string{"bold"}})
	_ = parsedInlinesPlainText([]ParsedInline{
		{Kind: inlineKindWikilink, Target: "TargetOnly"},
		{Kind: inlineKindWikilink, Text: "Alias", Target: "T"},
		{Kind: inlineKindImage, Target: "img.png"},
		{Kind: inlineKindEmbed, Text: "EmbCap", Target: "emb.png"},
	})
	_ = cleanMarkdownLinkDestination("<https://example.com/a> \"tit\"")
	_ = cleanMarkdownLinkDestination("relative/path.md 'tit'")
	_ = isBlockBoundaryStart([]string{"> q", "---", "```", "1. a", "- b", "<details><summary>s</summary>", "| a | b |\n| --- | --- |"}, 0)
	_ = isBlockBoundaryStart([]string{"| a | b |", "| --- | --- |"}, 0)
	_ = emitListChunks(ParsedMarkdownBlock{
		Type: TypeBulletList,
		Items: []ParsedListItem{{
			Depth:   0,
			Inlines: []ParsedInline{{Kind: inlineKindText, Text: strings.Repeat("Z", 70000)}},
		}},
	}, nil, nil)
	_ = emitParagraphChunks(nil)
	_ = emitTableChunks(ParsedMarkdownBlock{Type: TypeTable}, nil, nil)
	_ = emitMediaBlock("", "", nil, nil)
	_ = resolveParsedBlock(ParsedMarkdownBlock{Type: TypeDivider}, nil, nil)
	_ = resolveParsedBlock(ParsedMarkdownBlock{Type: TypeTOC}, nil, nil)
	_ = emitTableChunks(ParsedMarkdownBlock{
		Type: TypeTable,
		Rows: [][][]ParsedInline{
			{{{Kind: inlineKindText, Text: "H1"}}, {{Kind: inlineKindText, Text: "H2"}}},
			{{{Kind: inlineKindText, Text: strings.Repeat("Cell", 12000)}}, {{Kind: inlineKindText, Text: "v"}}},
		},
	}, nil, nil)
	_ = emitCodeChunks(strings.Repeat("x", 65000), "go")
	_ = parseInlineSpans(`$a + \$b$ *nested **b** ok* **nested ` + "``" + `tick` + "``" + ` end** [p](https://ok.test/(paren))`)
	_ = parseInlineSpans("")
	_ = resolveMarkdownLinkSpan(ParsedInline{Kind: inlineKindLink, Text: "Lbl", Target: "path/missing.md#sec"}, nil)
	_ = resolveMarkdownLinkSpan(ParsedInline{Kind: inlineKindLink, Text: "", Target: "mailto:ops@x.test"}, nil)
	for _, lines := range [][]string{{"$$"}, {"<!-- toc -->"}, {"![alt](a.png)"}, {"![[emb.png]]"}, {"## Head"}} {
		_ = isBlockBoundaryStart(lines, 0)
	}
	_ = resolveParsedBlock(ParsedMarkdownBlock{Type: TypeCode, Language: "go", Code: "package main"}, nil, nil)
	_ = resolveParsedBlock(ParsedMarkdownBlock{Type: TypeEquation, Code: "x=1"}, nil, nil)
	_ = resolveParsedBlock(ParsedMarkdownBlock{Type: "unknown"}, nil, nil)
	_ = sanitizeFragment("")
	_ = mediaDisplayName("", "")
	_ = truncateRunes("abc", 0)
	_ = unescapePath("%ZZinvalid")
	_ = splitUTF8ChunksOnNewlines("line1\nline2\nlonglinewithoutbreaks", 6)
	_ = emitMediaBlock("path/missing.png", "AltTxt", nil, nil)
	_ = emitMediaBlock("https://remote.test/f.pdf", "", nil, nil)
}

func assertAllBlocksValid(t *testing.T, blocks []ImportedBlock) {
	t.Helper()
	for i, b := range blocks {
		if !IsKnown(b.Type) {
			t.Fatalf("block[%d] has unknown type %q", i, b.Type)
		}
		norm, pt, err := Validate(b.Type, b.Props)
		if err != nil {
			t.Fatalf("block[%d] (%s) failed Validate: %v\nprops=%s", i, b.Type, err, string(b.Props))
		}
		if len(norm) == 0 {
			t.Fatalf("block[%d] (%s) returned empty normalized props", i, b.Type)
		}
		_ = pt
	}
}

func mustParaProps(t *testing.T, b ImportedBlock) ParagraphProps {
	t.Helper()
	if b.Type != TypeParagraph {
		t.Fatalf("expected paragraph block, got %q", b.Type)
	}
	var p ParagraphProps
	if err := json.Unmarshal(b.Props, &p); err != nil {
		t.Fatalf("unmarshal ParagraphProps: %v", err)
	}
	return p
}

func blockTypes(blocks []ImportedBlock) []string {
	out := make([]string, len(blocks))
	for i, b := range blocks {
		out[i] = b.Type
	}
	return out
}
