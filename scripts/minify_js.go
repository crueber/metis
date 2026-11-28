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
	"strings"
)

func main() {
	checkOnly := flag.Bool("check", false, "verify web/static matches minified web/src without writing")
	flag.Parse()

	srcRoot := filepath.Join("web", "src")
	dstRoot := filepath.Join("web", "static")
	count := 0
	var drifted []string
	err := filepath.WalkDir(srcRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".js") {
			return nil
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out := minifyJS(string(raw))
		dst := filepath.Join(dstRoot, rel)
		if *checkOnly {
			cur, rerr := os.ReadFile(dst)
			if rerr != nil || string(cur) != out {
				drifted = append(drifted, dst)
			}
			count++
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, []byte(out), 0o644); err != nil {
			return err
		}
		count++
		return nil
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "minify-js error: %v\n", err)
		os.Exit(1)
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
				case "getSelection", "confirm", "innerWidth", "innerHeight", "matchMedia", "print", "location", "history":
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
					if prevSig != 0 && isIdent(prevSig) {
						out.WriteByte(' ')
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

		out.WriteByte(c)
		prevSig = c
		prevTok = string(c)
		i++
	}
	return out.String()
}
