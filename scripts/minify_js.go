//go:build ignore

// Pure-stdlib deterministic JS whitespace & comment minifier for Metis web/src -> web/static.
// Preserves all ES module imports/exports, strings, template literals, regex literals, and ASI boundaries.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	checkOnly := flag.Bool("check", false, "verify web/static matches minified web/src without writing")
	flag.Parse()

	srcRoot := filepath.Join("web", "src")
	dstRoot := filepath.Join("web", "static")
	var rels []string
	var copyRels []string
	minified := make(map[string]string)
	copied := make(map[string][]byte)
	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".js") {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rels = append(rels, rel)
			minified[rel] = minifyJS(string(raw))
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if strings.HasPrefix(slashRel, "blocks/") && (strings.HasSuffix(slashRel, ".json") || strings.HasSuffix(slashRel, ".css") || strings.HasSuffix(slashRel, ".svg")) {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			copyRels = append(copyRels, rel)
			copied[rel] = raw
		}
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
		os.Exit(1)
	}
	sort.Strings(rels)
	sort.Strings(copyRels)
	shortenInternalExports(rels, minified)

	count := 0
	var drifted []string
	for _, rel := range rels {
		out := shortenPrivateIdents(minified[rel])
		dst := filepath.Join(dstRoot, rel)
		if *checkOnly {
			cur, rerr := os.ReadFile(dst)
			if rerr != nil || string(cur) != out {
				drifted = append(drifted, dst)
			}
			count++
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(dst, []byte(out), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
			os.Exit(1)
		}
		count++
	}
	for _, rel := range copyRels {
		raw := copied[rel]
		dst := filepath.Join(dstRoot, rel)
		if *checkOnly {
			cur, rerr := os.ReadFile(dst)
			if rerr != nil || !bytes.Equal(cur, raw) {
				drifted = append(drifted, dst)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
			os.Exit(1)
		}
	}
	if *checkOnly {
		if len(drifted) > 0 {
			fmt.Fprintf(os.Stderr, "stale minified JS assets (run 'make assets'): %s\n", strings.Join(drifted, ", "))
			os.Exit(1)
		}
		fmt.Printf("Verified %d JS assets are fresh (%s == %s)\n", count, srcRoot, dstRoot)
		return
	}
	fmt.Printf("Minified %d JS files from %s -> %s\n", count, srcRoot, dstRoot)
}

func isIdent(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isRegexPrevKeyword(tok string) bool {
	switch tok {
	case "return", "case", "throw", "in", "of", "typeof", "void", "delete", "new", "else", "do", "yield", "await":
		return true
	}
	return false
}

func isRegexPrevPunct(b byte) bool {
	return b == 0 || strings.IndexByte("([{,;:='\"!&|?+-*%^~<>\n", b) >= 0
}

func isNoASIPrev(b byte) bool {
	return b != 0 && strings.IndexByte("{;,(=:?&|,[.<>!", b) >= 0
}

func isNoASINext(b byte) bool {
	return b != 0 && strings.IndexByte("}]).,;:?{", b) >= 0
}

func minifyTemplate(tpl string) string {
	var out bytes.Buffer
	out.Grow(len(tpl))
	n := len(tpl)
	i := 0
	for i < n {
		if tpl[i] == '\\' && i+1 < n {
			out.WriteByte(tpl[i])
			out.WriteByte(tpl[i+1])
			i += 2
			continue
		}
		if tpl[i] == '$' && i+1 < n && tpl[i+1] == '{' {
			out.WriteString("${")
			j := i + 2
			depth := 1
			for j < n && depth > 0 {
				if tpl[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				if tpl[j] == '\'' || tpl[j] == '"' {
					q := tpl[j]
					j++
					for j < n {
						if tpl[j] == '\\' {
							j += 2
							continue
						}
						if tpl[j] == q {
							break
						}
						j++
					}
				} else if tpl[j] == '{' {
					depth++
				} else if tpl[j] == '}' {
					depth--
					if depth == 0 {
						break
					}
				}
				j++
			}
			out.WriteString(minifyJS(tpl[i+2 : j]))
			if j < n && tpl[j] == '}' {
				out.WriteByte('}')
				i = j + 1
			} else {
				i = j
			}
			continue
		}
		out.WriteByte(tpl[i])
		i++
	}
	return out.String()
}

func minifyJS(src string) string {
	var out bytes.Buffer
	out.Grow(len(src))
	n := len(src)
	i := 0
	var prevSig byte
	prevTok := ""

	for i < n {
		c := src[i]

		// Line comment
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Block comment
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			}
			continue
		}

		// String literal
		if c == '\'' || c == '"' {
			q := c
			j := i + 1
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == q {
					j++
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			tok := src[i:j]
			if q == '"' && len(tok) >= 2 && !strings.ContainsAny(tok[1:len(tok)-1], "'\\") {
				tok = "'" + tok[1:len(tok)-1] + "'"
				q = '\''
			}
			out.WriteString(tok)
			prevSig = q
			prevTok = tok
			i = j
			continue
		}

		// Template literal (preserve verbatim, minify whitespace inside ${...})
		if c == '`' {
			j := i + 1
			depth := 0
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if depth == 0 && src[j] == '`' {
					j++
					break
				}
				if src[j] == '$' && j+1 < n && src[j+1] == '{' {
					depth++
					j += 2
					continue
				}
				if depth > 0 {
					if src[j] == '{' {
						depth++
					} else if src[j] == '}' {
						depth--
					} else if src[j] == '\'' || src[j] == '"' {
						q := src[j]
						j++
						for j < n {
							if src[j] == '\\' {
								j += 2
								continue
							}
							if src[j] == q {
								break
							}
							j++
						}
					}
				}
				j++
			}
			if j > n {
				j = n
			}
			tok := minifyTemplate(src[i:j])
			out.WriteString(tok)
			prevSig = '`'
			prevTok = tok
			i = j
			continue
		}

		// Regex literal
		if c == '/' && (isRegexPrevPunct(prevSig) || isRegexPrevKeyword(prevTok)) {
			j := i + 1
			inClass := false
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == '[' {
					inClass = true
				} else if src[j] == ']' {
					inClass = false
				} else if src[j] == '/' && !inClass {
					j++
					break
				}
				j++
			}
			for j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z')) {
				j++
			}
			if j > n {
				j = n
			}
			tok := src[i:j]
			out.WriteString(tok)
			prevSig = '/'
			prevTok = tok
			i = j
			continue
		}

		// Whitespace
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			hasNL := false
			for i < n && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r' || src[i] == '\n') {
				if src[i] == '\n' {
					hasNL = true
				}
				i++
			}
			var nxt byte
			if i < n {
				nxt = src[i]
			}
			if hasNL {
				if prevSig == '}' && nxt != '(' && nxt != '[' && nxt != '`' && nxt != '/' && nxt != '+' && nxt != '-' {
					// Block-end newline is not needed unless next token could continue an expression.
				} else if prevSig != 0 && !isNoASIPrev(prevSig) && !isNoASINext(nxt) {
					out.WriteByte('\n')
					prevSig = '\n'
					prevTok = ""
				} else if prevSig != 0 && nxt != 0 && ((isIdent(prevSig) && isIdent(nxt)) || (prevSig == nxt && (prevSig == '+' || prevSig == '-'))) {
					out.WriteByte(' ')
				}
			} else if prevSig != 0 && nxt != 0 {
				if (isIdent(prevSig) && isIdent(nxt)) || (prevSig == nxt && (prevSig == '+' || prevSig == '-')) || (prevSig == '/' && nxt == '/') {
					out.WriteByte(' ')
				}
			}
			continue
		}

		// Identifier / number
		if isIdent(c) {
			j := i + 1
			for j < n && isIdent(src[j]) {
				j++
			}
			tok := src[i:j]
			if tok == "window" && prevSig != '.' && j < n && src[j] == '.' {
				k := j + 1
				for k < n && isIdent(src[k]) {
					k++
				}
				switch src[j+1 : k] {
				case "getSelection", "confirm", "innerWidth", "innerHeight", "matchMedia", "print", "location", "history", "addEventListener":
					i = j + 1
					continue
				}
			}
			if (tok == "true" || tok == "false") && prevSig != '.' {
				k := j
				for k < n && (src[k] == ' ' || src[k] == '\t' || src[k] == '\r' || src[k] == '\n') {
					k++
				}
				if k >= n || src[k] != ':' {
					if tok == "true" {
						tok = "!0"
					} else {
						tok = "!1"
					}
					if b := out.Bytes(); len(b) > 0 && b[len(b)-1] == ' ' {
						out.Truncate(len(b) - 1)
					}
					out.WriteString(tok)
					prevSig = tok[len(tok)-1]
					prevTok = tok
					i = j
					continue
				}
			}
			out.WriteString(tok)
			prevSig = tok[len(tok)-1]
			prevTok = tok
			i = j
			continue
		}

		// Drop redundant parens on single-identifier arrow functions: (e)=> -> e=>
		if c == '(' && (!isIdent(prevSig) || prevTok == "async" || prevTok == "return") && prevSig != ')' && prevSig != ']' {
			j := i + 1
			if j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z') || src[j] == '_' || src[j] == '$') {
				j++
				for j < n && isIdent(src[j]) {
					j++
				}
				if j < n && src[j] == ')' {
					k := j + 1
					for k < n && (src[k] == ' ' || src[k] == '\t') {
						k++
					}
					if k+1 < n && src[k] == '=' && src[k+1] == '>' {
						ident := src[i+1 : j]
						if isIdent(prevSig) {
							out.WriteByte(' ')
						}
						out.WriteString(ident)
						out.WriteString("=>")
						prevSig = '>'
						prevTok = "=>"
						i = k + 2
						continue
					}
				}
			}
		}

		// Drop redundant semicolon immediately before '}' (never inside for(;;))
		if c == ';' {
			k := i + 1
			for k < n && (src[k] == ' ' || src[k] == '\t' || src[k] == '\r' || src[k] == '\n') {
				k++
			}
			if k < n && src[k] == '}' {
				i++
				continue
			}
		}

		// Drop trailing comma immediately before '}' or ']' or ')'
		if c == ',' && prevSig != ',' && prevSig != '[' {
			k := i + 1
			for k < n && (src[k] == ' ' || src[k] == '\t' || src[k] == '\r' || src[k] == '\n') {
				k++
			}
			if k < n && (src[k] == '}' || src[k] == ']' || src[k] == ')') {
				i++
				continue
			}
		}

		out.WriteByte(c)
		prevSig = c
		prevTok = string(c)
		i++
	}
	return out.String()
}

