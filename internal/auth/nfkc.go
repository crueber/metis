package auth

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"sort"
	"sync"
	"unicode/utf8"
)

//go:embed nfkc_data.bin
var nfkcDataRaw []byte

type cccEntry struct {
	cp  rune
	ccc uint8
}

type decompEntry struct {
	cp     rune
	offset uint32
	length uint8
}

type compKey struct {
	a rune
	b rune
}

var (
	nfkcOnce    sync.Once
	cccTable    []cccEntry
	decompTable []decompEntry
	decompPool  []rune
	compMap     map[compKey]rune
)

func initNFKC() {
	nfkcOnce.Do(func() {
		r := bytes.NewReader(nfkcDataRaw)
		var counts [4]uint32
		if err := binary.Read(r, binary.LittleEndian, &counts); err != nil {
			panic("auth: corrupt nfkc_data.bin header: " + err.Error())
		}
		nCCC, nDecomp, nPool, nComp := int(counts[0]), int(counts[1]), int(counts[2]), int(counts[3])

		cccTable = make([]cccEntry, nCCC)
		for i := 0; i < nCCC; i++ {
			var cp uint32
			var c uint8
			_ = binary.Read(r, binary.LittleEndian, &cp)
			_ = binary.Read(r, binary.LittleEndian, &c)
			cccTable[i] = cccEntry{cp: rune(cp), ccc: c}
		}

		decompTable = make([]decompEntry, nDecomp)
		for i := 0; i < nDecomp; i++ {
			var cp, off uint32
			var l uint8
			_ = binary.Read(r, binary.LittleEndian, &cp)
			_ = binary.Read(r, binary.LittleEndian, &off)
			_ = binary.Read(r, binary.LittleEndian, &l)
			decompTable[i] = decompEntry{cp: rune(cp), offset: off, length: l}
		}

		decompPool = make([]rune, nPool)
		for i := 0; i < nPool; i++ {
			var cp uint32
			_ = binary.Read(r, binary.LittleEndian, &cp)
			decompPool[i] = rune(cp)
		}

		compMap = make(map[compKey]rune, nComp)
		for i := 0; i < nComp; i++ {
			var a, b, cp uint32
			_ = binary.Read(r, binary.LittleEndian, &a)
			_ = binary.Read(r, binary.LittleEndian, &b)
			_ = binary.Read(r, binary.LittleEndian, &cp)
			compMap[compKey{a: rune(a), b: rune(b)}] = rune(cp)
		}
	})
}

func getCCC(cp rune) uint8 {
	idx := sort.Search(len(cccTable), func(i int) bool {
		return cccTable[i].cp >= cp
	})
	if idx < len(cccTable) && cccTable[idx].cp == cp {
		return cccTable[idx].ccc
	}
	return 0
}

func getNFKD(cp rune) ([]rune, bool) {
	idx := sort.Search(len(decompTable), func(i int) bool {
		return decompTable[i].cp >= cp
	})
	if idx < len(decompTable) && decompTable[idx].cp == cp {
		e := decompTable[idx]
		return decompPool[e.offset : e.offset+uint32(e.length)], true
	}
	return nil, false
}

const (
	hangulSBase  = 0xAC00
	hangulLBase  = 0x1100
	hangulVBase  = 0x1161
	hangulTBase  = 0x11A7
	hangulLCount = 19
	hangulVCount = 21
	hangulTCount = 28
	hangulNCount = hangulVCount * hangulTCount
	hangulSCount = hangulLCount * hangulNCount
)

// NormalizeNFKC returns the Unicode NFKC-normalized form of s per UAX #15.
func NormalizeNFKC(s string) string {
	initNFKC()
	if s == "" {
		return ""
	}

	// Fast ASCII check: ASCII (0x00..0x7F) is always invariant under NFKC.
	isASCII := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			isASCII = false
			break
		}
	}
	if isASCII {
		return s
	}

	// 1. Decompose to NFKD
	buf := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= hangulSBase && r < hangulSBase+hangulSCount {
			sIdx := r - hangulSBase
			l := hangulLBase + sIdx/hangulNCount
			v := hangulVBase + (sIdx%hangulNCount)/hangulTCount
			t := hangulTBase + sIdx%hangulTCount
			buf = append(buf, l, v)
			if t != hangulTBase {
				buf = append(buf, t)
			}
			continue
		}
		if seq, ok := getNFKD(r); ok {
			buf = append(buf, seq...)
		} else {
			buf = append(buf, r)
		}
	}

	// 2. Canonical ordering of combining marks by CCC (stable insertion sort)
	for i := 1; i < len(buf); i++ {
		ci := getCCC(buf[i])
		if ci == 0 {
			continue
		}
		j := i
		for j > 0 {
			cj := getCCC(buf[j-1])
			if cj <= ci {
				break
			}
			buf[j-1], buf[j] = buf[j], buf[j-1]
			j--
		}
	}

	// 3. Canonical composition (UAX #15 §1.3)
	if len(buf) == 0 {
		return ""
	}
	starterIdx := 0
	lastCCC := getCCC(buf[0])
	if lastCCC != 0 {
		lastCCC = 255
	}
	outLen := 1

	for i := 1; i < len(buf); i++ {
		ch := buf[i]
		chCCC := getCCC(ch)
		starter := buf[starterIdx]

		composed := false
		if lastCCC == 0 || lastCCC < chCCC {
			// Algorithmic Hangul L+V -> LV and LV+T -> LVT
			if starter >= hangulLBase && starter < hangulLBase+hangulLCount &&
				ch >= hangulVBase && ch < hangulVBase+hangulVCount {
				lIdx := starter - hangulLBase
				vIdx := ch - hangulVBase
				buf[starterIdx] = hangulSBase + (lIdx*hangulVCount+vIdx)*hangulTCount
				composed = true
			} else if starter >= hangulSBase && starter < hangulSBase+hangulSCount &&
				(starter-hangulSBase)%hangulTCount == 0 &&
				ch > hangulTBase && ch < hangulTBase+hangulTCount {
				buf[starterIdx] = starter + (ch - hangulTBase)
				composed = true
			} else if comp, ok := compMap[compKey{a: starter, b: ch}]; ok {
				buf[starterIdx] = comp
				composed = true
			}
		}

		if composed {
			continue
		}

		if chCCC == 0 {
			starterIdx = outLen
			lastCCC = 0
		} else {
			lastCCC = chCCC
		}
		buf[outLen] = ch
		outLen++
	}

	return string(buf[:outLen])
}
