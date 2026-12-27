package disassemble

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
)

// validTextWords covers ordinary, Apple, and POE2/TEV instructions.
var validTextWords = slices.Concat(benchWords, []uint32{
	wordNop,
	0x00201000, // ldx x0 (AMX)
	0x00201420, // genter #0
	0x00201400, // gexit
	0xd4e20fe0, // tenter #0x7f, nb
	0xd6ff03e0, // texit
	0xd59207fe, // tchangef lr, #0x3f, nb
	0xd58403e1, // tchangeb x1, xzr
	0x25644443, // psel p3, p1, p2.b[w12, #4]
})

// decodeTextWords adds undecodable words to validTextWords.
var decodeTextWords = slices.Concat(validTextWords, []uint32{
	wordUndefined, wordUnallocated, wordBadOperands,
})

// textResult is what decoding one word to text produced.
type textResult struct {
	inst Inst
	text string
	err  string // "" on success
}

func newTextResult(inst Inst, text string, err error) textResult {
	if err != nil {
		return textResult{inst: inst, text: text, err: err.Error()}
	}
	return textResult{inst: inst, text: text}
}

// decodeSeparately decodes word with DecomposeInto, then Inst.Disassemble.
func decodeSeparately(addr uint64, word uint32, inst Inst) textResult {
	if err := DecomposeInto(addr, word, &inst); err != nil {
		return newTextResult(inst, "", err)
	}
	text, err := inst.Disassemble()
	return newTextResult(inst, text, err)
}

// checkDecodeText compares DecodeText with DecomposeInto, Inst.Disassemble
// and Decompose for one word.
func checkDecodeText(t *testing.T, d *Decoder, addr uint64, word uint32) {
	t.Helper()
	const prefix = "prefix: "
	stale := Inst{Address: 1, Raw: 2, NumOps: 3}
	want := decodeSeparately(addr, word, stale)

	inst := stale
	text, err := d.DecodeText([]byte(prefix), addr, word, &inst)
	rest, kept := bytes.CutPrefix(text, []byte(prefix))
	if got := newTextResult(inst, string(rest), err); !kept || got != want {
		t.Errorf("word %#08x: %q, %+v; want %+v", word, text, got, want)
	}
	if err == nil && inst.Raw != word {
		t.Errorf("word %#08x: Raw = %#08x", word, inst.Raw)
	}

	text, err = d.DecodeText(nil, addr, word, nil)
	if got := newTextResult(want.inst, string(text), err); got != want {
		t.Errorf("word %#08x, nil inst: %+v, want %+v", word, got, want)
	}
	checkDecomposeText(t, addr, word, want)
}

func checkDecomposeText(t *testing.T, addr uint64, word uint32, want textResult) {
	t.Helper()
	var results [1024]byte
	text := ""
	old, err := Decompose(addr, word, &results)
	if err == nil {
		text = old.Disassembly
	}
	if got := newTextResult(want.inst, text, err); got != want {
		t.Errorf("word %#08x: Decompose %+v, want %+v", word, got, want)
	}
}

func TestDecodeTextMatchesSeparateCalls(t *testing.T) {
	var decoder Decoder
	for _, word := range decodeTextWords {
		checkDecodeText(t, &decoder, 0x1000, word)
	}
	for i, word := range syntheticCorpus()[:1<<13] {
		checkDecodeText(t, &decoder, corpusBase+uint64(i)*4, word)
	}
	// Multiples of an odd constant spread over the whole encoding space.
	for i := range uint32(1 << 15) {
		checkDecodeText(t, &decoder, 0x1000, i*0x9e3779b1)
	}
}

// No known word decodes but fails to format, so check that mapping directly.
func TestDecodeTextError(t *testing.T) {
	for rc, want := range map[returnCode]string{
		DECODE_STATUS_UNDEFINED: "failed to decompose instruction 0x2a: " +
			"DECODE_STATUS_UNDEFINED",
		FAILED_TO_DISASSEMBLE_OPERAND: "failed to disassemble instruction 0x2a: " +
			"FAILED_TO_DISASSEMBLE_OPERAND",
	} {
		if got := decodeTextError(42, rc).Error(); got != want {
			t.Errorf("decodeTextError(42, %d) = %q, want %q", rc, got, want)
		}
	}
}