type jsTokKind uint8

const (
	tokOther jsTokKind = iota
	tokIdent
	tokPunct
	tokString
	tokRegex
	tokSpace
)

type jsTok struct {
	kind jsTokKind
	val  string
}

func lexJS(src string) []jsTok {
	var toks []jsTok
	n := len(src)
	i := 0
	var prevSig byte
	prevWord := ""

	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			j := i + 1
			for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r' || src[j] == '\n') {
				j++
			}
			toks = append(toks, jsTok{kind: tokSpace, val: src[i:j]})
			if strings.ContainsRune(src[i:j], '\n') {
				prevSig = '\n'
				prevWord = ""
			}
			i = j
			continue
		}
		if c == '\'' || c == '"' {
			q := c
			j := i + 1
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == q {
					j++
					break
				}
				j++
			}
			if j > n {
				j = n
			}
			toks = append(toks, jsTok{kind: tokString, val: src[i:j]})
			prevSig = q
			prevWord = ""
			i = j
			continue
		}
		if c == '`' {
			// Split template into literal segments + tokenized ${...} expressions so idents inside ${...} stay consistent.
			start := i
			j := i + 1
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == '`' {
					j++
					toks = append(toks, jsTok{kind: tokString, val: src[start:j]})
					prevSig = '`'
					prevWord = ""
					i = j
					break
				}
				if src[j] == '$' && j+1 < n && src[j+1] == '{' {
					toks = append(toks, jsTok{kind: tokString, val: src[start : j+2]})
					k := j + 2
					depth := 1
					for k < n && depth > 0 {
						if src[k] == '\\' && k+1 < n {
							k += 2
							continue
						}
						if src[k] == '\'' || src[k] == '"' {
							q := src[k]
							k++
							for k < n {
								if src[k] == '\\' {
									k += 2
									continue
								}
								if src[k] == q {
									break
								}
								k++
							}
						} else if src[k] == '{' {
							depth++
						} else if src[k] == '}' {
							depth--
							if depth == 0 {
								break
							}
						}
						k++
					}
					toks = append(toks, lexJS(src[j+2:k])...)
					if k < n && src[k] == '}' {
						start = k
						j = k + 1
						continue
					}
					i = k
					break
				}
				j++
			}
			if j >= n && i != j {
				toks = append(toks, jsTok{kind: tokString, val: src[start:n]})
				i = n
			}
			continue
		}
		if c == '/' && (isRegexPrevPunct(prevSig) || isRegexPrevKeyword(prevWord)) {
			j := i + 1
			inClass := false
			for j < n {
				if src[j] == '\\' {
					j += 2
					continue
				}
				if src[j] == '[' {
					inClass = true
				} else if src[j] == ']' {
					inClass = false
				} else if src[j] == '/' && !inClass {
					j++
					break
				}
				j++
			}
			for j < n && ((src[j] >= 'a' && src[j] <= 'z') || (src[j] >= 'A' && src[j] <= 'Z')) {
				j++
			}
			if j > n {
				j = n
			}
			toks = append(toks, jsTok{kind: tokRegex, val: src[i:j]})
			prevSig = '/'
			prevWord = ""
			i = j
			continue
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '$' {
			j := i + 1
			for j < n && isIdent(src[j]) {
				j++
			}
			w := src[i:j]
			toks = append(toks, jsTok{kind: tokIdent, val: w})
			prevSig = w[len(w)-1]
			prevWord = w
			i = j
			continue
		}
		if c >= '0' && c <= '9' {
			j := i + 1
			for j < n && (isIdent(src[j]) || src[j] == '.') {
				j++
			}
			toks = append(toks, jsTok{kind: tokOther, val: src[i:j]})
			prevSig = src[j-1]
			prevWord = ""
			i = j
			continue
		}
		// Multi-char punct for ..., =>, and ?.
		if c == '.' && i+2 < n && src[i+1] == '.' && src[i+2] == '.' {
			toks = append(toks, jsTok{kind: tokPunct, val: "..."})
			prevSig = '.'
			prevWord = "..."
			i += 3
			continue
		}
		if c == '=' && i+1 < n && src[i+1] == '>' {
			toks = append(toks, jsTok{kind: tokPunct, val: "=>"})
			prevSig = '>'
			prevWord = "=>"
			i += 2
			continue
		}
		if c == '?' && i+1 < n && src[i+1] == '.' {
			toks = append(toks, jsTok{kind: tokPunct, val: "?."})
			prevSig = '.'
			prevWord = "?."
			i += 2
			continue
		}
		toks = append(toks, jsTok{kind: tokPunct, val: string(c)})
		prevSig = c
		prevWord = string(c)
		i++
	}
	return toks
}

