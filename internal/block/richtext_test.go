package block

import (
	"html/template"
	"net/url"
	"slices"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestCanonicalizeSpansAndMerge(t *testing.T) {
	uid := ids.New()
	pageID := ids.New()

	in := []Span{
		{T: SpanText, V: ""},
		{T: SpanText, V: "Hello ", M: []string{"i", "b", "i"}},
		{T: SpanText, V: "world", M: []string{"b", "i"}},
		{T: SpanCode, V: ""},
		{T: SpanCode, V: "order_key"},
		{T: SpanMention, V: "@Maya", ID: strings.ToUpper(uid)},
		{T: SpanLink, V: "Spec", Href: "/w/acme/p/" + pageID + "?view=doc", M: []string{"u", "b"}},
	}

	got, err := CanonicalizeSpans(in)
	if err != nil {
		t.Fatalf("CanonicalizeSpans failed: %v", err)
	}
	if len(got) != 4 {
		t.Fatalf("expected 4 canonical spans, got %d: %+v", len(got), got)
	}
	if got[0].V != "Hello world" || len(got[0].M) != 2 || got[0].M[0] != "b" || got[0].M[1] != "i" {
		t.Errorf("unexpected merged text span: %+v", got[0])
	}
	if got[2].ID != uid {
		t.Errorf("expected lowercased mention ID %q, got %q", uid, got[2].ID)
	}
	if got[3].M[0] != "b" || got[3].M[1] != "u" {
		t.Errorf("expected sorted link marks [b u], got %+v", got[3].M)
	}

	pt := PlainText(got)
	if pt != "Hello worldorder_key @Maya Spec" {
		t.Errorf("unexpected PlainText: %q", pt)
	}

	// Space between adjacent entity spans
	ptEntities := PlainText([]Span{
		{T: SpanCode, V: "a"},
		{T: SpanMention, V: "@Maya", ID: uid},
		{T: SpanLink, V: "Spec", Href: "https://example.com"},
	})
	if ptEntities != "a @Maya Spec" {
		t.Errorf("PlainText entity spacing = %q, want %q", ptEntities, "a @Maya Spec")
	}

	links := ExtractPageLinks(got)
	if len(links) != 1 || links[0] != pageID {
		t.Errorf("ExtractPageLinks = %v, want [%s]", links, pageID)
	}
	mentions := ExtractMentions(got)
	if len(mentions) != 1 || mentions[0] != uid {
		t.Errorf("ExtractMentions = %v, want [%s]", mentions, uid)
	}
}

func TestCanonicalizeSpansRejections(t *testing.T) {
	uid := ids.New()
	badCases := []struct {
		name  string
		spans []Span
	}{
		{"too_many_spans", make([]Span, MaxSpans+1)},
		{"invalid_utf8", []Span{{T: SpanText, V: string([]byte{0xff, 0xfe})}}},
		{"control_char", []Span{{T: SpanText, V: "a\x00b"}}},
		{"carriage_return", []Span{{T: SpanText, V: "a\rb"}}},
		{"unknown_type", []Span{{T: "script", V: "alert(1)"}}},
		{"unknown_mark", []Span{{T: SpanText, V: "hi", M: []string{"blink"}}}},
		{"text_with_href", []Span{{T: SpanText, V: "hi", Href: "https://example.com"}}},
		{"code_with_mark", []Span{{T: SpanCode, V: "x", M: []string{"b"}}}},
		{"mention_bad_id", []Span{{T: SpanMention, V: "@bad", ID: "not-a-uuid"}}},
		{"mention_long_label", []Span{{T: SpanMention, V: strings.Repeat("a", 81), ID: uid}}},
		{"mention_empty_label", []Span{{T: SpanMention, V: "", ID: uid}}},
		{"link_empty_label", []Span{{T: SpanLink, V: "", Href: "https://example.com"}}},
		{"link_javascript", []Span{{T: SpanLink, V: "x", Href: "javascript:alert(1)"}}},
		{"link_data", []Span{{T: SpanLink, V: "x", Href: "data:text/html,<script>"}}},
		{"link_http", []Span{{T: SpanLink, V: "x", Href: "http://example.com"}}},
		{"link_creds", []Span{{T: SpanLink, V: "x", Href: "https://user:pass@example.com"}}},
		{"link_too_long", []Span{{T: SpanLink, V: "x", Href: "https://example.com/" + strings.Repeat("a", 2040)}}},
		{"exceeds_100kb", []Span{{T: SpanText, V: strings.Repeat("x", MaxSerializedBytes)}}},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CanonicalizeSpans(tc.spans); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// Valid \n and \t must be allowed
	if _, err := CanonicalizeSpans([]Span{{T: SpanText, V: "line1\n\tline2"}}); err != nil {
		t.Fatalf("expected \\n and \\t to be allowed: %v", err)
	}
}

func TestValidateLinkHref(t *testing.T) {
	valid := []string{
		"https://example.com/path?a=1#frag",
		"mailto:maya@example.com",
		"/w/acme-metis/p/0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44",
	}
	for _, u := range valid {
		if err := ValidateLinkHref(u); err != nil {
			t.Errorf("ValidateLinkHref(%q) unexpected error: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"http://example.com",
		"javascript:alert(1)",
		"data:text/html;base64,PHNjcmlwdD4=",
		"https://alice:secret@example.com",
		"https://alice@example.com",
		"https://@example.com",
		"https://",
		"//evil.com/w/foo",
		"/w/ws/p/123\\bad",
		"https://example.com/\x00",
		"https://example.com/ space",
		"https://example.com/%zz",
		"mailto:notanemail",
		"mailto://host/a@b",
		"https://example.com/" + strings.Repeat("a", 2048),
	}
	for _, u := range invalid {
		if err := ValidateLinkHref(u); err == nil {
			t.Errorf("ValidateLinkHref(%q) expected error", u)
		}
	}
}

func TestRenderSpansHTML(t *testing.T) {
	uid := "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44"
	spans := []Span{
		{T: SpanText, V: ""},
		{T: SpanText, V: "<script>alert(1)</script>", M: []string{"b", "i", "s", "u"}},
		{T: SpanText, V: "plain", M: []string{"badmark"}},
		{T: SpanCode, V: ""},
		{T: SpanCode, V: "a < b & c"},
		{T: SpanMention, V: `@Maya "Admin"`, ID: uid},
		{T: SpanMention, V: "@Invalid", ID: "bad"},
		{T: SpanLink, V: ""},
		{T: SpanLink, V: "Click & Go", Href: "https://example.com?a=1&b=2", M: []string{"b"}},
		{T: SpanLink, V: "Unsafe", Href: "javascript:alert(1)"},
	}

	got := RenderSpansHTML(spans)
	want := template.HTML(
		`<b><i><s><u>&lt;script&gt;alert(1)&lt;/script&gt;</u></s></i></b>` +
			`plain` +
			`<code>a &lt; b &amp; c</code>` +
			`<span data-mention data-user-id="0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44" contenteditable="false">@Maya &#34;Admin&#34;</span>` +
			`@Invalid` +
			`<a href="https://example.com?a=1&amp;b=2" rel="noopener noreferrer nofollow ugc"><b>Click &amp; Go</b></a>` +
			`Unsafe`,
	)
	if got != want {
		t.Errorf("RenderSpansHTML mismatch:\n got: %s\nwant: %s", got, want)
	}
	if RenderSpansHTML(nil) != "" {
		t.Error("expected empty RenderSpansHTML for nil spans")
	}
	if PlainText(nil) != "" {
		t.Error("expected empty PlainText for nil spans")
	}
	if pt := PlainText([]Span{{T: SpanText, V: ""}, {T: SpanText, V: "hi"}}); pt != "hi" {
		t.Errorf("PlainText = %q, want hi", pt)
	}
	if links := ExtractPageLinks([]Span{{T: SpanLink, V: "bad", Href: "/w/ws/p/not-uuid"}, {T: SpanLink, V: "short", Href: "/w/ws"}}); len(links) != 0 {
		t.Errorf("expected no page links, got %v", links)
	}
}

func TestSpanMathMentionsColorsAndZeroInlineStyle(t *testing.T) {
	uid := ids.New()
	pageID := ids.New()

	if !IsValidColorToken("") || !IsValidColorToken("muted") || !IsValidColorToken("pink") || IsValidColorToken("neon") || IsValidColorToken("red;color:blue") {
		t.Fatal("IsValidColorToken returned unexpected result")
	}

	in := []Span{
		{T: SpanText, V: "Red ", Color: "red"},
		{T: SpanText, V: "text", Color: "red"},
		{T: SpanText, V: " blue", Color: "blue", BG: "yellow"},
		{T: SpanText, V: " plain"},
		{T: SpanMath, V: `\frac{a+b}{c} \leq \infty`},
		{T: SpanMention, V: "@Maya", ID: strings.ToUpper(uid), Kind: "user"},
		{T: SpanMention, V: "Spec", ID: strings.ToUpper(pageID), Kind: "page", Href: "/w/acme/p/" + pageID},
		{T: SpanMention, V: "Plan", ID: pageID, Kind: "page"},
		{T: SpanMention, V: "2026-12-22", Kind: "date"},
		{T: SpanLink, V: "Go", Href: "https://example.com", Color: "green", BG: "muted", M: []string{"b"}},
	}

	got, err := CanonicalizeSpans(in)
	if err != nil {
		t.Fatalf("CanonicalizeSpans failed: %v", err)
	}
	if len(got) != 9 {
		t.Fatalf("expected 9 canonical spans (only matching-color text merged), got %d: %+v", len(got), got)
	}
	if got[0].V != "Red text" || got[0].Color != "red" || got[0].BG != "" {
		t.Errorf("unexpected merged colored text: %+v", got[0])
	}
	if got[1].Color != "blue" || got[1].BG != "yellow" {
		t.Errorf("expected blue/yellow span kept separate: %+v", got[1])
	}
	if got[4].Kind != "" || got[4].ID != uid {
		t.Errorf("expected user mention Kind canonicalized to empty, got %+v", got[4])
	}
	if got[5].Kind != "page" || got[5].ID != pageID {
		t.Errorf("expected page mention lowercased, got %+v", got[5])
	}

	mentions := ExtractMentions(got)
	if len(mentions) != 1 || mentions[0] != uid {
		t.Errorf("ExtractMentions = %v, want [%s] (must exclude page/date mentions)", mentions, uid)
	}
	pageLinks := ExtractPageLinks(got)
	if len(pageLinks) != 1 || pageLinks[0] != pageID {
		t.Errorf("ExtractPageLinks = %v, want [%s]", pageLinks, pageID)
	}

	pt := PlainText(got)
	if !strings.Contains(pt, `$\frac{a+b}{c} \leq \infty$`) {
		t.Errorf("PlainText missing math expression: %q", pt)
	}

	rendered := string(RenderSpansHTML(got))
	if strings.Contains(strings.ToLower(rendered), "style=") {
		t.Fatalf("RenderSpansHTML emitted forbidden style=: %s", rendered)
	}
	for _, wantSub := range []string{
		`<span class="txt-red">Red text</span>`,
		`<span class="txt-blue bg-yellow"> blue</span>`,
		`<span class="math-inline" data-math="\frac{a+b}{c} \leq \infty" contenteditable="false"><span class="m-expr"><span class="m-frac"><span class="m-num">a+b</span><span class="m-den">c</span></span>`,
		`<span data-mention data-user-id="` + uid + `" contenteditable="false">@Maya</span>`,
		`<a class="mention-chip mention-page" data-mention="page" data-page-id="` + pageID + `" href="/w/acme/p/` + pageID + `" contenteditable="false">Spec</a>`,
		`<span class="mention-chip mention-page" data-mention="page" data-page-id="` + pageID + `" contenteditable="false">Plan</span>`,
		`<span class="mention-chip mention-date" data-mention="date" data-date="2026-12-22" contenteditable="false">2026-12-22</span>`,
		`<a href="https://example.com" rel="noopener noreferrer nofollow ugc"><span class="txt-green bg-muted"><b>Go</b></span></a>`,
	} {
		if !strings.Contains(rendered, wantSub) {
			t.Errorf("RenderSpansHTML missing %q in:\n%s", wantSub, rendered)
		}
	}

	badSpans := []struct {
		name string
		span Span
	}{
		{"text_bad_color", Span{T: SpanText, V: "hi", Color: "neon"}},
		{"text_bad_bg", Span{T: SpanText, V: "hi", BG: "url(x)"}},
		{"text_with_kind", Span{T: SpanText, V: "hi", Kind: "page"}},
		{"code_with_color", Span{T: SpanCode, V: "x", Color: "red"}},
		{"math_empty", Span{T: SpanMath, V: ""}},
		{"math_too_long", Span{T: SpanMath, V: strings.Repeat("x", MaxMathInlineLen+1)}},
		{"math_with_mark", Span{T: SpanMath, V: "x", M: []string{"b"}}},
		{"math_with_color", Span{T: SpanMath, V: "x", Color: "red"}},
		{"math_with_href", Span{T: SpanMath, V: "x", Href: "https://example.com"}},
		{"math_with_id", Span{T: SpanMath, V: "x", ID: uid}},
		{"math_with_kind", Span{T: SpanMath, V: "x", Kind: "display"}},
		{"mention_user_with_href", Span{T: SpanMention, V: "@u", ID: uid, Kind: "user", Href: "https://example.com"}},
		{"mention_page_bad_id", Span{T: SpanMention, V: "p", ID: "bad", Kind: "page"}},
		{"mention_page_empty_label", Span{T: SpanMention, V: "", ID: pageID, Kind: "page"}},
		{"mention_page_long_label", Span{T: SpanMention, V: strings.Repeat("p", MaxMentionLabelLen+1), ID: pageID, Kind: "page"}},
		{"mention_page_bad_href", Span{T: SpanMention, V: "p", ID: pageID, Kind: "page", Href: "javascript:alert(1)"}},
		{"mention_date_with_id", Span{T: SpanMention, V: "2026-12-22", Kind: "date", ID: uid}},
		{"mention_date_with_href", Span{T: SpanMention, V: "2026-12-22", Kind: "date", Href: "https://example.com"}},
		{"mention_date_empty", Span{T: SpanMention, V: "", Kind: "date"}},
		{"mention_date_too_long", Span{T: SpanMention, V: strings.Repeat("2", MaxMentionDateLen+1), Kind: "date"}},
		{"mention_unknown_kind", Span{T: SpanMention, V: "x", ID: uid, Kind: "group"}},
		{"link_bad_color", Span{T: SpanLink, V: "a", Href: "https://example.com", Color: "chartreuse"}},
		{"link_with_kind", Span{T: SpanLink, V: "a", Href: "https://example.com", Kind: "page"}},
	}
	for _, tc := range badSpans {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CanonicalizeSpans([]Span{tc.span}); err == nil {
				t.Fatalf("expected error for %s: %+v", tc.name, tc.span)
			}
		})
	}
}

func TestRenderMathHTMLSafetyAndSyntax(t *testing.T) {
	expr := `\frac{\alpha + \beta}{\sqrt{x^{2} + y_{i}}} \sum_{k=1}^{\infty} \int \prod \lim \pm \times \div \leq \geq \neq \approx \rightarrow \Rightarrow \leftrightarrow \in \notin \subset \subseteq \cup \cap \forall \exists \cdot \ldots \dots \text{<script>alert(1)</script>} \mathbf{v} \mathrm{d} \left( \Omega \right) \unknown{<img onerror=x>}`
	got := RenderMathHTML(expr, true)
	if strings.Contains(strings.ToLower(got), "style=") {
		t.Fatalf("RenderMathHTML emitted style=: %s", got)
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "<img ") {
		t.Fatalf("RenderMathHTML emitted unescaped HTML: %s", got)
	}
	for _, want := range []string{
		`<span class="m-expr m-display">`,
		`<span class="m-frac"><span class="m-num">`,
		`<span class="m-den">`,
		`<span class="m-sqrt"><span class="m-sym">√</span><span class="m-rad">`,
		`<sup class="m-sup">2</sup>`,
		`<sub class="m-sub">i</sub>`,
		`<span class="m-op">∑</span>`,
		`<span class="m-op">∫</span>`,
		`<span class="m-op">∏</span>`,
		`<span class="m-op">lim</span>`,
		`α`, `β`, `Ω`, `∞`, `≤`, `≥`, `≠`, `≈`, `→`, `⇒`, `↔`, `∈`, `∉`, `⊂`, `⊆`, `∪`, `∩`, `∀`, `∃`, `·`, `…`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`,
		`<b class="m-text">v</b>`,
		`<span class="m-text">\unknown</span>`,
		`&lt;imgonerror=x&gt;`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderMathHTML missing %q in:\n%s", want, got)
		}
	}

	// Deep nesting beyond maxMathDepth (16) must terminate safely without panic or style=.
	deep := strings.Repeat(`\frac{`, 40) + "x" + strings.Repeat(`}{y}`, 40)
	deepOut := RenderMathHTML(deep, false)
	if strings.Contains(strings.ToLower(deepOut), "style=") || !strings.HasPrefix(deepOut, `<span class="m-expr">`) {
		t.Fatalf("unexpected deep RenderMathHTML output: %s", deepOut)
	}
}

func FuzzSpans(f *testing.F) {
	f.Add("hello world", "b", "https://example.com", "red", "yellow", "page")
	f.Add("<b>xss</b>\n\t", "i", "/w/acme/p/0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44", "", "muted", "date")
	f.Add(string([]byte{0xff, 0x00}), "bad", "javascript:alert(1)", "neon", "", "user")

	uid := ids.New()
	pageID := ids.New()
	f.Fuzz(func(t *testing.T, v string, mark string, href string, color string, bg string, kind string) {
		in := []Span{
			{T: SpanText, V: v, M: []string{mark}, Color: color, BG: bg},
			{T: SpanText, V: v, M: []string{mark}, Color: color, BG: bg},
			{T: SpanCode, V: v},
			{T: SpanMath, V: v},
			{T: SpanMention, V: v, ID: uid, Kind: kind, Href: href},
			{T: SpanMention, V: v, ID: pageID, Kind: "page", Href: href},
			{T: SpanLink, V: v, Href: href, Color: color, BG: bg},
		}
		// RenderSpansHTML must never panic or emit inline style= on arbitrary input.
		rendered := string(RenderSpansHTML(in))
		if strings.Contains(strings.ToLower(rendered), "javascript:") {
			t.Fatalf("RenderSpansHTML emitted javascript: URL: %s", rendered)
		}
		if strings.Contains(strings.ToLower(rendered), "style=") {
			t.Fatalf("RenderSpansHTML emitted inline style=: %s", rendered)
		}

		canon, err := CanonicalizeSpans(in)
		if err != nil {
			return
		}
		// Canonicalization must be idempotent.
		canon2, err := CanonicalizeSpans(canon)
		if err != nil {
			t.Fatalf("second CanonicalizeSpans failed: %v", err)
		}
		if len(canon) != len(canon2) {
			t.Fatalf("not idempotent: len %d vs %d", len(canon), len(canon2))
		}
		for i := range canon {
			if canon[i].T != canon2[i].T ||
				canon[i].V != canon2[i].V ||
				!slices.Equal(canon[i].M, canon2[i].M) ||
				canon[i].ID != canon2[i].ID ||
				canon[i].Href != canon2[i].Href ||
				canon[i].Color != canon2[i].Color ||
				canon[i].BG != canon2[i].BG ||
				canon[i].Kind != canon2[i].Kind {
				t.Fatalf("not idempotent at %d: %+v vs %+v", i, canon[i], canon2[i])
			}
		}
	})
}

func FuzzURL(f *testing.F) {
	f.Add("https://example.com/a")
	f.Add("http://example.com")
	f.Add("javascript:alert(1)")
	f.Add("https://user:pass@example.com")
	f.Add("mailto:user@example.com")
	f.Add("/w/acme/p/0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44")
	f.Add("https://0#@")
	f.Add("https://example.com?email=a@b.com")
	f.Add("https://example.com#section@1")
	f.Add("https://user@example.com#@")

	f.Fuzz(func(t *testing.T, href string) {
		err := ValidateLinkHref(href)
		if err != nil {
			return
		}
		lower := strings.ToLower(href)
		if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "http:") {
			t.Fatalf("accepted forbidden scheme: %q", href)
		}
		if strings.HasPrefix(lower, "https://") {
			authority := lower[8:]
			if idx := strings.IndexAny(authority, "/?#"); idx >= 0 {
				authority = authority[:idx]
			}
			if strings.Contains(authority, "@") {
				t.Fatalf("accepted credential-bearing URL: %q", href)
			}
		}
		if u, perr := url.Parse(href); perr != nil || u.User != nil {
			t.Fatalf("accepted unparseable or credential-bearing URL %q: user=%v err=%v", href, u != nil && u.User != nil, perr)
		}
		if len(href) > MaxLinkHrefLen {
			t.Fatalf("accepted href > %d bytes", MaxLinkHrefLen)
		}
	})
}
