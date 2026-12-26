package dbview

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxFormulaLen    = 2048
	MaxFormulaNodes  = 256
	MaxFormulaDepth  = 24
	MaxFormulaStrLen = 4096
)

var (
	ErrFormulaSyntax = errors.New("invalid formula syntax")
	ErrFormulaLimit  = errors.New("formula exceeds safety limit")
	ErrFormulaEval   = errors.New("formula evaluation error")
)

// FormulaKind identifies the runtime type of a FormulaValue.
type FormulaKind uint8

const (
	KindEmpty FormulaKind = iota
	KindNumber
	KindString
	KindBool
	KindDate
)

// String returns the human-readable name of k.
func (k FormulaKind) String() string {
	switch k {
	case KindEmpty:
		return "empty"
	case KindNumber:
		return "number"
	case KindString:
		return "string"
	case KindBool:
		return "bool"
	case KindDate:
		return "date"
	default:
		return "unknown"
	}
}

// FormulaValue is a dynamically typed value produced by formula evaluation.
type FormulaValue struct {
	Kind FormulaKind
	Num  float64
	Str  string
	Bool bool
	Time time.Time
}

// EmptyValue constructs an empty FormulaValue.
func EmptyValue() FormulaValue {
	return FormulaValue{Kind: KindEmpty}
}

// NumberValue constructs a numeric FormulaValue.
func NumberValue(n float64) FormulaValue {
	if n == 0 {
		n = 0
	}
	return FormulaValue{Kind: KindNumber, Num: n}
}

// StringValue constructs a string FormulaValue.
func StringValue(s string) FormulaValue {
	return FormulaValue{Kind: KindString, Str: s}
}

// BoolValue constructs a boolean FormulaValue.
func BoolValue(b bool) FormulaValue {
	return FormulaValue{Kind: KindBool, Bool: b}
}

// DateValue constructs a UTC date/time FormulaValue.
func DateValue(t time.Time) FormulaValue {
	if t.IsZero() {
		return FormulaValue{Kind: KindDate}
	}
	return FormulaValue{Kind: KindDate, Time: t.UTC()}
}

// String returns the canonical plain string representation of v.
func (v FormulaValue) String() string {
	switch v.Kind {
	case KindEmpty:
		return ""
	case KindNumber:
		return formatPlainNumber(v.Num)
	case KindString:
		return v.Str
	case KindBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case KindDate:
		if v.Time.IsZero() {
			return ""
		}
		return v.Time.UTC().Format("2006-01-02")
	default:
		return ""
	}
}

// IsTruthy reports the boolean truthiness of v.
func (v FormulaValue) IsTruthy() bool {
	switch v.Kind {
	case KindEmpty:
		return false
	case KindBool:
		return v.Bool
	case KindNumber:
		return !math.IsNaN(v.Num) && v.Num != 0
	case KindString:
		return v.Str != ""
	case KindDate:
		return !v.Time.IsZero()
	default:
		return false
	}
}

// Format formats v using a display numberFormat ("plain", "currency", "percent", "bar")
// and optional currency code/symbol.
func (v FormulaValue) Format(numberFormat, currency string) string {
	if v.Kind != KindNumber {
		return v.String()
	}
	if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
		return ""
	}
	num := v.Num
	if num == 0 {
		num = 0
	}

	switch strings.ToLower(strings.TrimSpace(numberFormat)) {
	case "", "plain":
		return formatPlainNumber(num)
	case "currency":
		sym := resolveCurrencySymbol(currency)
		neg := num < 0
		abs := math.Abs(num)
		formatted := strconv.FormatFloat(abs, 'f', 2, 64)
		if neg {
			return "-" + sym + formatted
		}
		return sym + formatted
	case "percent":
		pct := math.Round(num*100*1e6) / 1e6
		if pct == 0 {
			pct = 0
		}
		return formatPlainNumber(pct) + "%"
	case "bar":
		pct := num
		if pct >= 0 && pct <= 1 {
			pct = pct * 100
		}
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		filled := int(math.Round(pct / 10))
		if filled < 0 {
			filled = 0
		}
		if filled > 10 {
			filled = 10
		}
		bar := strings.Repeat("█", filled) + strings.Repeat("░", 10-filled)
		rounded := math.Round(pct*100) / 100
		if rounded == 0 {
			rounded = 0
		}
		return bar + " " + formatPlainNumber(rounded) + "%"
	default:
		return formatPlainNumber(num)
	}
}

func formatPlainNumber(n float64) string {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return ""
	}
	if n == 0 {
		return "0"
	}
	abs := math.Abs(n)
	if abs < 1e15 && abs >= 1e-6 {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	return strconv.FormatFloat(n, 'g', -1, 64)
}

func resolveCurrencySymbol(currency string) string {
	c := strings.TrimSpace(currency)
	if c == "" {
		return "$"
	}
	switch strings.ToUpper(c) {
	case "USD", "$":
		return "$"
	case "EUR", "€":
		return "€"
	case "GBP", "£":
		return "£"
	case "JPY", "¥":
		return "¥"
	case "CHF":
		return "CHF "
	case "CAD":
		return "CA$"
	case "AUD":
		return "A$"
	default:
		for _, r := range c {
			if unicode.IsLetter(r) {
				return strings.ToUpper(c) + " "
			}
		}
		return c
	}
}

// FormulaContext supplies runtime state and property resolution for formula evaluation.
type FormulaContext struct {
	Now         time.Time
	ResolveProp func(name string) (FormulaValue, error)
}

// FormulaAST is a parsed, bounded formula expression tree.
type FormulaAST struct {
	Expr     string
	PropRefs []string
	root     formulaNode
}

// ParseFormula parses expr into a bounded FormulaAST.
func ParseFormula(expr string) (*FormulaAST, error) {
	if len(expr) > MaxFormulaLen {
		return nil, fmt.Errorf("%w: length %d exceeds max %d", ErrFormulaLimit, len(expr), MaxFormulaLen)
	}
	if !utf8.ValidString(expr) {
		return nil, fmt.Errorf("%w: invalid UTF-8", ErrFormulaSyntax)
	}
	if strings.TrimSpace(expr) == "" {
		return nil, fmt.Errorf("%w: empty formula", ErrFormulaSyntax)
	}

	tokens, err := tokenizeFormula(expr)
	if err != nil {
		return nil, err
	}

	p := &formulaParser{
		tokens:   tokens,
		propSeen: make(map[string]struct{}),
	}
	root, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		tok := p.peek()
		return nil, fmt.Errorf("%w: unexpected token %q at position %d", ErrFormulaSyntax, tok.raw, tok.pos)
	}

	return &FormulaAST{
		Expr:     expr,
		PropRefs: p.propRefs,
		root:     root,
	}, nil
}