var jsReserved = map[string]bool{
	"async": true, "await": true, "break": true, "case": true, "catch": true, "class": true,
	"const": true, "continue": true, "debugger": true, "default": true, "delete": true, "do": true,
	"else": true, "export": true, "extends": true, "false": true, "finally": true, "for": true,
	"from": true, "function": true, "if": true, "import": true, "in": true, "instanceof": true,
	"let": true, "new": true, "null": true, "of": true, "return": true, "static": true, "super": true,
	"switch": true, "this": true, "throw": true, "true": true, "try": true, "typeof": true,
	"undefined": true, "var": true, "void": true, "while": true, "with": true, "yield": true,
	"window": true, "document": true, "navigator": true, "location": true, "history": true,
	"console": true, "fetch": true, "Headers": true, "FormData": true, "URL": true, "URLSearchParams": true,
	"WebSocket": true, "DOMParser": true, "CustomEvent": true, "Event": true, "Element": true, "Node": true,
	"AbortController": true, "Object": true, "Array": true, "String": true, "Number": true, "Boolean": true,
	"Map": true, "Set": true, "Promise": true, "Error": true, "JSON": true, "Math": true, "Date": true,
	"Intl": true, "CSS": true, "BigInt": true, "Uint8Array": true, "crypto": true, "performance": true,
	"localStorage": true, "sessionStorage": true, "setTimeout": true, "clearTimeout": true,
	"setInterval": true, "clearInterval": true, "encodeURIComponent": true, "decodeURIComponent": true,
	"confirm": true, "alert": true, "prompt": true, "getSelection": true, "matchMedia": true,
}