func TestDecodeTextInvalidWords(t *testing.T) {
	const prefix = "prefix: "
	stale := Inst{Address: 1, Raw: 2, NumOps: 3}
	var decoder Decoder
	for word, wantErr := range map[uint32]string{
		wordUndefined: "failed to decompose instruction 0xc858ca9: " +
			"DECODE_STATUS_UNDEFINED",
		wordUnallocated: "failed to decompose instruction 0xffffffff: " +
			"DECODE_STATUS_UNALLOCATED",
		wordBadOperands: "failed to decompose instruction 0x1918f46c: " +
			"DECODE_STATUS_ERROR_OPERANDS",
	} {
		inst := stale
		for _, out := range []*Inst{&inst, nil} {
			dst := append(make([]byte, 0, 1024), prefix...)
			text, err := decoder.DecodeText(dst, 0x1000, word, out)
			if got := fmt.Sprint(err); got != wantErr {
				t.Errorf("word %#08x: err = %s, want %s", word, got, wantErr)
			}
			if string(text) != prefix || &text[0] != &dst[0] || cap(text) != cap(dst) {
				t.Errorf("word %#08x: text = %q, want dst unchanged", word, text)
			}
		}
		if inst != stale {
			t.Errorf("word %#08x: inst = %+v, want it untouched", word, inst)
		}
	}
}

func TestDecodeTextReusesDst(t *testing.T) {
	var decoder Decoder
	var inst Inst
	dst := make([]byte, 0, 1024)
	for _, out := range []*Inst{&inst, nil} {
		allocs := testing.AllocsPerRun(100, func() {
			for _, word := range validTextWords {
				text, err := decoder.DecodeText(dst, 0x1000, word, out)
				if err != nil || len(text) == 0 || &text[0] != &dst[:1][0] {
					t.Fatalf("word %#08x: text %q, err %v", word, text, err)
				}
			}
		})
		if allocs != 0 {
			t.Errorf("nil inst %t: DecodeText allocates %v times per run, want 0",
				out == nil, allocs)
		}
	}
}

func TestInstDisassembleAllocatesOnlyTheString(t *testing.T) {
	var inst Inst
	if err := DecomposeInto(0x1000, benchWords[0], &inst); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := inst.Disassemble(); err != nil {
			t.Fatal(err)
		}
	})
	if allocs > 1 {
		t.Errorf("Inst.Disassemble allocates %v times, want at most 1", allocs)
	}
}

// rangeWords returns n words with undecodable ones spread through them.
func rangeWords(n int) []uint32 {
	words := slices.Clone(syntheticCorpus()[:n])
	for i := 5; i < n; i += 50 {
		words[i] = []uint32{wordUndefined, wordUnallocated, wordBadOperands}[i/50%3]
	}
	return words
}

func wordBytes(words []uint32) []byte {
	var code []byte
	for _, word := range words {
		code = binary.LittleEndian.AppendUint32(code, word)
	}
	return code
}

func TestRangeMatchesSingleDecodes(t *testing.T) {
	const chunk = rangeChunkWords
	var decoder Decoder
	for _, n := range []int{0, 1, chunk - 1, chunk, chunk + 1, 2 * chunk, 2*chunk + 7} {
		for trailing := range 4 {
			t.Run(fmt.Sprintf("%d words %d trailing", n, trailing), func(t *testing.T) {
				words := rangeWords(n)
				code := append(wordBytes(words), bytes.Repeat([]byte{0xff}, trailing)...)
				var out []Inst
				var status []DecodeStatus
				decoded := 0
				decoder.Range(0x2000, code, func(inst *Inst, s DecodeStatus) bool {
					out, status = append(out, *inst), append(status, s)
					if s.OK() {
						decoded++
					}
					return true
				})
				if len(out) != n {
					t.Fatalf("fn called %d times, want %d", len(out), n)
				}
				checkBatchAgainstSingles(t, decoded, batchAddrs(n), words, out, status)
			})
		}
	}
}

func TestRangeStopsWhenFnReturnsFalse(t *testing.T) {
	const chunk = rangeChunkWords
	code := wordBytes(rangeWords(3 * chunk))
	var decoder Decoder
	for _, stop := range []int{1, 6, chunk, chunk + 1, 3 * chunk} {
		calls := 0
		decoder.Range(0, code, func(*Inst, DecodeStatus) bool {
			calls++
			return calls < stop
		})
		if calls != stop {
			t.Errorf("fn called %d times, want %d", calls, stop)
		}
	}
}

