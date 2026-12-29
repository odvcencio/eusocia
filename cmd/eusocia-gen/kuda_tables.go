// The same generated grammar drives the Go and native Kuda frontends.
// This build-time encoder follows Kuda's kudac/gtsv3_test.go GTSV3RAW v1
// format (M31 Labs / Odvcencio, MIT). No Go code is linked into the parser.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	gts "github.com/odvcencio/gotreesitter"
	"sort"
)

func encodeGTSV3Raw(lang *gts.Language) ([]byte, error) {
	if lang == nil {
		return nil, fmt.Errorf("nil language")
	}
	if lang.StateCount > 2048 || lang.SymbolCount > 512 {
		return nil, fmt.Errorf("grammar exceeds GTSV3 limits: %d states, %d symbols", lang.StateCount, lang.SymbolCount)
	}
	symCount := int(lang.SymbolCount)
	stateCount := int(lang.StateCount)
	largeCount := int(lang.LargeStateCount)
	if len(lang.ParseTable) < largeCount {
		largeCount = len(lang.ParseTable)
	}

	// Build symbol metadata & extra nonterminals.
	symMeta := make([]byte, symCount)
	for i := 0; i < symCount && i < len(lang.SymbolMetadata); i++ {
		m := lang.SymbolMetadata[i]
		var fl byte
		if m.Visible {
			fl |= 1
		}
		if m.Named {
			fl |= 2
		}
		if m.Supertype {
			fl |= 4
		}
		if m.GeneratedRepeatAux {
			fl |= 8
		}
		symMeta[i] = fl
	}
	extraNT := make([]byte, symCount)
	for _, ae := range lang.ParseActions {
		for _, a := range ae.Actions {
			if a.Extra && int(a.Symbol) < symCount {
				extraNT[a.Symbol] = 1
			}
		}
	}

	// Immediate tokens.
	immTok := make([]byte, len(lang.ImmediateTokens))
	for i, v := range lang.ImmediateTokens {
		if v {
			immTok[i] = 1
		}
	}

	// Lex modes (8 bytes each).
	lexModesBuf := make([]byte, len(lang.LexModes)*8)
	for i, lm := range lang.LexModes {
		off := i * 8
		ls := lm.LexStateIndex()
		var fl uint16
		if lm.LexState == 0xFFFF || ls == ^uint32(0) {
			fl |= 1
			ls = 0
		}
		aws := lm.AfterWhitespaceLexStateIndex()
		if aws == ^uint32(0) {
			aws = 0
		}
		binary.LittleEndian.PutUint16(lexModesBuf[off:], uint16(ls))
		binary.LittleEndian.PutUint16(lexModesBuf[off+2:], uint16(aws))
		binary.LittleEndian.PutUint16(lexModesBuf[off+4:], lm.ReservedWordSetID)
		binary.LittleEndian.PutUint16(lexModesBuf[off+6:], fl)
	}

	encodeLexDFA := func(states []gts.LexState, checkEndBeforeEOF bool) ([]byte, []byte, []byte, int, error) {
		var flatTrans []gts.LexTransition
		statesBuf := make([]byte, len(states)*16)
		asciiBuf := make([]byte, len(states)*128*2)
		for i, st := range states {
			trStart := uint32(len(flatTrans))
			flatTrans = append(flatTrans, st.Transitions...)
			off := i * 16
			binary.LittleEndian.PutUint32(statesBuf[off:], trStart)
			binary.LittleEndian.PutUint16(statesBuf[off+4:], uint16(len(st.Transitions)))
			binary.LittleEndian.PutUint16(statesBuf[off+6:], uint16(st.AcceptToken))
			binary.LittleEndian.PutUint16(statesBuf[off+8:], uint16(int16(st.AcceptPriority)))
			defSt := int16(-1)
			if st.Default >= 0 {
				defSt = int16(st.Default)
			}
			eofSt := int16(-1)
			if st.EOF >= 0 {
				eofSt = int16(st.EOF)
			}
			binary.LittleEndian.PutUint16(statesBuf[off+10:], uint16(defSt))
			binary.LittleEndian.PutUint16(statesBuf[off+12:], uint16(eofSt))
			var fl byte
			if st.Skip {
				fl |= 1
			}
			if st.AcceptEOF {
				fl |= 2
			}
			if checkEndBeforeEOF && lang.LexerStateAcceptsEndBeforeEOF(i) {
				fl |= 4
			}
			statesBuf[off+14] = fl

			// ASCII 0..127 fast path.
			rowOff := i * 128 * 2
			for c := 0; c < 128; c++ {
				binary.LittleEndian.PutUint16(asciiBuf[rowOff+c*2:], 0x7fff)
			}
			filled := make([]bool, 128)
			for _, tr := range st.Transitions {
				if tr.Hi < 0 || tr.Lo >= 128 {
					continue
				}
				lo, hi := tr.Lo, tr.Hi
				if lo < 0 {
					lo = 0
				}
				if hi > 127 {
					hi = 127
				}
				if tr.NextState < 0 || tr.NextState >= 0x7fff {
					return nil, nil, nil, 0, fmt.Errorf("lex next state %d out of range", tr.NextState)
				}
				v := uint16(tr.NextState)
				if tr.Skip {
					v |= 0x8000
				}
				for c := lo; c <= hi; c++ {
					if !filled[c] {
						filled[c] = true
						binary.LittleEndian.PutUint16(asciiBuf[rowOff+int(c)*2:], v)
					}
				}
			}
		}
		transBuf := make([]byte, len(flatTrans)*12)
		for i, tr := range flatTrans {
			off := i * 12
			binary.LittleEndian.PutUint32(transBuf[off:], uint32(tr.Lo))
			binary.LittleEndian.PutUint32(transBuf[off+4:], uint32(tr.Hi))
			binary.LittleEndian.PutUint16(transBuf[off+8:], uint16(tr.NextState))
			if tr.Skip {
				transBuf[off+10] = 1
			}
		}
		return statesBuf, transBuf, asciiBuf, len(flatTrans), nil
	}

	lexStatesBuf, lexTransBuf, lexAsciiBuf, lexTransCount, err := encodeLexDFA(lang.LexStates, true)
	if err != nil {
		return nil, err
	}
	kwStatesBuf, kwTransBuf, kwAsciiBuf, kwTransCount, err := encodeLexDFA(lang.KeywordLexStates, false)
	if err != nil {
		return nil, err
	}

	// Parse actions (entry = 8 B, action = 12 B).
	actEntriesBuf := make([]byte, len(lang.ParseActions)*8)
	var flatActions []gts.ParseAction
	for i, ae := range lang.ParseActions {
		off := i * 8
		binary.LittleEndian.PutUint32(actEntriesBuf[off:], uint32(len(flatActions)))
		binary.LittleEndian.PutUint16(actEntriesBuf[off+4:], uint16(len(ae.Actions)))
		if ae.Reusable {
			actEntriesBuf[off+6] = 1
		}
		flatActions = append(flatActions, ae.Actions...)
	}
	actionsBuf := make([]byte, len(flatActions)*12)
	for i, a := range flatActions {
		off := i * 12
		switch a.Type {
		case gts.ParseActionShift:
			actionsBuf[off] = 1
		case gts.ParseActionReduce:
			actionsBuf[off] = 2
		case gts.ParseActionAccept:
			actionsBuf[off] = 3
		case gts.ParseActionRecover:
			actionsBuf[off] = 4
		default:
			return nil, fmt.Errorf("unknown parse action type %d", a.Type)
		}
		if a.Extra {
			actionsBuf[off+1] = 1
		}
		actionsBuf[off+2] = a.ChildCount
		if a.Repetition {
			actionsBuf[off+3] = 1
		}
		binary.LittleEndian.PutUint16(actionsBuf[off+4:], uint16(a.Symbol))
		binary.LittleEndian.PutUint16(actionsBuf[off+6:], uint16(a.State))
		binary.LittleEndian.PutUint16(actionsBuf[off+8:], a.ProductionID)
		binary.LittleEndian.PutUint16(actionsBuf[off+10:], uint16(int16(a.DynamicPrecedence)))
	}

	// Large dense table.
	largeBuf := make([]byte, largeCount*symCount*2)
	for s := 0; s < largeCount; s++ {
		row := lang.ParseTable[s]
		for sym := 0; sym < symCount && sym < len(row); sym++ {
			binary.LittleEndian.PutUint16(largeBuf[(s*symCount+sym)*2:], row[sym])
		}
	}

	// Small parse table & map.
	smallTblBuf := make([]byte, len(lang.SmallParseTable)*2)
	for i, v := range lang.SmallParseTable {
		binary.LittleEndian.PutUint16(smallTblBuf[i*2:], v)
	}
	smallMapBuf := make([]byte, len(lang.SmallParseTableMap)*4)
	for i, v := range lang.SmallParseTableMap {
		binary.LittleEndian.PutUint32(smallMapBuf[i*4:], v)
	}

	// Large state gotos sorted by (state, sym).
	type gotoKV struct {
		state  uint32
		sym    uint16
		target uint32
	}
	var gotos []gotoKV
	for key, tgt := range lang.LargeStateGotos {
		gotos = append(gotos, gotoKV{state: uint32(key >> 32), sym: uint16(key), target: uint32(tgt)})
	}
	sort.Slice(gotos, func(i, j int) bool {
		if gotos[i].state != gotos[j].state {
			return gotos[i].state < gotos[j].state
		}
		return gotos[i].sym < gotos[j].sym
	})
	gotoBuf := make([]byte, len(gotos)*12)
	for i, g := range gotos {
		off := i * 12
		binary.LittleEndian.PutUint32(gotoBuf[off:], g.state)
		binary.LittleEndian.PutUint16(gotoBuf[off+4:], g.sym)
		binary.LittleEndian.PutUint32(gotoBuf[off+8:], g.target)
	}

	// Reserved words.
	resBuf := make([]byte, len(lang.ReservedWords)*2)
	for i, w := range lang.ReservedWords {
		binary.LittleEndian.PutUint16(resBuf[i*2:], uint16(w))
	}

	// Alias sequences.
	aliasSlicesBuf := make([]byte, len(lang.AliasSequences)*8)
	var aliasFlat []uint16
	for i, seq := range lang.AliasSequences {
		off := i * 8
		binary.LittleEndian.PutUint32(aliasSlicesBuf[off:], uint32(len(aliasFlat)))
		binary.LittleEndian.PutUint32(aliasSlicesBuf[off+4:], uint32(len(seq)))
		for _, sym := range seq {
			aliasFlat = append(aliasFlat, uint16(sym))
		}
	}
	aliasEntriesBuf := make([]byte, len(aliasFlat)*2)
	for i, v := range aliasFlat {
		binary.LittleEndian.PutUint16(aliasEntriesBuf[i*2:], v)
	}

	// Symbol name table.
	symOffsBuf := make([]byte, symCount*8)
	var symNamesBuf bytes.Buffer
	for i := 0; i < symCount; i++ {
		name := ""
		if i < len(lang.SymbolNames) {
			name = lang.SymbolNames[i]
		}
		off := uint32(symNamesBuf.Len())
		symNamesBuf.WriteString(name)
		binary.LittleEndian.PutUint32(symOffsBuf[i*8:], off)
		binary.LittleEndian.PutUint32(symOffsBuf[i*8+4:], uint32(len(name)))
	}

	sections := [][]byte{
		symMeta, extraNT, immTok, lexModesBuf,
		lexStatesBuf, lexTransBuf, lexAsciiBuf,
		kwStatesBuf, kwTransBuf, kwAsciiBuf,
		actEntriesBuf, actionsBuf, largeBuf, smallTblBuf,
		smallMapBuf, gotoBuf, resBuf, aliasSlicesBuf,
		aliasEntriesBuf, symOffsBuf, symNamesBuf.Bytes(),
	}
	// 112-byte header + 21 section descriptors (168 bytes) = 280 bytes.
	hdrSize := 112 + len(sections)*8
	out := make([]byte, hdrSize)
	copy(out[0:8], "GTSV3RAW")
	binary.LittleEndian.PutUint32(out[8:], 1)
	binary.LittleEndian.PutUint32(out[12:], 0)
	binary.LittleEndian.PutUint32(out[16:], uint32(symCount))
	binary.LittleEndian.PutUint32(out[20:], uint32(lang.TokenCount))
	binary.LittleEndian.PutUint32(out[24:], uint32(stateCount))
	binary.LittleEndian.PutUint32(out[28:], uint32(largeCount))
	binary.LittleEndian.PutUint32(out[32:], uint32(lang.InitialState))
	binary.LittleEndian.PutUint32(out[36:], uint32(lang.KeywordCaptureToken))
	binary.LittleEndian.PutUint32(out[40:], uint32(lang.MaxReservedWordSetSize))
	binary.LittleEndian.PutUint32(out[44:], uint32(len(lang.LexModes)))
	binary.LittleEndian.PutUint32(out[48:], uint32(len(lang.LexStates)))
	binary.LittleEndian.PutUint32(out[52:], uint32(lexTransCount))
	binary.LittleEndian.PutUint32(out[56:], uint32(len(lang.KeywordLexStates)))
	binary.LittleEndian.PutUint32(out[60:], uint32(kwTransCount))
	binary.LittleEndian.PutUint32(out[64:], uint32(len(lang.ParseActions)))
	binary.LittleEndian.PutUint32(out[68:], uint32(len(flatActions)))
	binary.LittleEndian.PutUint32(out[72:], uint32(len(lang.SmallParseTable)))
	binary.LittleEndian.PutUint32(out[76:], uint32(len(lang.SmallParseTableMap)))
	binary.LittleEndian.PutUint32(out[80:], uint32(len(gotos)))
	binary.LittleEndian.PutUint32(out[84:], uint32(len(immTok)))
	binary.LittleEndian.PutUint32(out[88:], uint32(len(extraNT)))
	binary.LittleEndian.PutUint32(out[92:], uint32(len(lang.ReservedWords)))
	binary.LittleEndian.PutUint32(out[96:], uint32(len(lang.AliasSequences)))
	binary.LittleEndian.PutUint32(out[100:], uint32(len(aliasFlat)))
	binary.LittleEndian.PutUint32(out[104:], uint32(symNamesBuf.Len()))

	for i, sec := range sections {
		for len(out)%8 != 0 {
			out = append(out, 0)
		}
		off := uint32(len(out))
		out = append(out, sec...)
		binary.LittleEndian.PutUint32(out[112+i*8:], off)
		binary.LittleEndian.PutUint32(out[112+i*8+4:], uint32(len(sec)))
	}
	return out, nil
}

// Use a byte literal so the executable never needs a companion grammar
// file or a search path for parse tables.
func grammarSource(tables []byte) []byte {
	const hex = "0123456789abcdef"
	var src bytes.Buffer
	src.Grow(4*len(tables) + 80)
	src.WriteString("pkg kudac\n\nfunc eusocia_grammar() -> []u8 {\n    return b\"")
	for _, b := range tables {
		src.WriteString("\\x")
		src.WriteByte(hex[b>>4])
		src.WriteByte(hex[b&15])
	}
	src.WriteString("\"\n}\n")
	return src.Bytes()
}