func shortenFuncScopes(toks []jsTok) {
	var sig []int
	for idx, t := range toks {
		if t.kind != tokSpace {
			sig = append(sig, idx)
		}
	}
	if len(sig) == 0 {
		return
	}

	// Precompute brace-block classification and matching closing brace for every '{'.
	isBlockAt := make([]bool, len(sig))
	matchBrace := make([]int, len(sig))
	for i := range matchBrace {
		matchBrace[i] = -1
	}
	var bStack []int
	var braceKinds []bool
	for si, idx := range sig {
		t := toks[idx]
		prev, prevKind := "", tokOther
		if si > 0 {
			prev = toks[sig[si-1]].val
			prevKind = toks[sig[si-1]].kind
		}
		if t.kind == tokPunct && t.val == "{" {
			isBlk := si == 0 || prev == ")" || prev == "=>" || prev == ";" || prev == "{" || prev == "}" ||
				(prevKind == tokIdent && (prev == "else" || prev == "try" || prev == "catch" || prev == "finally" || prev == "do"))
			isBlockAt[si] = isBlk
			bStack = append(bStack, si)
			braceKinds = append(braceKinds, isBlk)
		} else if t.kind == tokPunct && t.val == "}" {
			if len(bStack) > 0 {
				openSi := bStack[len(bStack)-1]
				bStack = bStack[:len(bStack)-1]
				braceKinds = braceKinds[:len(braceKinds)-1]
				matchBrace[openSi] = si
			}
		}
	}

	// Precompute whether each token position is a property access or object-literal key,
	// or an unsafe shorthand/destructuring/method position.
	isPropPos := make([]bool, len(sig))
	isObjKeyPos := make([]bool, len(sig))
	isUnsafePos := make([]bool, len(sig))
	var curBrace []bool
	for si, idx := range sig {
		t := toks[idx]
		if t.kind == tokPunct && t.val == "{" {
			curBrace = append(curBrace, isBlockAt[si])
			continue
		}
		if t.kind == tokPunct && t.val == "}" {
			if len(curBrace) > 0 {
				curBrace = curBrace[:len(curBrace)-1]
			}
			continue
		}
		if t.kind != tokIdent {
			continue
		}
		prev, next := "", ""
		if si > 0 {
			prev = toks[sig[si-1]].val
		}
		if si+1 < len(sig) {
			next = toks[sig[si+1]].val
		}
		isPropPos[si] = prev == "." || prev == "?."
		inObj := len(curBrace) > 0 && !curBrace[len(curBrace)-1]
		isObjKeyPos[si] = inObj && next == ":" && (prev == "{" || prev == ",")
		if inObj {
			isMethod := next == "(" && (prev == "{" || prev == "," || prev == ";" || prev == "async" || prev == "get" || prev == "set" || prev == "static" || prev == "*")
			isShorthand := (prev == "{" || prev == "," || prev == ";" || prev == "static") && (next == "," || next == "}" || next == "=" || next == ";")
			if isMethod || isShorthand {
				isUnsafePos[si] = true
			}
		}
		if next == ":" && !inObj && (prev == "" || prev == ";" || prev == "{" || prev == "}") {
			isUnsafePos[si] = true
		}
	}

	// Collect all function scopes and lexical { ... } block scopes (for const/let).
	type fnScope struct {
		pStart int
		bOpen  int
		bClose int
		isFunc bool
	}
	var scopes []fnScope
	for si, idx := range sig {
		t := toks[idx]
		if t.kind != tokPunct || t.val != "{" || !isBlockAt[si] || matchBrace[si] < 0 {
			continue
		}
		bClose := matchBrace[si]
		addedFunc := false
		if si >= 2 && toks[sig[si-1]].val == "=>" {
			if toks[sig[si-2]].kind == tokIdent && (si < 3 || (toks[sig[si-3]].val != "." && toks[sig[si-3]].val != "?.")) {
				scopes = append(scopes, fnScope{pStart: si - 2, bOpen: si, bClose: bClose, isFunc: true})
				addedFunc = true
			} else if toks[sig[si-2]].val == ")" {
				d := 1
				k := si - 3
				for k >= 0 && d > 0 {
					v := toks[sig[k]].val
					if v == ")" {
						d++
					} else if v == "(" {
						d--
						if d == 0 {
							scopes = append(scopes, fnScope{pStart: k, bOpen: si, bClose: bClose, isFunc: true})
							addedFunc = true
							break
						}
					}
					k--
				}
			}
		} else if si >= 2 && toks[sig[si-1]].val == ")" {
			d := 1
			k := si - 2
			for k >= 0 && d > 0 {
				v := toks[sig[k]].val
				if v == ")" {
					d++
				} else if v == "(" {
					d--
					if d == 0 {
						if (k >= 1 && toks[sig[k-1]].val == "function") ||
							(k >= 2 && toks[sig[k-1]].kind == tokIdent && toks[sig[k-2]].val == "function") {
							scopes = append(scopes, fnScope{pStart: k, bOpen: si, bClose: bClose, isFunc: true})
							addedFunc = true
						}
						break
					}
				}
				k--
			}
		}
		if !addedFunc {
			// Lexical block scope (if/else/for/while/try/catch): safe for const/let declarations at depth 1.
			scopes = append(scopes, fnScope{pStart: si, bOpen: si, bClose: bClose, isFunc: false})
		}
	}

	// Process outermost scopes first so hot outer bindings get 1-char names
	// and inner scopes that do not reference them can reuse the same low-entropy letters.
	sort.Slice(scopes, func(i, j int) bool {
		li := scopes[i].bClose - scopes[i].pStart
		lj := scopes[j].bClose - scopes[j].pStart
		if li != lj {
			return li > lj
		}
		return scopes[i].pStart < scopes[j].pStart
	})

	const shortPool = "etnriosaulcdmhpbfgyvwkxjqzETNRIOSAULCDMHPBFGYVWKXJQZ"
	for _, sc := range scopes {
		used := make(map[string]bool)
		unsafe := make(map[string]bool)
		declared := make(map[string]bool)
		counts := make(map[string]int)

		// Collect params between pStart..bOpen (functions only)
		if sc.isFunc && toks[sig[sc.pStart]].kind == tokIdent {
			declared[toks[sig[sc.pStart]].val] = true
		} else if sc.isFunc && toks[sig[sc.pStart]].val == "(" {
			pD, bD, cD := 0, 0, 0
			for si := sc.pStart + 1; si < sc.bOpen; si++ {
				pt := toks[sig[si]]
				if pt.kind == tokPunct {
					switch pt.val {
					case "(":
						pD++
					case ")":
						if pD == 0 {
							si = sc.bOpen
							continue
						}
						pD--
					case "[":
						bD++
					case "]":
						bD--
					case "{":
						cD++
					case "}":
						cD--
					}
					continue
				}
				if pt.kind == tokIdent && pD == 0 && bD == 0 && cD == 0 {
					pp := toks[sig[si-1]].val
					pn := ""
					if si+1 < sc.bOpen {
						pn = toks[sig[si+1]].val
					}
					if (pp == "(" || pp == "," || pp == "...") && (pn == "," || pn == ")" || pn == "=") {
						declared[pt.val] = true
					}
				}
			}
		}

		// Scan full scope [pStart..bClose] for used idents, unsafe idents, and top-level (depth==1) locals.
		braceDepth := 0
		inDecl := false
		declP, declB, declC := 0, 0, 0
		for si := sc.pStart; si <= sc.bClose; si++ {
			t := toks[sig[si]]
			if si >= sc.bOpen {
				if t.kind == tokPunct && t.val == "{" {
					braceDepth++
					if inDecl {
						declC++
					}
					continue
				}
				if t.kind == tokPunct && t.val == "}" {
					braceDepth--
					if inDecl && declC > 0 {
						declC--
					}
					continue
				}
				if inDecl && t.kind == tokPunct {
					switch t.val {
					case "(":
						declP++
					case ")":
						if declP > 0 {
							declP--
						} else {
							inDecl = false
						}
					case "[":
						declB++
					case "]":
						if declB > 0 {
							declB--
						}
					case ";":
						if declP == 0 && declB == 0 && declC == 0 {
							inDecl = false
						}
					}
				}
			}
			if t.kind != tokIdent {
				continue
			}
			name := t.val
			if !isPropPos[si] && !isObjKeyPos[si] {
				used[name] = true
				counts[name]++
			}
			if isUnsafePos[si] || jsReserved[name] || len(name) < 2 {
				unsafe[name] = true
			}
			if si > sc.bOpen && braceDepth == 1 {
				prev := toks[sig[si-1]].val
				next := ""
				if si+1 <= sc.bClose {
					next = toks[sig[si+1]].val
				}
				if sc.isFunc && prev == "function" {
					declared[name] = true
				} else if name == "const" || name == "let" || (sc.isFunc && name == "var") {
					inDecl = true
					declP, declB, declC = 0, 0, 0
				} else if inDecl && declP == 0 && declB == 0 && declC == 0 &&
					(prev == "const" || prev == "let" || (sc.isFunc && prev == "var") || prev == ",") &&
					(next == "=" || next == "," || next == ";" || next == "of" || next == "in") {
					declared[name] = true
				}
			}
		}

		type cand struct {
			name  string
			score int
		}
		var cands []cand
		for name := range declared {
			if unsafe[name] || len(name) < 2 {
				continue
			}
			c := counts[name]
			if c >= 2 {
				cands = append(cands, cand{name: name, score: (len(name) - 1) * c})
			}
		}
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].score != cands[j].score {
				return cands[i].score > cands[j].score
			}
			return cands[i].name < cands[j].name
		})

		renames := make(map[string]string)
		pi := 0
		nextShortLocal := func(origLen int) (string, bool) {
			for pi < len(shortPool) {
				sh := string(shortPool[pi])
				pi++
				if !used[sh] && !jsReserved[sh] {
					used[sh] = true
					return sh, true
				}
			}
			if origLen <= 2 {
				return "", false
			}
			const twoA = "etnriosaulcdmhpbfgyvwkxjqz"
			const twoB = "etnriosaulcdmhpbfgyvwkxjqz0123456789"
			for pi-len(shortPool) < len(twoA)*len(twoB) {
				k := pi - len(shortPool)
				pi++
				sh := string(twoA[k/len(twoB)]) + string(twoB[k%len(twoB)])
				if !used[sh] && !jsReserved[sh] {
					used[sh] = true
					return sh, true
				}
			}
			return "", false
		}
		for _, c := range cands {
			sh, ok := nextShortLocal(len(c.name))
			if !ok {
				break
			}
			renames[c.name] = sh
		}
		if len(renames) == 0 {
			continue
		}
		for si := sc.pStart; si <= sc.bClose; si++ {
			if toks[sig[si]].kind == tokIdent && !isPropPos[si] && !isObjKeyPos[si] {
				if r, ok := renames[toks[sig[si]].val]; ok {
					toks[sig[si]].val = r
				}
			}
		}
	}
}