// fn may decode with the Decoder that is calling it, batches included.
func TestRangeAllowsNestedDecoding(t *testing.T) {
	words := rangeWords(2 * rangeChunkWords)
	code := wordBytes(words)
	var decoder, other Decoder
	i := 0
	decoder.Range(0, code, func(inst *Inst, status DecodeStatus) bool {
		var want Inst
		err := other.DecomposeInto(uint64(i)*4, words[i], &want)
		if (err == nil) != status.OK() || (err == nil && !reflect.DeepEqual(*inst, want)) {
			t.Fatalf("word %d: %+v, %s; want %+v, %v", i, *inst, status, want, err)
		}
		nested := 0
		decoder.Range(0, code[:12], func(*Inst, DecodeStatus) bool {
			nested++
			return true
		})
		if nested != 3 {
			t.Fatalf("nested Range called fn %d times, want 3", nested)
		}
		_, _ = decoder.DecodeText(nil, 0, wordNop, nil)
		i++
		return true
	})
	if i != len(words) {
		t.Errorf("fn called %d times, want %d", i, len(words))
	}
}

func TestRangeReleasesNestedBatchBuffer(t *testing.T) {
	words := rangeWords(2 * rangeChunkWords)
	addrs, out := batchAddrs(len(words)), make([]Inst, len(words))
	var decoder Decoder
	decoder.Range(0, wordBytes([]uint32{wordNop}), func(*Inst, DecodeStatus) bool {
		if _, err := decoder.DecomposeBatch(addrs, words, out); err != nil {
			t.Fatal(err)
		}
		if got := cap(decoder.batch); got < len(words) {
			t.Errorf("Decoder holds %d batch entries in fn, want %d", got, len(words))
		}
		return true
	})
	if got := cap(decoder.batch); got != 1 {
		t.Errorf("Decoder holds %d batch entries after Range, want 1", got)
	}
}

func TestRangeMemoryIsFlat(t *testing.T) {
	code := wordBytes(syntheticCorpus())
	var decoder Decoder
	visit := func(*Inst, DecodeStatus) bool { return true }
	decoder.Range(0, code, visit)
	if got := cap(decoder.batch); got != rangeChunkWords {
		t.Errorf("Decoder holds %d batch entries, want %d", got, rangeChunkWords)
	}
	allocs := testing.AllocsPerRun(5, func() { decoder.Range(0, code, visit) })
	if allocs > 1 {
		t.Errorf("Range allocates %v times for %d bytes, want at most 1", allocs, len(code))
	}
}

func TestGetOpCodeByteString(t *testing.T) {
	words := append([]uint32{
		0, 1, 0xff, 0x100, 0x01020304, 0x04030201, 0x12345678, 0xdeadbeef,
		0x80000000, 0x00ff00ff, 0xa0b0c0d0, 0x0a0b0c0d, math.MaxUint32,
	}, syntheticCorpus()[:1024]...)
	for _, word := range words {
		want := fmt.Sprintf("% x", binary.LittleEndian.AppendUint32(nil, word))
		if got := GetOpCodeByteString(word); got != want {
			t.Errorf("GetOpCodeByteString(%#08x) = %q, want %q", word, got, want)
		}
	}
	if got := GetOpCodeByteString(0x12345678); got != "78 56 34 12" {
		t.Errorf("GetOpCodeByteString(0x12345678) = %q", got)
	}
	var sink string
	allocs := testing.AllocsPerRun(100, func() { sink = GetOpCodeByteString(wordNop) })
	if allocs > 1 {
		t.Errorf("GetOpCodeByteString allocates %v times, want at most 1", allocs)
	}
	_ = sink
}

func BenchmarkGetOpCodeByteString(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = GetOpCodeByteString(0x12345678)
	}
}

func BenchmarkCorpusDecodeText(b *testing.B) {
	runCorpora(b, func(b *testing.B, c benchCorpus) {
		var decoder Decoder
		var inst Inst
		var text []byte
		for b.Loop() {
			for i, w := range c.words {
				text, _ = decoder.DecodeText(text[:0], c.addrs[i], w, &inst)
			}
		}
	})
}

func BenchmarkCorpusRange(b *testing.B) {
	runCorpora(b, func(b *testing.B, c benchCorpus) {
		var decoder Decoder
		code := wordBytes(c.words)
		for b.Loop() {
			decoder.Range(corpusBase, code, func(*Inst, DecodeStatus) bool { return true })
		}
	})
}
