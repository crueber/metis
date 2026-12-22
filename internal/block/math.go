package block

import (
	"html"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxMathDepth = 16

var mathOperators = map[string]string{
	"sum":  "∑",
	"int":  "∫",
	"prod": "∏",
	"lim":  "lim",
}

var mathSymbols = map[string]string{
	// Lowercase Greek
	"alpha":      "α",
	"beta":       "β",
	"gamma":      "γ",
	"delta":      "δ",
	"epsilon":    "ε",
	"varepsilon": "ε",
	"zeta":       "ζ",
	"eta":        "η",
	"theta":      "θ",
	"vartheta":   "ϑ",
	"iota":       "ι",
	"kappa":      "κ",
	"lambda":     "λ",
	"mu":         "μ",
	"nu":         "ν",
	"xi":         "ξ",
	"omicron":    "ο",
	"pi":         "π",
	"varpi":      "ϖ",
	"rho":        "ρ",
	"varrho":     "ϱ",
	"sigma":      "σ",
	"varsigma":   "ς",
	"tau":        "τ",
	"upsilon":    "υ",
	"phi":        "φ",
	"varphi":     "ϕ",
	"chi":        "χ",
	"psi":        "ψ",
	"omega":      "ω",

	// Uppercase Greek
	"Alpha":   "Α",
	"Beta":    "Β",
	"Gamma":   "Γ",
	"Delta":   "Δ",
	"Epsilon": "Ε",
	"Zeta":    "Ζ",
	"Eta":     "Η",
	"Theta":   "Θ",
	"Iota":    "Ι",
	"Kappa":   "Κ",
	"Lambda":  "Λ",
	"Mu":      "Μ",
	"Nu":      "Ν",
	"Xi":      "Ξ",
	"Omicron": "Ο",
	"Pi":      "Π",
	"Rho":     "Ρ",
	"Sigma":   "Σ",
	"Tau":     "Τ",
	"Upsilon": "Υ",
	"Phi":     "Φ",
	"Chi":     "Χ",
	"Psi":     "Ψ",
	"Omega":   "Ω",

	// Operators, relations, arrows, sets, logic
	"pm":             "±",
	"mp":             "∓",
	"times":          "×",
	"div":            "÷",
	"cdot":           "·",
	"oplus":          "⊕",
	"otimes":         "⊗",
	"leq":            "≤",
	"le":             "≤",
	"geq":            "≥",
	"ge":             "≥",
	"neq":            "≠",
	"ne":             "≠",
	"approx":         "≈",
	"equiv":          "≡",
	"sim":            "∼",
	"propto":         "∝",
	"infty":          "∞",
	"partial":        "∂",
	"nabla":          "∇",
	"rightarrow":     "→",
	"to":             "→",
	"leftarrow":      "←",
	"Rightarrow":     "⇒",
	"Leftarrow":      "⇐",
	"leftrightarrow": "↔",
	"Leftrightarrow": "⇔",
	"in":             "∈",
	"notin":          "∉",
	"subset":         "⊂",
	"subseteq":       "⊆",
	"supset":         "⊃",
	"supseteq":       "⊇",
	"cup":            "∪",
	"cap":            "∩",
	"emptyset":       "∅",
	"forall":         "∀",
	"exists":         "∃",
	"ldots":          "…",
	"dots":           "…",
	"cdots":          "⋯",
	"deg":            "°",
}

var mathDelimCommands = map[string]string{
	"langle": "⟨",
	"rangle": "⟩",
	"lfloor": "⌊",
	"rfloor": "⌋",
	"lceil":  "⌈",
	"rceil":  "⌉",
	"lbrace": "{",
	"rbrace": "}",
}

// RenderMathHTML renders a subset of LaTeX math syntax into semantic, XSS-safe HTML
// using only allowlisted structural elements, semantic CSS classes, and html.EscapeString.
// No inline style attributes or raw user HTML are ever emitted.
func RenderMathHTML(expr string, display bool) string {
	var sb strings.Builder
	if display {
		sb.WriteString(`<span class="m-expr m-display">`)
	} else {
		sb.WriteString(`<span class="m-expr">`)
	}
	p := mathParser{src: expr}
	p.parseSequence(&sb, 0, false)
	sb.WriteString(`</span>`)
	return sb.String()
}

type mathParser struct {
	src string
	pos int
}

func (p *mathParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *mathParser) peekByte() byte {
	return p.src[p.pos]
}

func (p *mathParser) skipSpaces() {
	for p.pos < len(p.src) {
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		if !unicode.IsSpace(r) {
			return
		}
		p.pos += size
	}
}

func (p *mathParser) parseSequence(sb *strings.Builder, depth int, stopAtBrace bool) {
	for !p.eof() {
		ch := p.peekByte()
		if stopAtBrace && ch == '}' {
			p.pos++
			return
		}
		if unicode.IsSpace(rune(ch)) && ch < utf8.RuneSelf {
			p.pos++
			continue
		}
		if ch == '^' || ch == '_' {
			p.parseScript(sb, ch, depth)
			continue
		}
		p.parseAtom(sb, depth)
	}
}

func (p *mathParser) parseScript(sb *strings.Builder, kind byte, depth int) {
	p.pos++ // consume '^' or '_'
	if kind == '^' {
		sb.WriteString(`<sup class="m-sup">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</sup>`)
		return
	}
	sb.WriteString(`<sub class="m-sub">`)
	p.parseArg(sb, depth+1)
	sb.WriteString(`</sub>`)
}

func (p *mathParser) parseArg(sb *strings.Builder, depth int) {
	p.skipSpaces()
	if p.eof() {
		return
	}
	if depth > maxMathDepth {
		if p.peekByte() == '{' {
			raw := p.readRawBraceGroup()
			sb.WriteString(html.EscapeString(raw))
			return
		}
		p.emitEscapedNextUnit(sb)
		return
	}
	if p.peekByte() == '{' {
		p.pos++
		p.parseSequence(sb, depth, true)
		return
	}
	p.parseAtom(sb, depth)
}

func (p *mathParser) parseAtom(sb *strings.Builder, depth int) {
	if p.eof() {
		return
	}
	ch := p.peekByte()
	switch ch {
	case '{':
		if depth >= maxMathDepth {
			sb.WriteString(html.EscapeString(p.readRawBraceGroup()))
			return
		}
		p.pos++
		p.parseSequence(sb, depth+1, true)
	case '}':
		p.pos++
		sb.WriteString(html.EscapeString("}"))
	case '\\':
		p.parseCommand(sb, depth)
	case '^', '_':
		p.parseScript(sb, ch, depth)
	default:
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += size
		if r == '-' {
			sb.WriteString("−")
			return
		}
		if r == utf8.RuneError && size == 1 {
			return
		}
		sb.WriteString(html.EscapeString(string(r)))
	}
}

func (p *mathParser) parseCommand(sb *strings.Builder, depth int) {
	p.pos++ // consume '\'
	if p.eof() {
		sb.WriteString(html.EscapeString(`\`))
		return
	}

	// Single non-letter escaped token (e.g., \{, \}, \\, \ , \,).
	r, size := utf8.DecodeRuneInString(p.src[p.pos:])
	if !isASCIILetter(r) {
		p.pos += size
		switch r {
		case ' ', ',', ';':
			sb.WriteByte(' ')
		case '{', '}', '%', '$', '_', '&', '#':
			sb.WriteString(html.EscapeString(string(r)))
		case '|':
			sb.WriteString(`<span class="m-sym">‖</span>`)
		case '\\':
			sb.WriteByte(' ')
		default:
			sb.WriteString(html.EscapeString(`\` + string(r)))
		}
		return
	}

	start := p.pos
	for p.pos < len(p.src) {
		b := p.src[p.pos]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
			p.pos++
			continue
		}
		break
	}
	cmd := p.src[start:p.pos]

	switch cmd {
	case "frac":
		if depth >= maxMathDepth {
			sb.WriteString(html.EscapeString(`\frac`))
			return
		}
		sb.WriteString(`<span class="m-frac"><span class="m-num">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</span><span class="m-den">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</span></span>`)
	case "sqrt":
		if depth >= maxMathDepth {
			sb.WriteString(html.EscapeString(`\sqrt`))
			return
		}
		sb.WriteString(`<span class="m-sqrt"><span class="m-sym">√</span><span class="m-rad">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</span></span>`)
	case "text":
		sb.WriteString(`<span class="m-text">`)
		sb.WriteString(html.EscapeString(p.readTextArg()))
		sb.WriteString(`</span>`)
	case "mathrm":
		sb.WriteString(`<span class="m-text">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</span>`)
	case "mathbf":
		sb.WriteString(`<b class="m-text">`)
		p.parseArg(sb, depth+1)
		sb.WriteString(`</b>`)
	case "left", "right":
		p.parseDelimiter(sb, depth)
	case "quad", "qquad":
		sb.WriteString("  ")
	default:
		if op, ok := mathOperators[cmd]; ok {
			sb.WriteString(`<span class="m-op">`)
			sb.WriteString(html.EscapeString(op))
			sb.WriteString(`</span>`)
			return
		}
		if sym, ok := mathSymbols[cmd]; ok {
			sb.WriteString(`<span class="m-sym">`)
			sb.WriteString(html.EscapeString(sym))
			sb.WriteString(`</span>`)
			return
		}
		sb.WriteString(`<span class="m-text">`)
		sb.WriteString(html.EscapeString(`\` + cmd))
		sb.WriteString(`</span>`)
	}
}

func (p *mathParser) parseDelimiter(sb *strings.Builder, depth int) {
	p.skipSpaces()
	if p.eof() {
		return
	}
	ch := p.peekByte()
	if ch == '.' {
		p.pos++
		return
	}
	if ch == '\\' {
		p.pos++
		if p.eof() {
			sb.WriteString(`<span class="m-sym">\</span>`)
			return
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		if !isASCIILetter(r) {
			p.pos += size
			if r == '|' {
				sb.WriteString(`<span class="m-sym">‖</span>`)
				return
			}
			sb.WriteString(`<span class="m-sym">`)
			sb.WriteString(html.EscapeString(string(r)))
			sb.WriteString(`</span>`)
			return
		}
		start := p.pos
		for p.pos < len(p.src) {
			b := p.src[p.pos]
			if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
				p.pos++
				continue
			}
			break
		}
		cmd := p.src[start:p.pos]
		if delim, ok := mathDelimCommands[cmd]; ok {
			sb.WriteString(`<span class="m-sym">`)
			sb.WriteString(html.EscapeString(delim))
			sb.WriteString(`</span>`)
			return
		}
		if sym, ok := mathSymbols[cmd]; ok {
			sb.WriteString(`<span class="m-sym">`)
			sb.WriteString(html.EscapeString(sym))
			sb.WriteString(`</span>`)
			return
		}
		sb.WriteString(`<span class="m-text">`)
		sb.WriteString(html.EscapeString(`\` + cmd))
		sb.WriteString(`</span>`)
		return
	}
	switch ch {
	case '(', ')', '[', ']', '|', '<', '>':
		p.pos++
		sb.WriteString(`<span class="m-sym">`)
		sb.WriteString(html.EscapeString(string(ch)))
		sb.WriteString(`</span>`)
	default:
		p.parseAtom(sb, depth+1)
	}
}

func (p *mathParser) readTextArg() string {
	p.skipSpaces()
	if p.eof() {
		return ""
	}
	if p.peekByte() != '{' {
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += size
		if r == utf8.RuneError && size == 1 {
			return ""
		}
		return string(r)
	}
	p.pos++ // consume '{'
	var sb strings.Builder
	nest := 1
	for !p.eof() && nest > 0 {
		ch := p.peekByte()
		if ch == '\\' && p.pos+1 < len(p.src) {
			next := p.src[p.pos+1]
			if next == '{' || next == '}' || next == '\\' {
				sb.WriteByte(next)
				p.pos += 2
				continue
			}
		}
		if ch == '{' {
			nest++
			sb.WriteByte(ch)
			p.pos++
			continue
		}
		if ch == '}' {
			nest--
			p.pos++
			if nest > 0 {
				sb.WriteByte(ch)
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		p.pos += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func (p *mathParser) readRawBraceGroup() string {
	if p.eof() || p.peekByte() != '{' {
		return ""
	}
	p.pos++ // consume '{'
	start := p.pos
	nest := 1
	for !p.eof() && nest > 0 {
		ch := p.src[p.pos]
		if ch == '\\' && p.pos+1 < len(p.src) {
			p.pos += 2
			continue
		}
		if ch == '{' {
			nest++
		} else if ch == '}' {
			nest--
			if nest == 0 {
				raw := p.src[start:p.pos]
				p.pos++
				return raw
			}
		}
		p.pos++
	}
	return p.src[start:p.pos]
}

func (p *mathParser) emitEscapedNextUnit(sb *strings.Builder) {
	if p.eof() {
		return
	}
	if p.peekByte() == '\\' {
		start := p.pos
		p.pos++
		if !p.eof() {
			r, size := utf8.DecodeRuneInString(p.src[p.pos:])
			if !isASCIILetter(r) {
				p.pos += size
			} else {
				for p.pos < len(p.src) {
					b := p.src[p.pos]
					if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') {
						p.pos++
						continue
					}
					break
				}
			}
		}
		sb.WriteString(html.EscapeString(p.src[start:p.pos]))
		return
	}
	r, size := utf8.DecodeRuneInString(p.src[p.pos:])
	p.pos += size
	if r == utf8.RuneError && size == 1 {
		return
	}
	sb.WriteString(html.EscapeString(string(r)))
}

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}