// mergeConsecutiveDecls folds adjacent `const a=1;const b=2;` (and `let`) statements at safe
// statement boundaries into `const a=1,b=2;` without altering lexical scope or evaluation order.
func mergeConsecutiveDecls(toks []jsTok) []jsTok {
	var sig []int
	for idx, t := range toks {
		if t.kind != tokSpace {
			sig = append(sig, idx)
		}
	}
	drop := make([]bool, len(toks))
	replaceComma := make([]bool, len(toks))
	parenDepth := 0
	bracketDepth := 0
	// Track active decl kind ("const" or "let") per brace depth; "" means not in a mergeable decl.
	declAtBrace := []string{""}
	stmtStart := true

	for si, idx := range sig {
		t := toks[idx]
		if t.kind == tokPunct {
			switch t.val {
			case "(":
				parenDepth++
				stmtStart = false
			case ")":
				if parenDepth > 0 {
					parenDepth--
				}
				stmtStart = false
			case "[":
				bracketDepth++
				stmtStart = false
			case "]":
				if bracketDepth > 0 {
					bracketDepth--
				}
				stmtStart = false
			case "{":
				declAtBrace = append(declAtBrace, "")
				stmtStart = true
			case "}":
				if len(declAtBrace) > 1 {
					declAtBrace = declAtBrace[:len(declAtBrace)-1]
				}
				// Block closing might end a function/object literal inside a const initializer,
				// or end an if/for block; conservatively stay in current decl if paren/bracket > 0 or already active.
				if declAtBrace[len(declAtBrace)-1] == "" {
					stmtStart = true
				}
			case ";":
				if parenDepth == 0 && bracketDepth == 0 {
					cur := declAtBrace[len(declAtBrace)-1]
					if cur != "" && si+2 < len(sig) {
						nextKw := toks[sig[si+1]]
						afterKw := toks[sig[si+2]]
						if nextKw.kind == tokIdent && nextKw.val == cur &&
							(afterKw.kind == tokIdent || (afterKw.kind == tokPunct && (afterKw.val == "[" || afterKw.val == "{"))) {
							replaceComma[idx] = true
							// Drop the second `const`/`let` keyword and any space tokens immediately between `;` and afterKw.
							for k := idx + 1; k < sig[si+2]; k++ {
								drop[k] = true
							}
							stmtStart = false
							continue
						}
					}
					declAtBrace[len(declAtBrace)-1] = ""
					stmtStart = true
				}
			default:
				stmtStart = false
			}
			continue
		}
		if t.kind == tokIdent && parenDepth == 0 && bracketDepth == 0 {
			if stmtStart && (t.val == "const" || t.val == "let") {
				declAtBrace[len(declAtBrace)-1] = t.val
				stmtStart = false
				continue
			}
			if t.val == "of" || t.val == "in" {
				declAtBrace[len(declAtBrace)-1] = ""
			}
		}
		stmtStart = false
	}

	out := make([]jsTok, 0, len(toks))
	for i, t := range toks {
		if drop[i] {
			continue
		}
		if replaceComma[i] {
			t.val = ","
		}
		out = append(out, t)
	}
	return out
}

