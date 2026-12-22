package block

import (
	"strings"
	"testing"
)

func TestRenderMathHTMLExhaustiveBranches(t *testing.T) {
	cases := []struct {
		name     string
		expr     string
		display  bool
		contains []string
		excludes []string
	}{
		{
			name:     "empty",
			expr:     "   ",
			display:  false,
			contains: []string{"m-expr"},
		},
		{
			name:     "display_mode_fraction_sqrt_scripts_minus",
			expr:     `\frac{a - b}{\sqrt{x^2 + y_i}} + \alpha \cdot \sum`,
			display:  true,
			contains: []string{"m-expr m-display", "m-frac", "m-num", "m-den", "m-sqrt", "−", "m-sup", "m-sub", "α", "·", "∑"},
		},
		{
			name:     "delimiters_and_commands",
			expr:     `\left( \frac{1}{2} \right] \left\| \left\{ \left\lfloor \left\alpha \left\unknown \left. x \right| \left< y \right> \left\`,
			display:  false,
			contains: []string{"(", "]", "‖", "{", "⌊", "α", `\unknown`, "|", "&lt;", "&gt;", `\`},
		},
		{
			name:     "text_mathrm_mathbf_spaces_escapes",
			expr:     `\text{a \{b\} c \\ d} + \text z + \mathrm{sin} + \mathbf{V} \quad \qquad \, \; \  \\ \{ \} \% \$ \_ \& \# \| \? \`,
			display:  false,
			contains: []string{"a {b} c \\ d", "<span class=\"m-text\">z</span>", "sin", `<b class="m-text">`, "‖", `\?`},
		},
		{
			name:     "unknown_command_and_unmatched_close_brace",
			expr:     `\foobar{x} + a}`,
			display:  false,
			contains: []string{`\foobar`, "a}"},
		},
		{
			name:     "xss_never_raw_tags_or_attrs",
			expr:     `<script>alert(1)</script> + \text{<img src=x onerror=alert(1)>} + \left<<img/>`,
			display:  false,
			contains: []string{"&lt;script&gt;", "&lt;img src=x onerror=alert(1)&gt;", "&lt;img/&gt;"},
			excludes: []string{"<script", "<img"},
		},
		{
			name:     "depth_cap_raw_brace_and_escaped_fallback",
			expr:     strings.Repeat("{", 18) + `\unknown` + strings.Repeat("}", 18) + ` + \frac` + strings.Repeat(`{x`, 16) + strings.Repeat(`}`, 16) + `{y} + ` + strings.Repeat("^", 18) + `\abc` + ` + ` + strings.Repeat("_", 18) + `q + ` + strings.Repeat("{", 17) + `\frac{a}{b} \sqrt{c}` + strings.Repeat("}", 17),
			display:  false,
			contains: []string{"m-expr", "m-sup", "m-sub"},
			excludes: []string{"<script"},
		},
		{
			name:     "invalid_utf8_and_trailing_space_arg",
			expr:     "\xff + \\text\xff + \\text   ",
			display:  false,
			contains: []string{"m-expr"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := string(RenderMathHTML(tc.expr, tc.display))
			for _, want := range tc.contains {
				if !strings.Contains(out, want) {
					t.Fatalf("expected output %q to contain %q", out, want)
				}
			}
			for _, bad := range tc.excludes {
				if strings.Contains(out, bad) {
					t.Fatalf("expected output %q NOT to contain %q", out, bad)
				}
			}
			if strings.Contains(out, "style=") {
				t.Fatalf("unexpected inline style= in %q", out)
			}
		})
	}
}