// Eval evaluates the compiled AST under ctx.
func (a *FormulaAST) Eval(ctx FormulaContext) (FormulaValue, error) {
	if a == nil || a.root == nil {
		return EmptyValue(), fmt.Errorf("%w: nil formula AST", ErrFormulaEval)
	}
	return a.root.eval(ctx, 1)
}

// EvalFormula parses and evaluates expr in one step.
func EvalFormula(expr string, ctx FormulaContext) (FormulaValue, error) {
	ast, err := ParseFormula(expr)
	if err != nil {
		return EmptyValue(), err
	}
	return ast.Eval(ctx)
}

// RenameFormulaPropertyRefs rewrites AST-validated prop("<oldName>") string literals in expr
// to "<newName>", preserving whitespace, quoting style, and non-prop string literals.
func RenameFormulaPropertyRefs(expr, oldName, newName string) (string, bool) {
	oldTrim := strings.TrimSpace(oldName)
	newTrim := strings.TrimSpace(newName)
	if oldTrim == "" || newTrim == "" {
		return expr, false
	}
	if _, err := ParseFormula(expr); err != nil {
		return expr, false
	}
	tokens, err := tokenizeFormula(expr)
	if err != nil {
		return expr, false
	}

	type replacement struct {
		start int
		end   int
		lit   string
	}
	var reps []replacement
	for i := 0; i+3 < len(tokens); i++ {
		if tokens[i].kind != tokIdent || !strings.EqualFold(tokens[i].raw, "prop") {
			continue
		}
		if tokens[i+1].kind != tokLParen {
			continue
		}
		j := i + 2
		parens := 1
		for j < len(tokens) && tokens[j].kind == tokLParen {
			parens++
			j++
		}
		if j >= len(tokens) || tokens[j].kind != tokString {
			continue
		}
		closeEnd := j + 1
		matchedParens := 0
		for closeEnd < len(tokens) && matchedParens < parens && tokens[closeEnd].kind == tokRParen {
			matchedParens++
			closeEnd++
		}
		if matchedParens != parens {
			continue
		}
		strTok := tokens[j]
		if !strings.EqualFold(strings.TrimSpace(strTok.str), oldTrim) || strTok.str == newTrim {
			i = closeEnd - 1
			continue
		}
		quote := byte('"')
		if len(strTok.raw) > 0 && strTok.raw[0] == '\'' {
			quote = '\''
		}
		reps = append(reps, replacement{
			start: strTok.pos,
			end:   strTok.pos + len(strTok.raw),
			lit:   formatFormulaStringLiteral(newTrim, quote),
		})
		i = closeEnd - 1
	}
	if len(reps) == 0 {
		return expr, false
	}

	var b strings.Builder
	b.Grow(len(expr))
	cursor := 0
	for _, r := range reps {
		b.WriteString(expr[cursor:r.start])
		b.WriteString(r.lit)
		cursor = r.end
	}
	b.WriteString(expr[cursor:])
	out := b.String()
	if _, err := ParseFormula(out); err != nil {
		return expr, false
	}
	return out, true
}