func shortenPrivateIdents(src string) string {
	toks := lexJS(src)
	shortenFuncScopes(toks)
	// Build non-space index for clean lookbehind/lookahead.
	var sig []int
	for idx, t := range toks {
		if t.kind != tokSpace {
			sig = append(sig, idx)
		}
	}

	allIdents := make(map[string]bool)
	declared := make(map[string]bool)
	unsafe := make(map[string]bool)
	counts := make(map[string]int)

	var braceIsBlock []bool
	inImportExport := false
	inDecl := false
	declParen := 0
	declBracket := 0
	declBrace := 0

	for si, idx := range sig {
		t := toks[idx]
		prev := ""
		prevKind := tokOther
		if si > 0 {
			prev = toks[sig[si-1]].val
			prevKind = toks[sig[si-1]].kind
		}
		next := ""
		if si+1 < len(sig) {
			next = toks[sig[si+1]].val
		}

		// Track import/export clauses so imported/exported names are never renamed.
		if t.kind == tokIdent && (t.val == "import" || t.val == "export") && len(braceIsBlock) == 0 && prev != "." && prev != "?." {
			inImportExport = true
		}
		if t.kind == tokIdent && t.val == "import" && next == "(" {
			inImportExport = false
		}

		if t.kind == tokPunct && t.val == "{" {
			isBlk := si == 0 || prev == ")" || prev == "=>" || prev == ";" || prev == "{" || prev == "}" ||
				(prevKind == tokIdent && (prev == "else" || prev == "try" || prev == "catch" || prev == "finally" || prev == "do"))
			// Also check if newline separated previous statement from block
			if !isBlk && prev == "" {
				isBlk = true
			}
			braceIsBlock = append(braceIsBlock, isBlk)
			if inDecl {
				declBrace++
			}
			continue
		}
		if t.kind == tokPunct && t.val == "}" {
			if len(braceIsBlock) > 0 {
				braceIsBlock = braceIsBlock[:len(braceIsBlock)-1]
			}
			if inDecl && declBrace > 0 {
				declBrace--
			}
			if inImportExport && len(braceIsBlock) == 0 && next != "from" {
				inImportExport = false
			}
			continue
		}
		if t.kind == tokPunct && t.val == "(" {
			// Detect parameter lists: `function [name](...)`, `catch(...)`, or `(...) =>`.
			isParamList := prev == "function" || prev == "catch" ||
				(si >= 2 && prevKind == tokIdent && toks[sig[si-2]].val == "function")
			matchClose := -1
			depth := 1
			for sj := si + 1; sj < len(sig); sj++ {
				v := toks[sig[sj]].val
				if toks[sig[sj]].kind == tokPunct {
					if v == "(" {
						depth++
					} else if v == ")" {
						depth--
						if depth == 0 {
							matchClose = sj
							break
						}
					}
				}
			}
			if !isParamList && matchClose >= 0 && matchClose+1 < len(sig) && toks[sig[matchClose+1]].val == "=>" {
				isParamList = true
			}
			if isParamList && matchClose > si+1 {
				pDepth, bDepth, cDepth := 0, 0, 0
				for sj := si + 1; sj < matchClose; sj++ {
					pt := toks[sig[sj]]
					if pt.kind == tokPunct {
						switch pt.val {
						case "(":
							pDepth++
						case ")":
							pDepth--
						case "[":
							bDepth++
						case "]":
							bDepth--
						case "{":
							cDepth++
						case "}":
							cDepth--
						}
						continue
					}
					if pt.kind == tokIdent && pDepth == 0 && bDepth == 0 && cDepth == 0 {
						pp := toks[sig[sj-1]].val
						pn := toks[sig[sj+1]].val
						if (pp == "(" || pp == "," || pp == "...") && (pn == "," || pn == ")" || pn == "=") {
							declared[pt.val] = true
						}
					}
				}
			}
		}

		if inDecl {
			if t.kind == tokPunct {
				switch t.val {
				case "(":
					declParen++
				case ")":
					if declParen > 0 {
						declParen--
					} else {
						inDecl = false
					}
				case "[":
					declBracket++
				case "]":
					if declBracket > 0 {
						declBracket--
					}
				case ";":
					if declParen == 0 && declBracket == 0 && declBrace == 0 {
						inDecl = false
					}
				}
			}
		}
		if inImportExport && len(braceIsBlock) == 0 && t.kind == tokPunct && t.val == ";" {
			inImportExport = false
		}

		if t.kind != tokIdent {
			continue
		}
		name := t.val
		isProp := prev == "." || prev == "?."
		isObjKey := next == ":" && len(braceIsBlock) > 0 && !braceIsBlock[len(braceIsBlock)-1] && (prev == "{" || prev == ",")
		if !isProp && !isObjKey {
			allIdents[name] = true
			counts[name]++
		}

		if jsReserved[name] || len(name) < 3 {
			unsafe[name] = true
		}
		if inImportExport {
			unsafe[name] = true
			// After `export function foo` or `export const foo`, end import/export flag once ident is marked unsafe
			if prev == "function" || prev == "const" || prev == "let" || prev == "var" || prev == "class" {
				inImportExport = false
			}
		}
		if next == ":" && (len(braceIsBlock) == 0 || braceIsBlock[len(braceIsBlock)-1]) && (prev == "" || prev == ";" || prev == "{" || prev == "}") {
			unsafe[name] = true
		}
		// Inside a non-block { ... } (object literal, destructuring, class body):
		// protect shorthand properties, destructuring bindings, class fields, and method names.
		if len(braceIsBlock) > 0 && !braceIsBlock[len(braceIsBlock)-1] {
			isMethod := next == "(" && (prev == "{" || prev == "," || prev == ";" || prev == "async" || prev == "get" || prev == "set" || prev == "static" || prev == "*")
			isShorthandOrField := (prev == "{" || prev == "," || prev == ";" || prev == "static") && (next == "," || next == "}" || next == "=" || next == ";")
			if isMethod || isShorthandOrField {
				unsafe[name] = true
			}
		}

		// Record file-private declarations (`function foo`, `const/let/var foo = ...`, single-arg arrow `foo =>`).
		if !inImportExport {
			if next == "=>" && prev != "." && prev != "?." {
				declared[name] = true
			} else if prev == "function" && (len(braceIsBlock) == 0 || braceIsBlock[len(braceIsBlock)-1]) {
				declared[name] = true
			} else if (name == "const" || name == "let" || name == "var") && (len(braceIsBlock) == 0 || braceIsBlock[len(braceIsBlock)-1]) {
				inDecl = true
				declParen, declBracket, declBrace = 0, 0, 0
			} else if inDecl && declParen == 0 && declBracket == 0 && declBrace == 0 && (prev == "const" || prev == "let" || prev == "var" || prev == ",") && (next == "=" || next == "," || next == ";" || next == "of" || next == "in") {
				declared[name] = true
			}
		}
	}

	// Collect safe rename candidates sorted by byte savings descending.
	type cand struct {
		name  string
		score int
	}
	var cands []cand
	for name := range declared {
		if unsafe[name] {
			continue
		}
		c := counts[name]
		if c >= 2 && (len(name)-1)*c >= 3 {
			cands = append(cands, cand{name: name, score: (len(name) - 1) * c})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].name < cands[j].name
	})

	const singleAlpha = "etnriosaulcdmhpbfgyvwkxjqzETNRIOSAULCDMHPBFGYVWKXJQZ"
	const twoFirst = "etnriosaulcdmhpbfgyvwkxjqz"
	const twoSecond = "0123456789etnriosaulcdmhpbfgyvwkxjqz"
	var pool []string
	for i := 0; i < len(singleAlpha); i++ {
		s := string(singleAlpha[i])
		if !allIdents[s] && !jsReserved[s] {
			pool = append(pool, s)
		}
	}
	for i := 0; i < len(twoFirst); i++ {
		for j := 0; j < len(twoSecond); j++ {
			s := string(twoFirst[i]) + string(twoSecond[j])
			if !allIdents[s] && !jsReserved[s] {
				pool = append(pool, s)
			}
		}
	}
	poolIdx := 0
	renames := make(map[string]string, len(cands))
	for _, c := range cands {
		if poolIdx >= len(pool) {
			break
		}
		candShort := pool[poolIdx]
		saved := (len(c.name) - len(candShort)) * counts[c.name]
		if len(candShort) >= len(c.name) || (len(candShort) > 1 && saved < 6) {
			continue
		}
		allIdents[candShort] = true
		renames[c.name] = candShort
		poolIdx++
	}

	var out bytes.Buffer
	out.Grow(len(src))
	var emitSig []int
	for i, t := range toks {
		if t.kind != tokSpace {
			emitSig = append(emitSig, i)
		}
	}
	sigPos := make(map[int]int, len(emitSig))
	for si, idx := range emitSig {
		sigPos[idx] = si
	}
	var emitBrace []bool
	for i, t := range toks {
		si, isSig := sigPos[i]
		prev, prevKind, next := "", tokOther, ""
		if isSig {
			if si > 0 {
				prev = toks[emitSig[si-1]].val
				prevKind = toks[emitSig[si-1]].kind
			}
			if si+1 < len(emitSig) {
				next = toks[emitSig[si+1]].val
			}
		}
		if t.kind == tokPunct && t.val == "{" {
			isBlk := si == 0 || prev == ")" || prev == "=>" || prev == ";" || prev == "{" || prev == "}" ||
				(prevKind == tokIdent && (prev == "else" || prev == "try" || prev == "catch" || prev == "finally" || prev == "do"))
			emitBrace = append(emitBrace, isBlk)
		} else if t.kind == tokPunct && t.val == "}" {
			if len(emitBrace) > 0 {
				emitBrace = emitBrace[:len(emitBrace)-1]
			}
		}
		if t.kind == tokIdent {
			isProp := prev == "." || prev == "?."
			isObjKey := next == ":" && len(emitBrace) > 0 && !emitBrace[len(emitBrace)-1] && (prev == "{" || prev == ",")
			if !isProp && !isObjKey {
				if r, ok := renames[t.val]; ok {
					toks[i].val = r
				}
			}
		}
	}
	toks = mergeConsecutiveDecls(toks)
	for _, t := range toks {
		out.WriteString(t.val)
	}
	return out.String()
}

// shortenInternalExports consistently renames internal ES module exports across
// all files in web/src (export sites, import clauses, and call sites in lockstep).
func shortenInternalExports(rels []string, files map[string]string) {
	tokenized := make(map[string][]jsTok, len(rels))
	allIdents := make(map[string]bool)
	exported := make(map[string]bool)
	unsafe := make(map[string]bool)
	counts := make(map[string]int)

	for _, rel := range rels {
		toks := lexJS(files[rel])
		tokenized[rel] = toks
		var sig []int
		for i, t := range toks {
			if t.kind != tokSpace {
				sig = append(sig, i)
			}
		}
		var braceIsBlock []bool
		inImport := false
		for si, idx := range sig {
			t := toks[idx]
			prev, prevKind, next := "", tokOther, ""
			if si > 0 {
				prev = toks[sig[si-1]].val
				prevKind = toks[sig[si-1]].kind
			}
			if si+1 < len(sig) {
				next = toks[sig[si+1]].val
			}
			if t.kind == tokIdent && t.val == "import" && len(braceIsBlock) == 0 && next != "(" {
				inImport = true
			}
			if t.kind == tokPunct && t.val == "{" {
				isBlk := si == 0 || prev == ")" || prev == "=>" || prev == ";" || prev == "{" || prev == "}" ||
					(prevKind == tokIdent && (prev == "else" || prev == "try" || prev == "catch" || prev == "finally" || prev == "do"))
				braceIsBlock = append(braceIsBlock, isBlk)
				continue
			}
			if t.kind == tokPunct && t.val == "}" {
				if len(braceIsBlock) > 0 {
					braceIsBlock = braceIsBlock[:len(braceIsBlock)-1]
				}
				if inImport && len(braceIsBlock) == 0 && next != "from" {
					inImport = false
				}
				continue
			}
			if inImport && len(braceIsBlock) == 0 && t.kind == tokPunct && t.val == ";" {
				inImport = false
			}
			if t.kind != tokIdent {
				continue
			}
			name := t.val
			allIdents[name] = true
			counts[name]++
			if jsReserved[name] || len(name) < 3 {
				unsafe[name] = true
			}
			if prev == "." || prev == "?." {
				unsafe[name] = true
			}
			if next == ":" && (len(braceIsBlock) == 0 || braceIsBlock[len(braceIsBlock)-1]) && (prev == "" || prev == ";" || prev == "{" || prev == "}") {
				unsafe[name] = true
			}
			isImportSpec := inImport && len(braceIsBlock) == 1 && !braceIsBlock[0]
			if !isImportSpec && len(braceIsBlock) > 0 && !braceIsBlock[len(braceIsBlock)-1] {
				isMethod := next == "(" && (prev == "{" || prev == "," || prev == ";" || prev == "async" || prev == "get" || prev == "set" || prev == "static" || prev == "*")
				isShorthandOrField := (prev == "{" || prev == "," || prev == ";" || prev == "static") && (next == "," || next == "}" || next == "=" || next == ";")
				if isMethod || isShorthandOrField {
					unsafe[name] = true
				}
			}
			// Detect top-level `export [async] function NAME` or `export const|let|class NAME`
			if len(braceIsBlock) == 0 {
				if (prev == "function" || prev == "const" || prev == "let" || prev == "class") && si >= 2 {
					p2 := toks[sig[si-2]].val
					if p2 == "export" || (p2 == "async" && si >= 3 && toks[sig[si-3]].val == "export") {
						exported[name] = true
					}
				}
			}
		}
	}

	type cand struct {
		name  string
		score int
	}
	var cands []cand
	for name := range exported {
		if unsafe[name] {
			continue
		}
		c := counts[name]
		if c >= 2 {
			cands = append(cands, cand{name: name, score: (len(name) - 2) * c})
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].name < cands[j].name
	})

	const alphabet = "etnriosaulcdmhpbfgyvwkxjqzETNRIOSAULCDMHPBFGYVWKXJQZ0123456789"
	nextShort := 0
	genShort := func() string {
		for {
			n := nextShort
			nextShort++
			var s string
			if n < len(alphabet) {
				s = "_" + string(alphabet[n])
			} else if n < 2*len(alphabet) {
				s = "$" + string(alphabet[n-len(alphabet)])
			} else {
				m := n - 2*len(alphabet)
				s = "$" + string(alphabet[m/len(alphabet)]) + string(alphabet[m%len(alphabet)])
			}
			if !allIdents[s] && !jsReserved[s] {
				allIdents[s] = true
				return s
			}
		}
	}

	renames := make(map[string]string, len(cands))
	for _, c := range cands {
		renames[c.name] = genShort()
	}

	for _, rel := range rels {
		toks := tokenized[rel]
		var emitSig []int
		for i, t := range toks {
			if t.kind != tokSpace {
				emitSig = append(emitSig, i)
			}
		}
		sigPos := make(map[int]int, len(emitSig))
		for si, idx := range emitSig {
			sigPos[idx] = si
		}
		var emitBrace []bool
		var out bytes.Buffer
		out.Grow(len(files[rel]))
		for i, t := range toks {
			si, isSig := sigPos[i]
			prev, prevKind, next := "", tokOther, ""
			if isSig {
				if si > 0 {
					prev = toks[emitSig[si-1]].val
					prevKind = toks[emitSig[si-1]].kind
				}
				if si+1 < len(emitSig) {
					next = toks[emitSig[si+1]].val
				}
			}
			if t.kind == tokPunct && t.val == "{" {
				isBlk := si == 0 || prev == ")" || prev == "=>" || prev == ";" || prev == "{" || prev == "}" ||
					(prevKind == tokIdent && (prev == "else" || prev == "try" || prev == "catch" || prev == "finally" || prev == "do"))
				emitBrace = append(emitBrace, isBlk)
			} else if t.kind == tokPunct && t.val == "}" {
				if len(emitBrace) > 0 {
					emitBrace = emitBrace[:len(emitBrace)-1]
				}
			}
			if t.kind == tokIdent {
				isProp := prev == "." || prev == "?."
				isObjKey := next == ":" && len(emitBrace) > 0 && !emitBrace[len(emitBrace)-1] && (prev == "{" || prev == ",")
				if !isProp && !isObjKey {
					if r, ok := renames[t.val]; ok {
						out.WriteString(r)
						continue
					}
				}
			}
			out.WriteString(t.val)
		}
		files[rel] = out.String()
	}
}