func formatFormulaStringLiteral(s string, quote byte) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte(quote)
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch ch {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '"':
			if quote == '"' {
				b.WriteString(`\"`)
			} else {
				b.WriteByte('"')
			}
		case '\'':
			if quote == '\'' {
				b.WriteString(`\'`)
			} else {
				b.WriteByte('\'')
			}
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// --- Lexer ---

type tokenKind uint8

const (
	tokEOF tokenKind = iota
	tokNumber
	tokString
	tokIdent
	tokLParen
	tokRParen
	tokComma
	tokPlus
	tokMinus
	tokStar
	tokSlash
	tokPercent
	tokBang
	tokOr
	tokAnd
	tokEq
	tokNeq
	tokLt
	tokLte
	tokGt
	tokGte
)

type formulaToken struct {
	kind tokenKind
	raw  string
	num  float64
	str  string
	pos  int
}

func tokenizeFormula(expr string) ([]formulaToken, error) {
	var tokens []formulaToken
	i := 0
	n := len(expr)

	for i < n {
		r, w := utf8.DecodeRuneInString(expr[i:])
		if unicode.IsSpace(r) {
			i += w
			continue
		}

		start := i
		switch {
		case r == '(':
			tokens = append(tokens, formulaToken{kind: tokLParen, raw: "(", pos: start})
			i++
		case r == ')':
			tokens = append(tokens, formulaToken{kind: tokRParen, raw: ")", pos: start})
			i++
		case r == ',':
			tokens = append(tokens, formulaToken{kind: tokComma, raw: ",", pos: start})
			i++
		case r == '+':
			tokens = append(tokens, formulaToken{kind: tokPlus, raw: "+", pos: start})
			i++
		case r == '-':
			tokens = append(tokens, formulaToken{kind: tokMinus, raw: "-", pos: start})
			i++
		case r == '*':
			tokens = append(tokens, formulaToken{kind: tokStar, raw: "*", pos: start})
			i++
		case r == '/':
			tokens = append(tokens, formulaToken{kind: tokSlash, raw: "/", pos: start})
			i++
		case r == '%':
			tokens = append(tokens, formulaToken{kind: tokPercent, raw: "%", pos: start})
			i++
		case r == '|':
			if i+1 < n && expr[i+1] == '|' {
				tokens = append(tokens, formulaToken{kind: tokOr, raw: "||", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("%w: unexpected '|' at position %d", ErrFormulaSyntax, start)
			}
		case r == '&':
			if i+1 < n && expr[i+1] == '&' {
				tokens = append(tokens, formulaToken{kind: tokAnd, raw: "&&", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("%w: unexpected '&' at position %d", ErrFormulaSyntax, start)
			}
		case r == '=':
			if i+1 < n && expr[i+1] == '=' {
				tokens = append(tokens, formulaToken{kind: tokEq, raw: "==", pos: start})
				i += 2
			} else {
				return nil, fmt.Errorf("%w: unexpected '=' at position %d (use '==')", ErrFormulaSyntax, start)
			}
		case r == '!':
			if i+1 < n && expr[i+1] == '=' {
				tokens = append(tokens, formulaToken{kind: tokNeq, raw: "!=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, formulaToken{kind: tokBang, raw: "!", pos: start})
				i++
			}
		case r == '<':
			if i+1 < n && expr[i+1] == '=' {
				tokens = append(tokens, formulaToken{kind: tokLte, raw: "<=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, formulaToken{kind: tokLt, raw: "<", pos: start})
				i++
			}
		case r == '>':
			if i+1 < n && expr[i+1] == '=' {
				tokens = append(tokens, formulaToken{kind: tokGte, raw: ">=", pos: start})
				i += 2
			} else {
				tokens = append(tokens, formulaToken{kind: tokGt, raw: ">", pos: start})
				i++
			}
		case r == '"' || r == '\'':
			tok, next, err := scanStringToken(expr, i)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, tok)
			i = next
		case isASCIIDigit(r) || (r == '.' && i+1 < n && isASCIIDigit(rune(expr[i+1]))):
			tok, next, err := scanNumberToken(expr, i)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, tok)
			i = next
		case isIdentStart(r):
			i += w
			for i < n {
				nr, nw := utf8.DecodeRuneInString(expr[i:])
				if !isIdentPart(nr) {
					break
				}
				i += nw
			}
			raw := expr[start:i]
			tokens = append(tokens, formulaToken{kind: tokIdent, raw: raw, pos: start})
		default:
			return nil, fmt.Errorf("%w: unexpected character %q at position %d", ErrFormulaSyntax, r, start)
		}
	}

	tokens = append(tokens, formulaToken{kind: tokEOF, pos: n})
	return tokens, nil
}

func scanStringToken(expr string, start int) (formulaToken, int, error) {
	quote := expr[start]
	i := start + 1
	var b strings.Builder

	for i < len(expr) {
		ch := expr[i]
		if ch == quote {
			s := b.String()
			if len(s) > MaxFormulaStrLen {
				return formulaToken{}, 0, fmt.Errorf("%w: string literal exceeds %d bytes", ErrFormulaLimit, MaxFormulaStrLen)
			}
			return formulaToken{kind: tokString, raw: expr[start : i+1], str: s, pos: start}, i + 1, nil
		}
		if ch == '\\' {
			i++
			if i >= len(expr) {
				return formulaToken{}, 0, fmt.Errorf("%w: unterminated escape at position %d", ErrFormulaSyntax, start)
			}
			esc := expr[i]
			switch esc {
			case '\\':
				b.WriteByte('\\')
			case '"':
				b.WriteByte('"')
			case '\'':
				b.WriteByte('\'')
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				return formulaToken{}, 0, fmt.Errorf("%w: invalid escape \\%c at position %d", ErrFormulaSyntax, esc, i-1)
			}
			i++
			if b.Len() > MaxFormulaStrLen {
				return formulaToken{}, 0, fmt.Errorf("%w: string literal exceeds %d bytes", ErrFormulaLimit, MaxFormulaStrLen)
			}
			continue
		}
		_, w := utf8.DecodeRuneInString(expr[i:])
		b.WriteString(expr[i : i+w])
		i += w
		if b.Len() > MaxFormulaStrLen {
			return formulaToken{}, 0, fmt.Errorf("%w: string literal exceeds %d bytes", ErrFormulaLimit, MaxFormulaStrLen)
		}
	}

	return formulaToken{}, 0, fmt.Errorf("%w: unterminated string at position %d", ErrFormulaSyntax, start)
}

func scanNumberToken(expr string, start int) (formulaToken, int, error) {
	i := start
	n := len(expr)
	sawDot := false

	if i < n && expr[i] == '.' {
		sawDot = true
		i++
	}
	for i < n && isASCIIDigit(rune(expr[i])) {
		i++
	}
	if !sawDot && i < n && expr[i] == '.' {
		sawDot = true
		i++
		for i < n && isASCIIDigit(rune(expr[i])) {
			i++
		}
	}
	if i < n && (expr[i] == 'e' || expr[i] == 'E') {
		expPos := i
		i++
		if i < n && (expr[i] == '+' || expr[i] == '-') {
			i++
		}
		if i >= n || !isASCIIDigit(rune(expr[i])) {
			return formulaToken{}, 0, fmt.Errorf("%w: invalid exponent at position %d", ErrFormulaSyntax, expPos)
		}
		for i < n && isASCIIDigit(rune(expr[i])) {
			i++
		}
	}

	raw := expr[start:i]
	val, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return formulaToken{}, 0, fmt.Errorf("%w: invalid number %q at position %d", ErrFormulaSyntax, raw, start)
	}
	return formulaToken{kind: tokNumber, raw: raw, num: val, pos: start}, i, nil
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

func isIdentStart(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
}

func isIdentPart(r rune) bool {
	return isIdentStart(r) || isASCIIDigit(r)
}

// --- Parser & AST ---

type formulaNode interface {
	eval(ctx FormulaContext, depth int) (FormulaValue, error)
}

type formulaParser struct {
	tokens    []formulaToken
	pos       int
	nodeCount int
	depth     int
	propRefs  []string
	propSeen  map[string]struct{}
}

func (p *formulaParser) peek() formulaToken {
	if p.pos >= len(p.tokens) {
		return formulaToken{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *formulaParser) peekNext() formulaToken {
	if p.pos+1 >= len(p.tokens) {
		return formulaToken{kind: tokEOF}
	}
	return p.tokens[p.pos+1]
}

func (p *formulaParser) advance() formulaToken {
	t := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return t
}

func (p *formulaParser) allocNode() error {
	p.nodeCount++
	if p.nodeCount > MaxFormulaNodes {
		return fmt.Errorf("%w: node count exceeds max %d", ErrFormulaLimit, MaxFormulaNodes)
	}
	return nil
}

func (p *formulaParser) enterDepth() error {
	p.depth++
	if p.depth > MaxFormulaDepth {
		return fmt.Errorf("%w: nesting depth exceeds max %d", ErrFormulaLimit, MaxFormulaDepth)
	}
	return nil
}

func (p *formulaParser) leaveDepth() {
	if p.depth > 0 {
		p.depth--
	}
}

func (p *formulaParser) addPropRef(name string) {
	if _, ok := p.propSeen[name]; ok {
		return
	}
	p.propSeen[name] = struct{}{}
	p.propRefs = append(p.propRefs, name)
}

// parseChain parses left-associative operators at one precedence level into a flat chainNode
// so long expressions like `a + b + c + ...` do not inflate call-stack depth while still
// counting every operator and operand toward MaxFormulaNodes.
func (p *formulaParser) parseChain(next func() (formulaNode, error), match func(formulaToken) (string, bool)) (formulaNode, error) {
	first, err := next()
	if err != nil {
		return nil, err
	}
	var ops []string
	var nodes []formulaNode
	for {
		op, ok := match(p.peek())
		if !ok {
			break
		}
		p.advance()
		if err := p.allocNode(); err != nil {
			return nil, err
		}
		rhs, err := next()
		if err != nil {
			return nil, err
		}
		if len(ops) == 0 {
			nodes = append(nodes, first)
		}
		ops = append(ops, op)
		nodes = append(nodes, rhs)
	}
	if len(ops) == 0 {
		return first, nil
	}
	return &chainNode{ops: ops, nodes: nodes}, nil
}

func (p *formulaParser) parseOr() (formulaNode, error) {
	return p.parseChain(p.parseAnd, func(t formulaToken) (string, bool) {
		if t.kind == tokOr || (t.kind == tokIdent && strings.EqualFold(t.raw, "or")) {
			return "||", true
		}
		return "", false
	})
}

func (p *formulaParser) parseAnd() (formulaNode, error) {
	return p.parseChain(p.parseEq, func(t formulaToken) (string, bool) {
		if t.kind == tokAnd || (t.kind == tokIdent && strings.EqualFold(t.raw, "and")) {
			return "&&", true
		}
		return "", false
	})
}

func (p *formulaParser) parseEq() (formulaNode, error) {
	return p.parseChain(p.parseRel, func(t formulaToken) (string, bool) {
		switch t.kind {
		case tokEq:
			return "==", true
		case tokNeq:
			return "!=", true
		default:
			return "", false
		}
	})
}

func (p *formulaParser) parseRel() (formulaNode, error) {
	return p.parseChain(p.parseAdd, func(t formulaToken) (string, bool) {
		switch t.kind {
		case tokLt:
			return "<", true
		case tokLte:
			return "<=", true
		case tokGt:
			return ">", true
		case tokGte:
			return ">=", true
		default:
			return "", false
		}
	})
}

func (p *formulaParser) parseAdd() (formulaNode, error) {
	return p.parseChain(p.parseMul, func(t formulaToken) (string, bool) {
		switch t.kind {
		case tokPlus:
			return "+", true
		case tokMinus:
			return "-", true
		default:
			return "", false
		}
	})
}

func (p *formulaParser) parseMul() (formulaNode, error) {
	return p.parseChain(p.parseUnary, func(t formulaToken) (string, bool) {
		switch t.kind {
		case tokStar:
			return "*", true
		case tokSlash:
			return "/", true
		case tokPercent:
			return "%", true
		default:
			return "", false
		}
	})
}

func (p *formulaParser) parseUnary() (formulaNode, error) {
	t := p.peek()
	var op string
	switch {
	case t.kind == tokBang || (t.kind == tokIdent && strings.EqualFold(t.raw, "not")):
		op = "!"
	case t.kind == tokMinus:
		op = "-"
	case t.kind == tokPlus:
		op = "+"
	}
	if op != "" {
		p.advance()
		if err := p.allocNode(); err != nil {
			return nil, err
		}
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()

		operand, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &unaryNode{op: op, operand: operand}, nil
	}
	return p.parsePrimary()
}

func (p *formulaParser) parsePrimary() (formulaNode, error) {
	t := p.peek()
	switch t.kind {
	case tokNumber:
		p.advance()
		if err := p.allocNode(); err != nil {
			return nil, err
		}
		return &literalNode{val: NumberValue(t.num)}, nil

	case tokString:
		p.advance()
		if err := p.allocNode(); err != nil {
			return nil, err
		}
		return &literalNode{val: StringValue(t.str)}, nil

	case tokLParen:
		p.advance()
		if err := p.enterDepth(); err != nil {
			return nil, err
		}
		defer p.leaveDepth()

		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("%w: expected ')' at position %d", ErrFormulaSyntax, p.peek().pos)
		}
		p.advance()
		return inner, nil

	case tokIdent:
		lower := strings.ToLower(t.raw)
		if p.peekNext().kind == tokLParen {
			return p.parseCall()
		}
		p.advance()
		if err := p.allocNode(); err != nil {
			return nil, err
		}
		switch lower {
		case "true":
			return &literalNode{val: BoolValue(true)}, nil
		case "false":
			return &literalNode{val: BoolValue(false)}, nil
		case "null", "empty":
			return &literalNode{val: EmptyValue()}, nil
		default:
			return nil, fmt.Errorf("%w: unknown identifier %q at position %d", ErrFormulaSyntax, t.raw, t.pos)
		}

	default:
		return nil, fmt.Errorf("%w: unexpected token %q at position %d", ErrFormulaSyntax, t.raw, t.pos)
	}
}

func (p *formulaParser) parseCall() (formulaNode, error) {
	nameTok := p.advance()
	fnName := strings.ToLower(nameTok.raw)
	if !isKnownFunction(fnName) {
		return nil, fmt.Errorf("%w: unknown function %q at position %d", ErrFormulaSyntax, nameTok.raw, nameTok.pos)
	}
	if err := p.allocNode(); err != nil {
		return nil, err
	}
	if err := p.enterDepth(); err != nil {
		return nil, err
	}
	defer p.leaveDepth()

	p.advance() // consume '('
	var args []formulaNode
	if p.peek().kind != tokRParen {
		for {
			arg, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			if p.peek().kind == tokComma {
				p.advance()
				continue
			}
			break
		}
	}
	if p.peek().kind != tokRParen {
		return nil, fmt.Errorf("%w: expected ')' closing %s() at position %d", ErrFormulaSyntax, nameTok.raw, p.peek().pos)
	}
	p.advance()

	if err := validateFuncArity(fnName, len(args)); err != nil {
		return nil, err
	}
	if fnName == "prop" && len(args) == 1 {
		if lit, ok := args[0].(*literalNode); ok && lit.val.Kind == KindString {
			p.addPropRef(lit.val.Str)
		}
	}
	return &callNode{name: fnName, args: args}, nil
}

// --- AST Nodes & Evaluation ---

type literalNode struct {
	val FormulaValue
}

func (n *literalNode) eval(_ FormulaContext, depth int) (FormulaValue, error) {
	if depth > MaxFormulaDepth {
		return EmptyValue(), fmt.Errorf("%w: evaluation depth exceeds max %d", ErrFormulaLimit, MaxFormulaDepth)
	}
	return n.val, nil
}

type unaryNode struct {
	op      string
	operand formulaNode
}

func (n *unaryNode) eval(ctx FormulaContext, depth int) (FormulaValue, error) {
	if depth > MaxFormulaDepth {
		return EmptyValue(), fmt.Errorf("%w: evaluation depth exceeds max %d", ErrFormulaLimit, MaxFormulaDepth)
	}
	val, err := n.operand.eval(ctx, depth+1)
	if err != nil {
		return EmptyValue(), err
	}
	switch n.op {
	case "!":
		return BoolValue(!val.IsTruthy()), nil
	case "-":
		num, err := requireNumber(val, "unary '-'")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(-num), nil
	case "+":
		num, err := requireNumber(val, "unary '+'")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(num), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: unknown unary operator %q", ErrFormulaEval, n.op)
	}
}

type chainNode struct {
	ops   []string
	nodes []formulaNode
}

func (n *chainNode) eval(ctx FormulaContext, depth int) (FormulaValue, error) {
	if depth > MaxFormulaDepth {
		return EmptyValue(), fmt.Errorf("%w: evaluation depth exceeds max %d", ErrFormulaLimit, MaxFormulaDepth)
	}
	acc, err := n.nodes[0].eval(ctx, depth+1)
	if err != nil {
		return EmptyValue(), err
	}

	for i, op := range n.ops {
		// Short-circuit logical operators before evaluating RHS.
		if op == "||" {
			if acc.IsTruthy() {
				acc = BoolValue(true)
				continue
			}
			rhs, err := n.nodes[i+1].eval(ctx, depth+1)
			if err != nil {
				return EmptyValue(), err
			}
			acc = BoolValue(rhs.IsTruthy())
			continue
		}
		if op == "&&" {
			if !acc.IsTruthy() {
				acc = BoolValue(false)
				continue
			}
			rhs, err := n.nodes[i+1].eval(ctx, depth+1)
			if err != nil {
				return EmptyValue(), err
			}
			acc = BoolValue(rhs.IsTruthy())
			continue
		}

		rhs, err := n.nodes[i+1].eval(ctx, depth+1)
		if err != nil {
			return EmptyValue(), err
		}
		acc, err = evalBinaryOp(op, acc, rhs)
		if err != nil {
			return EmptyValue(), err
		}
	}
	return acc, nil
}

func evalBinaryOp(op string, a, b FormulaValue) (FormulaValue, error) {
	switch op {
	case "==":
		return BoolValue(valuesEqual(a, b)), nil
	case "!=":
		return BoolValue(!valuesEqual(a, b)), nil
	case "<", "<=", ">", ">=":
		return compareValues(op, a, b)
	case "+":
		if a.Kind == KindString || b.Kind == KindString {
			return StringValue(capFormulaString(a.String() + b.String())), nil
		}
		na, err := requireNumber(a, "'+'")
		if err != nil {
			return EmptyValue(), err
		}
		nb, err := requireNumber(b, "'+'")
		if err != nil {
			return EmptyValue(), err
		}
		res := na + nb
		if err := ensureFinite(res, "'+'"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil
	case "-":
		na, nb, err := requireNumberPair(a, b, "'-'")
		if err != nil {
			return EmptyValue(), err
		}
		res := na - nb
		if err := ensureFinite(res, "'-'"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil
	case "*":
		na, nb, err := requireNumberPair(a, b, "'*'")
		if err != nil {
			return EmptyValue(), err
		}
		res := na * nb
		if err := ensureFinite(res, "'*'"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil
	case "/":
		na, nb, err := requireNumberPair(a, b, "'/'")
		if err != nil {
			return EmptyValue(), err
		}
		if nb == 0 {
			return EmptyValue(), fmt.Errorf("%w: division by zero", ErrFormulaEval)
		}
		res := na / nb
		if err := ensureFinite(res, "'/'"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil
	case "%":
		na, nb, err := requireNumberPair(a, b, "'%'")
		if err != nil {
			return EmptyValue(), err
		}
		if nb == 0 {
			return EmptyValue(), fmt.Errorf("%w: modulo by zero", ErrFormulaEval)
		}
		res := math.Mod(na, nb)
		if err := ensureFinite(res, "'%'"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: unknown operator %q", ErrFormulaEval, op)
	}
}

func valuesEqual(a, b FormulaValue) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindEmpty:
		return true
	case KindNumber:
		if math.IsNaN(a.Num) || math.IsNaN(b.Num) {
			return false
		}
		return a.Num == b.Num
	case KindString:
		return a.Str == b.Str
	case KindBool:
		return a.Bool == b.Bool
	case KindDate:
		return a.Time.Equal(b.Time)
	default:
		return false
	}
}

func compareValues(op string, a, b FormulaValue) (FormulaValue, error) {
	if a.Kind == KindEmpty || b.Kind == KindEmpty {
		return BoolValue(false), nil
	}
	if a.Kind != b.Kind {
		return EmptyValue(), fmt.Errorf("%w: cannot compare %s with %s", ErrFormulaEval, a.Kind, b.Kind)
	}
	var cmp int
	switch a.Kind {
	case KindNumber:
		if math.IsNaN(a.Num) || math.IsNaN(b.Num) {
			return BoolValue(false), nil
		}
		switch {
		case a.Num < b.Num:
			cmp = -1
		case a.Num > b.Num:
			cmp = 1
		}
	case KindString:
		cmp = strings.Compare(a.Str, b.Str)
	case KindDate:
		switch {
		case a.Time.Before(b.Time):
			cmp = -1
		case a.Time.After(b.Time):
			cmp = 1
		}
	default:
		return EmptyValue(), fmt.Errorf("%w: cannot order-compare %s", ErrFormulaEval, a.Kind)
	}

	switch op {
	case "<":
		return BoolValue(cmp < 0), nil
	case "<=":
		return BoolValue(cmp <= 0), nil
	case ">":
		return BoolValue(cmp > 0), nil
	case ">=":
		return BoolValue(cmp >= 0), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: unknown comparison operator %q", ErrFormulaEval, op)
	}
}

// --- Built-in Functions ---

type callNode struct {
	name string
	args []formulaNode
}

type funcArity struct {
	min int
	max int // -1 means variadic
}

var funcArities = map[string]funcArity{
	"prop":        {1, 1},
	"if":          {3, 3},
	"empty":       {1, 1},
	"coalesce":    {1, -1},
	"abs":         {1, 1},
	"round":       {1, 2},
	"floor":       {1, 1},
	"ceil":        {1, 1},
	"min":         {1, -1},
	"max":         {1, -1},
	"pow":         {2, 2},
	"sqrt":        {1, 1},
	"tonumber":    {1, 1},
	"concat":      {1, -1},
	"length":      {1, 1},
	"lower":       {1, 1},
	"upper":       {1, 1},
	"trim":        {1, 1},
	"contains":    {2, 2},
	"replace":     {3, 3},
	"slice":       {2, 3},
	"format":      {1, 1},
	"now":         {0, 0},
	"today":       {0, 0},
	"datebetween": {3, 3},
	"dateadd":     {3, 3},
	"formatdate":  {1, 2},
	"year":        {1, 1},
	"month":       {1, 1},
	"day":         {1, 1},
}

func isKnownFunction(name string) bool {
	_, ok := funcArities[name]
	return ok
}

func validateFuncArity(name string, argc int) error {
	ar, ok := funcArities[name]
	if !ok {
		return fmt.Errorf("%w: unknown function %q", ErrFormulaSyntax, name)
	}
	if argc < ar.min || (ar.max >= 0 && argc > ar.max) {
		return fmt.Errorf("%w: function %s() expects %d..%d args, got %d", ErrFormulaSyntax, name, ar.min, ar.max, argc)
	}
	return nil
}

func (n *callNode) eval(ctx FormulaContext, depth int) (FormulaValue, error) {
	if depth > MaxFormulaDepth {
		return EmptyValue(), fmt.Errorf("%w: evaluation depth exceeds max %d", ErrFormulaLimit, MaxFormulaDepth)
	}

	// Short-circuiting functions.
	switch n.name {
	case "if":
		cond, err := n.args[0].eval(ctx, depth+1)
		if err != nil {
			return EmptyValue(), err
		}
		if cond.IsTruthy() {
			return n.args[1].eval(ctx, depth+1)
		}
		return n.args[2].eval(ctx, depth+1)

	case "coalesce":
		for _, arg := range n.args {
			v, err := arg.eval(ctx, depth+1)
			if err != nil {
				return EmptyValue(), err
			}
			if !isValueEmpty(v) {
				return v, nil
			}
		}
		return EmptyValue(), nil
	}

	vals := make([]FormulaValue, len(n.args))
	for i, arg := range n.args {
		v, err := arg.eval(ctx, depth+1)
		if err != nil {
			return EmptyValue(), err
		}
		vals[i] = v
	}

	switch n.name {
	case "prop":
		if ctx.ResolveProp == nil {
			return EmptyValue(), nil
		}
		name := vals[0].String()
		v, err := ctx.ResolveProp(name)
		if err != nil {
			return EmptyValue(), err
		}
		return v, nil

	case "empty":
		return BoolValue(isValueEmpty(vals[0])), nil

	case "abs":
		num, err := requireNumber(vals[0], "abs()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(math.Abs(num)), nil

	case "round":
		num, err := requireNumber(vals[0], "round()")
		if err != nil {
			return EmptyValue(), err
		}
		if len(vals) == 1 {
			return NumberValue(math.Round(num)), nil
		}
		dec, err := requireNumber(vals[1], "round() decimals")
		if err != nil {
			return EmptyValue(), err
		}
		d := int(math.Trunc(dec))
		if d < -15 || d > 15 {
			return EmptyValue(), fmt.Errorf("%w: round() decimals %d out of range [-15, 15]", ErrFormulaEval, d)
		}
		scale := math.Pow10(d)
		res := math.Round(num*scale) / scale
		if err := ensureFinite(res, "round()"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil

	case "floor":
		num, err := requireNumber(vals[0], "floor()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(math.Floor(num)), nil

	case "ceil":
		num, err := requireNumber(vals[0], "ceil()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(math.Ceil(num)), nil

	case "min":
		best, err := requireNumber(vals[0], "min()")
		if err != nil {
			return EmptyValue(), err
		}
		for _, v := range vals[1:] {
			num, err := requireNumber(v, "min()")
			if err != nil {
				return EmptyValue(), err
			}
			if num < best {
				best = num
			}
		}
		return NumberValue(best), nil

	case "max":
		best, err := requireNumber(vals[0], "max()")
		if err != nil {
			return EmptyValue(), err
		}
		for _, v := range vals[1:] {
			num, err := requireNumber(v, "max()")
			if err != nil {
				return EmptyValue(), err
			}
			if num > best {
				best = num
			}
		}
		return NumberValue(best), nil

	case "pow":
		base, exp, err := requireNumberPair(vals[0], vals[1], "pow()")
		if err != nil {
			return EmptyValue(), err
		}
		res := math.Pow(base, exp)
		if err := ensureFinite(res, "pow()"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(res), nil

	case "sqrt":
		num, err := requireNumber(vals[0], "sqrt()")
		if err != nil {
			return EmptyValue(), err
		}
		if num < 0 {
			return EmptyValue(), fmt.Errorf("%w: sqrt of negative number", ErrFormulaEval)
		}
		return NumberValue(math.Sqrt(num)), nil

	case "tonumber":
		return evalToNumber(vals[0])

	case "concat":
		var b strings.Builder
		for _, v := range vals {
			b.WriteString(v.String())
			if b.Len() >= MaxFormulaStrLen {
				break
			}
		}
		return StringValue(capFormulaString(b.String())), nil

	case "length":
		s, err := requireStringLike(vals[0], "length()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(float64(utf8.RuneCountInString(s))), nil

	case "lower":
		s, err := requireStringLike(vals[0], "lower()")
		if err != nil {
			return EmptyValue(), err
		}
		return StringValue(strings.ToLower(s)), nil

	case "upper":
		s, err := requireStringLike(vals[0], "upper()")
		if err != nil {
			return EmptyValue(), err
		}
		return StringValue(strings.ToUpper(s)), nil

	case "trim":
		s, err := requireStringLike(vals[0], "trim()")
		if err != nil {
			return EmptyValue(), err
		}
		return StringValue(strings.TrimSpace(s)), nil

	case "contains":
		s, err := requireStringLike(vals[0], "contains()")
		if err != nil {
			return EmptyValue(), err
		}
		sub, err := requireStringLike(vals[1], "contains()")
		if err != nil {
			return EmptyValue(), err
		}
		return BoolValue(strings.Contains(s, sub)), nil

	case "replace":
		s, err := requireStringLike(vals[0], "replace()")
		if err != nil {
			return EmptyValue(), err
		}
		oldStr, err := requireStringLike(vals[1], "replace()")
		if err != nil {
			return EmptyValue(), err
		}
		newStr, err := requireStringLike(vals[2], "replace()")
		if err != nil {
			return EmptyValue(), err
		}
		if oldStr == "" {
			return StringValue(capFormulaString(s)), nil
		}
		return StringValue(capFormulaString(strings.ReplaceAll(s, oldStr, newStr))), nil

	case "slice":
		s, err := requireStringLike(vals[0], "slice()")
		if err != nil {
			return EmptyValue(), err
		}
		startF, err := requireNumber(vals[1], "slice() start")
		if err != nil {
			return EmptyValue(), err
		}
		runes := []rune(s)
		rLen := len(runes)
		start := int(math.Trunc(startF))
		if start < 0 {
			start = rLen + start
		}
		if start < 0 {
			start = 0
		}
		if start > rLen {
			start = rLen
		}
		end := rLen
		if len(vals) == 3 {
			endF, err := requireNumber(vals[2], "slice() end")
			if err != nil {
				return EmptyValue(), err
			}
			end = int(math.Trunc(endF))
			if end < 0 {
				end = rLen + end
			}
			if end < 0 {
				end = 0
			}
			if end > rLen {
				end = rLen
			}
		}
		if start >= end {
			return StringValue(""), nil
		}
		return StringValue(capFormulaString(string(runes[start:end]))), nil

	case "format":
		return StringValue(capFormulaString(vals[0].String())), nil

	case "now":
		now := ctx.Now
		if now.IsZero() {
			now = time.Now()
		}
		return DateValue(now.UTC()), nil

	case "today":
		now := ctx.Now
		if now.IsZero() {
			now = time.Now()
		}
		u := now.UTC()
		return DateValue(time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)), nil

	case "datebetween":
		d1, err := requireDate(vals[0], "dateBetween() d1")
		if err != nil {
			return EmptyValue(), err
		}
		d2, err := requireDate(vals[1], "dateBetween() d2")
		if err != nil {
			return EmptyValue(), err
		}
		unit, err := requireStringLike(vals[2], "dateBetween() unit")
		if err != nil {
			return EmptyValue(), err
		}
		return evalDateBetween(d1, d2, unit)

	case "dateadd":
		d, err := requireDate(vals[0], "dateAdd() date")
		if err != nil {
			return EmptyValue(), err
		}
		amt, err := requireNumber(vals[1], "dateAdd() amount")
		if err != nil {
			return EmptyValue(), err
		}
		unit, err := requireStringLike(vals[2], "dateAdd() unit")
		if err != nil {
			return EmptyValue(), err
		}
		return evalDateAdd(d, amt, unit)

	case "formatdate":
		d, err := requireDate(vals[0], "formatDate() date")
		if err != nil {
			return EmptyValue(), err
		}
		layout := "YYYY-MM-DD"
		if len(vals) == 2 {
			layout, err = requireStringLike(vals[1], "formatDate() layout")
			if err != nil {
				return EmptyValue(), err
			}
			if layout == "" {
				layout = "YYYY-MM-DD"
			}
		}
		return StringValue(capFormulaString(formatNotionDate(d, layout))), nil

	case "year":
		d, err := requireDate(vals[0], "year()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(float64(d.Year())), nil

	case "month":
		d, err := requireDate(vals[0], "month()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(float64(d.Month())), nil

	case "day":
		d, err := requireDate(vals[0], "day()")
		if err != nil {
			return EmptyValue(), err
		}
		return NumberValue(float64(d.Day())), nil

	default:
		return EmptyValue(), fmt.Errorf("%w: unknown function %q", ErrFormulaEval, n.name)
	}
}

func isValueEmpty(v FormulaValue) bool {
	switch v.Kind {
	case KindEmpty:
		return true
	case KindString:
		return v.Str == ""
	case KindNumber:
		return math.IsNaN(v.Num)
	case KindDate:
		return v.Time.IsZero()
	default:
		return false
	}
}

func requireNumber(v FormulaValue, ctx string) (float64, error) {
	if v.Kind != KindNumber {
		return 0, fmt.Errorf("%w: %s requires number, got %s", ErrFormulaEval, ctx, v.Kind)
	}
	if math.IsNaN(v.Num) || math.IsInf(v.Num, 0) {
		return 0, fmt.Errorf("%w: %s got non-finite number", ErrFormulaEval, ctx)
	}
	return v.Num, nil
}

func requireNumberPair(a, b FormulaValue, ctx string) (float64, float64, error) {
	na, err := requireNumber(a, ctx)
	if err != nil {
		return 0, 0, err
	}
	nb, err := requireNumber(b, ctx)
	if err != nil {
		return 0, 0, err
	}
	return na, nb, nil
}

func ensureFinite(n float64, ctx string) error {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return fmt.Errorf("%w: %s produced non-finite result", ErrFormulaEval, ctx)
	}
	return nil
}

func requireStringLike(v FormulaValue, ctx string) (string, error) {
	switch v.Kind {
	case KindString:
		return v.Str, nil
	case KindEmpty:
		return "", nil
	default:
		return "", fmt.Errorf("%w: %s requires string, got %s", ErrFormulaEval, ctx, v.Kind)
	}
}

func evalToNumber(v FormulaValue) (FormulaValue, error) {
	switch v.Kind {
	case KindEmpty:
		return NumberValue(0), nil
	case KindNumber:
		if err := ensureFinite(v.Num, "toNumber()"); err != nil {
			return EmptyValue(), err
		}
		return NumberValue(v.Num), nil
	case KindBool:
		if v.Bool {
			return NumberValue(1), nil
		}
		return NumberValue(0), nil
	case KindString:
		s := strings.TrimSpace(v.Str)
		if s == "" {
			return NumberValue(0), nil
		}
		if strings.ContainsRune(s, '_') {
			return EmptyValue(), fmt.Errorf("%w: toNumber() invalid number %q", ErrFormulaEval, v.Str)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return EmptyValue(), fmt.Errorf("%w: toNumber() invalid number %q", ErrFormulaEval, v.Str)
		}
		return NumberValue(f), nil
	case KindDate:
		if v.Time.IsZero() {
			return NumberValue(0), nil
		}
		return NumberValue(float64(v.Time.Unix())), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: cannot convert %s to number", ErrFormulaEval, v.Kind)
	}
}

func requireDate(v FormulaValue, ctx string) (time.Time, error) {
	switch v.Kind {
	case KindDate:
		if v.Time.IsZero() {
			return time.Time{}, fmt.Errorf("%w: %s got zero date", ErrFormulaEval, ctx)
		}
		return v.Time.UTC(), nil
	case KindString:
		t, ok := parseFormulaDateString(v.Str)
		if !ok {
			return time.Time{}, fmt.Errorf("%w: %s invalid date string %q", ErrFormulaEval, ctx, v.Str)
		}
		return t.UTC(), nil
	default:
		return time.Time{}, fmt.Errorf("%w: %s requires date, got %s", ErrFormulaEval, ctx, v.Kind)
	}
}

func parseFormulaDateString(s string) (time.Time, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func evalDateBetween(d1, d2 time.Time, unit string) (FormulaValue, error) {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "minutes", "minute":
		return NumberValue(math.Trunc(d1.Sub(d2).Minutes())), nil
	case "hours", "hour":
		return NumberValue(math.Trunc(d1.Sub(d2).Hours())), nil
	case "days", "day":
		return NumberValue(math.Trunc(d1.Sub(d2).Hours() / 24)), nil
	case "weeks", "week":
		return NumberValue(math.Trunc(d1.Sub(d2).Hours() / (24 * 7))), nil
	case "months", "month":
		months := (d1.Year()-d2.Year())*12 + int(d1.Month()-d2.Month())
		if months > 0 && d1.Day() < d2.Day() {
			months--
		} else if months < 0 && d1.Day() > d2.Day() {
			months++
		}
		return NumberValue(float64(months)), nil
	case "years", "year":
		years := d1.Year() - d2.Year()
		if years > 0 && (d1.Month() < d2.Month() || (d1.Month() == d2.Month() && d1.Day() < d2.Day())) {
			years--
		} else if years < 0 && (d1.Month() > d2.Month() || (d1.Month() == d2.Month() && d1.Day() > d2.Day())) {
			years++
		}
		return NumberValue(float64(years)), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: unsupported dateBetween unit %q", ErrFormulaEval, unit)
	}
}

func evalDateAdd(d time.Time, amt float64, unit string) (FormulaValue, error) {
	n := int(math.Trunc(amt))
	if math.Abs(amt) > 100000 {
		return EmptyValue(), fmt.Errorf("%w: dateAdd amount %v out of bounds", ErrFormulaEval, amt)
	}
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "minutes", "minute":
		return DateValue(d.Add(time.Duration(n) * time.Minute)), nil
	case "hours", "hour":
		return DateValue(d.Add(time.Duration(n) * time.Hour)), nil
	case "days", "day":
		return DateValue(d.AddDate(0, 0, n)), nil
	case "weeks", "week":
		return DateValue(d.AddDate(0, 0, n*7)), nil
	case "months", "month":
		return DateValue(d.AddDate(0, n, 0)), nil
	case "years", "year":
		return DateValue(d.AddDate(n, 0, 0)), nil
	default:
		return EmptyValue(), fmt.Errorf("%w: unsupported dateAdd unit %q", ErrFormulaEval, unit)
	}
}

func formatNotionDate(d time.Time, layout string) string {
	u := d.UTC()
	var b strings.Builder
	i := 0
	for i < len(layout) {
		rest := layout[i:]
		switch {
		case strings.HasPrefix(rest, "YYYY"):
			b.WriteString(u.Format("2006"))
			i += 4
		case strings.HasPrefix(rest, "YY"):
			b.WriteString(u.Format("06"))
			i += 2
		case strings.HasPrefix(rest, "MMMM"):
			b.WriteString(u.Format("January"))
			i += 4
		case strings.HasPrefix(rest, "MMM"):
			b.WriteString(u.Format("Jan"))
			i += 3
		case strings.HasPrefix(rest, "MM"):
			b.WriteString(u.Format("01"))
			i += 2
		case strings.HasPrefix(rest, "M"):
			b.WriteString(u.Format("1"))
			i++
		case strings.HasPrefix(rest, "DD"):
			b.WriteString(u.Format("02"))
			i += 2
		case strings.HasPrefix(rest, "D"):
			b.WriteString(u.Format("2"))
			i++
		case strings.HasPrefix(rest, "HH"):
			b.WriteString(u.Format("15"))
			i += 2
		case strings.HasPrefix(rest, "hh"):
			b.WriteString(u.Format("03"))
			i += 2
		case strings.HasPrefix(rest, "h"):
			b.WriteString(u.Format("3"))
			i++
		case strings.HasPrefix(rest, "mm"):
			b.WriteString(u.Format("04"))
			i += 2
		case strings.HasPrefix(rest, "m"):
			b.WriteString(u.Format("4"))
			i++
		case strings.HasPrefix(rest, "ss"):
			b.WriteString(u.Format("05"))
			i += 2
		case strings.HasPrefix(rest, "s"):
			b.WriteString(u.Format("5"))
			i++
		default:
			_, w := utf8.DecodeRuneInString(rest)
			b.WriteString(rest[:w])
			i += w
		}
		if b.Len() >= MaxFormulaStrLen {
			break
		}
	}
	return capFormulaString(b.String())
}

func capFormulaString(s string) string {
	if len(s) <= MaxFormulaStrLen {
		return s
	}
	cut := MaxFormulaStrLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
