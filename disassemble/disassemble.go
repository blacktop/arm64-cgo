package disassemble

//go:generate stringer -type=returnCode -output return_string.go

/*
#cgo CFLAGS: -I${SRCDIR}

// These functions use the pointers they are given only during the call: they
// have no writable globals, Instruction holds no pointers, and nothing they
// reach calls into Go. Recheck that before changing the C code behind them.
#cgo noescape disassemble
#cgo nocallback disassemble
#cgo noescape decompose_disassemble
#cgo nocallback decompose_disassemble
#cgo noescape aarch64_decompose_zeroed
#cgo nocallback aarch64_decompose_zeroed
#cgo noescape aarch64_decompose_batch
#cgo nocallback aarch64_decompose_batch

#include <stdlib.h>
#include <string.h>

#include "decode.h"
#include "format.h"

static inline int aarch64_decompose_zeroed(
	uint32_t instrValue, Instruction *instr, uint64_t addr)
{
	memset(instr, 0, sizeof(*instr));
	return aarch64_decompose(instrValue, instr, addr);
}

int disassemble(uint64_t addr, uint32_t instrValue, int len, char *result)
{
	Instruction instr;
	int rc = aarch64_decompose_zeroed(instrValue, &instr, addr);
	if(rc != DECODE_STATUS_OK)
		return rc;

	return aarch64_disassemble(&instr, result, 1024);
}

// Decodes once into instr and formats the text from it. Returns a
// DECODE_STATUS_* (<= 0) if decoding fails, else the FailureCode (>= 0)
// from formatting.
int decompose_disassemble(uint64_t addr, uint32_t instrValue,
	Instruction *instr, char *result)
{
	int rc = aarch64_decompose_zeroed(instrValue, instr, addr);
	if (rc != DECODE_STATUS_OK)
		return rc;
	return aarch64_disassemble(instr, result, 1024);
}

// Decodes every word, recording each aarch64_decompose return code
// (DECODE_STATUS_*, -9..0) in status.
void aarch64_decompose_batch(
	uint32_t *words, uint64_t *addrs,
	Instruction *out, int8_t *status, int count)
{
	for (int i = 0; i < count; i++) {
		status[i] = (int8_t)aarch64_decompose_zeroed(words[i], &out[i], addrs[i]);
	}
}

int aarch64_decompose(uint32_t instructionValue, Instruction *instr, uint64_t address);
int aarch64_disassemble(Instruction *instruction, char *buf, size_t buf_sz);
*/
import "C"
import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"unsafe"
)

var errBatchLenMismatch = errors.New(
	"DecomposeBatch: addrs, words, and out must have equal length",
)

var errBatchStatusLenMismatch = errors.New(
	"DecomposeBatchStatus: addrs, words, out, and status must have equal length",
)

var errBatchTooLarge = errors.New(
	"DecomposeBatch: batch length exceeds the C int range",
)

// DecodeStatus is the decoder's result for one instruction of a batch.
type DecodeStatus int8

// OK reports whether the instruction decoded successfully.
func (s DecodeStatus) OK() bool { return returnCode(s) == SUCCESS_OK }

// String names the status, e.g. "DECODE_STATUS_UNDEFINED".
func (s DecodeStatus) String() string { return returnCode(s).String() }

// Err returns nil for a successful decode, or the error DecomposeInto
// returns when it fails to decode word.
func (s DecodeStatus) Err(word uint32) error {
	if s.OK() {
		return nil
	}
	return decomposeError(word, returnCode(s))
}

// checkBatchLen rejects batches whose length does not fit the C int count.
func checkBatchLen(n int) error {
	if n > math.MaxInt32 {
		return errBatchTooLarge
	}
	return nil
}

func decomposeError(instrValue uint32, rc returnCode) error {
	return fmt.Errorf(
		"failed to decompose instruction %#x: %s",
		instrValue, rc.String(),
	)
}

// decodeTextError describes a decompose_disassemble failure: rc is negative
// if decoding failed and positive if formatting did.
func decodeTextError(instrValue uint32, rc returnCode) error {
	if rc < 0 {
		return decomposeError(instrValue, rc)
	}
	return fmt.Errorf(
		"failed to disassemble instruction %#x: %s",
		instrValue, rc.String(),
	)
}

const (
	MAX_REGISTERS = 5
	MAX_NAME      = 16
	MAX_OPERANDS  = 5
)

type arrangementSpec uint32

/* these are used in lookup tables elsewhere, modify with caution */
const (
	ARRSPEC_NONE arrangementSpec = 0

	ARRSPEC_FULL = 1 /* 128-bit v-reg unsplit, eg: REG_V0_Q0 */

	/* 128 bit v-reg considered as... */
	ARRSPEC_2DOUBLES = 2 /* (.2d) two 64-bit double-precision: REG_V0_D1, REG_V0_D0 */
	ARRSPEC_4SINGLES = 3 /* (.4s) four 32-bit single-precision: REG_V0_S3, REG_V0_S2, REG_V0_S1, REG_V0_S0 */
	ARRSPEC_8HALVES  = 4 /* (.8h) eight 16-bit half-precision: REG_V0_H7, REG_V0_H6, (..., REG_V0_H0 */
	ARRSPEC_16BYTES  = 5 /* (.16b) sixteen 8-bit values: REG_V0_B15, REG_V0_B14, (..., REG_V0_B01 */

	/* low 64-bit of v-reg considered as... */
	ARRSPEC_1DOUBLE  = 6 /* (.d) one 64-bit double-precision: REG_V0_D0 */
	ARRSPEC_2SINGLES = 7 /* (.2s) two 32-bit single-precision: REG_V0_S1, REG_V0_S0 */
	ARRSPEC_4HALVES  = 8 /* (.4h) four 16-bit half-precision: REG_V0_H3, REG_V0_H2, REG_V0_H1, REG_V0_H0 */
	ARRSPEC_8BYTES   = 9 /* (.8b) eight 8-bit values: REG_V0_B7, REG_V0_B6, (..., REG_V0_B0 */

	/* low 32-bit of v-reg considered as... */
	ARRSPEC_1SINGLE = 10 /* (.s) one 32-bit single-precision: REG_V0_S0 */
	ARRSPEC_2HALVES = 11 /* (.2h) two 16-bit half-precision: REG_V0_H1, REG_V0_H0 */
	ARRSPEC_4BYTES  = 12 /* (.4b) four 8-bit values: REG_V0_B3, REG_V0_B2, REG_V0_B1, REG_V0_B0 */

	/* low 16-bit of v-reg considered as... */
	ARRSPEC_1HALF = 13 /* (.h) one 16-bit half-precision: REG_V0_H0 */

	/* low 8-bit of v-reg considered as... */
	ARRSPEC_1BYTE = 14 /* (.b) one 8-bit byte: REG_V0_B0 */
)

func (a arrangementSpec) String() string {
	switch a {
	case ARRSPEC_NONE:
		return ""
	case ARRSPEC_FULL:
		return "FULL"
	case ARRSPEC_2DOUBLES:
		return "2DOUBLES"
	case ARRSPEC_4SINGLES:
		return "4SINGLES"
	case ARRSPEC_8HALVES:
		return "8HALVES"
	case ARRSPEC_16BYTES:
		return "16BYTES"
	case ARRSPEC_1DOUBLE:
		return "1DOUBLE"
	case ARRSPEC_2SINGLES:
		return "2SINGLES"
	case ARRSPEC_4HALVES:
		return "4HALVES"
	case ARRSPEC_8BYTES:
		return "8BYTES"
	case ARRSPEC_1SINGLE:
		return "1SINGLE"
	case ARRSPEC_2HALVES:
		return "2HALVES"
	case ARRSPEC_4BYTES:
		return "4BYTES"
	case ARRSPEC_1HALF:
		return "1HALF"
	case ARRSPEC_1BYTE:
		return "1BYTE"
	default:
		return fmt.Sprintf("arrangementSpec(%d)", a)
	}
}

type sliceType int32

const (
	SLICE_NONE       sliceType = -1
	SLICE_HORIZONTAL sliceType = 0 /* same values as read from fields32 */
	SLICE_VERTICAL   sliceType = 1
)

func (s sliceType) String() string {
	switch s {
	case SLICE_NONE:
		return ""
	case SLICE_HORIZONTAL:
		return "HORIZONTAL"
	case SLICE_VERTICAL:
		return "VERTICAL"
	default:
		return fmt.Sprintf("sliceType(%d)", s)
	}
}

type operandClass uint32

const (
	NONE operandClass = iota
	IMM32
	IMM64
	FIMM32
	STR_IMM
	REG
	MULTI_REG
	SYS_REG
	MEM_REG
	MEM_PRE_IDX
	MEM_POST_IDX
	MEM_OFFSET
	MEM_EXTENDED
	SME_TILE
	INDEXED_ELEMENT // <Pn>.<T>[<Wm>{, #<imm>}]    p12.d[w15, #15]
	ACCUM_ARRAY     // ZA[<Wv>, #<imm>]            ZA[w13, #8]
	LABEL
	CONDITION
	NAME
	IMPLEMENTATION_SPECIFIC
)

func (o operandClass) String() string {
	switch o {
	case NONE:
		return ""
	case IMM32:
		return "IMM32"
	case IMM64:
		return "IMM64"
	case FIMM32:
		return "FIMM32"
	case STR_IMM:
		return "STR_IMM"
	case REG:
		return "REG"
	case MULTI_REG:
		return "MULTI_REG"
	case SYS_REG:
		return "SYS_REG"
	case MEM_REG:
		return "MEM_REG"
	case MEM_PRE_IDX:
		return "MEM_PRE_IDX"
	case MEM_POST_IDX:
		return "MEM_POST_IDX"
	case MEM_OFFSET:
		return "MEM_OFFSET"
	case MEM_EXTENDED:
		return "MEM_EXTENDED"
	case SME_TILE:
		return "SME_TILE"
	case INDEXED_ELEMENT:
		return "INDEXED_ELEMENT"
	case ACCUM_ARRAY:
		return "ACCUM_ARRAY"
	case LABEL:
		return "LABEL"
	case CONDITION:
		return "CONDITION"
	case NAME:
		return "NAME"
	case IMPLEMENTATION_SPECIFIC:
		return "IMPLEMENTATION_SPECIFIC"
	default:
		return fmt.Sprintf("operandClass(%d)", o)
	}
}

type condition uint32

const (
	COND_EQ condition = iota
	COND_NE
	COND_CS
	COND_CC
	COND_MI
	COND_PL
	COND_VS
	COND_VC
	COND_HI
	COND_LS
	COND_GE
	COND_LT
	COND_GT
	COND_LE
	COND_AL
	COND_NV
	END_CONDITION
)

func (c condition) String(o operandClass) string {
	switch c {
	case COND_EQ:
		if o == CONDITION {
			return "EQ"
		}
		return ""
	case COND_NE:
		return "NE"
	case COND_CS:
		return "CS"
	case COND_CC:
		return "CC"
	case COND_MI:
		return "MI"
	case COND_PL:
		return "PL"
	case COND_VS:
		return "VS"
	case COND_VC:
		return "VC"
	case COND_HI:
		return "HI"
	case COND_LS:
		return "LS"
	case COND_GE:
		return "GE"
	case COND_LT:
		return "LT"
	case COND_GT:
		return "GT"
	case COND_LE:
		return "LE"
	case COND_AL:
		return "AL"
	case COND_NV:
		return "NV"
	case END_CONDITION:
		return "END_CONDITION"
	default:
		return fmt.Sprintf("condition(%d)", c)
	}
}

type shiftType uint32

const (
	SHIFT_TYPE_NONE shiftType = iota
	SHIFT_TYPE_LSL
	SHIFT_TYPE_LSR
	SHIFT_TYPE_ASR
	SHIFT_TYPE_ROR
	SHIFT_TYPE_UXTW
	SHIFT_TYPE_SXTW
	SHIFT_TYPE_SXTX
	SHIFT_TYPE_UXTX
	SHIFT_TYPE_SXTB
	SHIFT_TYPE_SXTH
	SHIFT_TYPE_UXTH
	SHIFT_TYPE_UXTB
	SHIFT_TYPE_MSL
	SHIFT_TYPE_END
)

func (s shiftType) String() string {
	switch s {
	case SHIFT_TYPE_NONE:
		return ""
	case SHIFT_TYPE_LSL:
		return "LSL"
	case SHIFT_TYPE_LSR:
		return "LSR"
	case SHIFT_TYPE_ASR:
		return "ASR"
	case SHIFT_TYPE_ROR:
		return "ROR"
	case SHIFT_TYPE_UXTW:
		return "UXTW"
	case SHIFT_TYPE_SXTW:
		return "SXTW"
	case SHIFT_TYPE_SXTX:
		return "SXTX"
	case SHIFT_TYPE_UXTX:
		return "UXTX"
	case SHIFT_TYPE_SXTB:
		return "SXTB"
	case SHIFT_TYPE_SXTH:
		return "SXTH"
	case SHIFT_TYPE_UXTH:
		return "UXTH"
	case SHIFT_TYPE_UXTB:
		return "UXTB"
	case SHIFT_TYPE_MSL:
		return "MSL"
	case SHIFT_TYPE_END:
		return "END"
	default:
		return fmt.Sprintf("shiftType(%d)", s)
	}
}

type returnCode int

// decode return values
const (
	DECODE_STATUS_ERROR_OPERANDS     returnCode = -9
	DECODE_STATUS_ASSERT_FAILED      returnCode = -8 // failed an assert
	DECODE_STATUS_UNREACHABLE        returnCode = -7 // ran into pcode Unreachable()
	DECODE_STATUS_LOST               returnCode = -6 // descended past checks, ie: "SEE encoding_up_higher"
	DECODE_STATUS_END_OF_INSTRUCTION returnCode = -5 // spec decode EndOfInstruction(), instruction executes as NOP
	DECODE_STATUS_UNDEFINED          returnCode = -4 // spec says this encoding is undefined, often due to a disallowed field or a missing feature, eg: "if !HaveBF16Ext() then UNDEFINED;"
	DECODE_STATUS_UNALLOCATED        returnCode = -3 // spec says this space is unallocated, eg: UNALLOCATED_10_branch_reg
	DECODE_STATUS_UNMATCHED          returnCode = -2 // decoding logic fell through the spec's checks
	DECODE_STATUS_RESERVED           returnCode = -1 // spec says this space is reserved, eg: RESERVED_36_asisdsame
)

// FailureCode - these get returned by the disassemble_instruction() function
const (
	SUCCESS_OK returnCode = iota
	INVALID_ARGUMENTS
	FAILED_TO_DISASSEMBLE_OPERAND
	FAILED_TO_DISASSEMBLE_OPERATION
	FAILED_TO_DISASSEMBLE_REGISTER
	FAILED_TO_DECODE_INSTRUCTION
	OUTPUT_BUFFER_TOO_SMALL
	OPERAND_IS_NOT_REGISTER
	NOT_MEMORY_OPERAND
)

type Group uint32

const (
	GROUP_UNALLOCATED Group = iota
	GROUP_DATA_PROCESSING_IMM
	GROUP_BRANCH_EXCEPTION_SYSTEM
	GROUP_LOAD_STORE
	GROUP_DATA_PROCESSING_REG
	GROUP_DATA_PROCESSING_SIMD
	GROUP_DATA_PROCESSING_SIMD2
	END_GROUP
)

func (g Group) String() string {
	switch g {
	case GROUP_UNALLOCATED:
		return ""
	case GROUP_DATA_PROCESSING_IMM:
		return "DATA_PROCESSING_IMM"
	case GROUP_BRANCH_EXCEPTION_SYSTEM:
		return "BRANCH_EXCEPTION_SYSTEM"
	case GROUP_LOAD_STORE:
		return "LOAD_STORE"
	case GROUP_DATA_PROCESSING_REG:
		return "DATA_PROCESSING_REG"
	case GROUP_DATA_PROCESSING_SIMD:
		return "DATA_PROCESSING_SIMD"
	case GROUP_DATA_PROCESSING_SIMD2:
		return "DATA_PROCESSING_SIMD2"
	case END_GROUP:
		return "END_GROUP"
	default:
		return fmt.Sprintf("Group(%d)", g)
	}
}

type FlagEffect uint32

const (
	FLAGEFFECT_NONE        FlagEffect = 0 // doesn't set flags
	FLAGEFFECT_SETS        FlagEffect = 1 // sets flags, but unknown which type
	FLAGEFFECT_SETS_NORMAL FlagEffect = 2 // sets flags after normal comparison
	FLAGEFFECT_SETS_FLOAT  FlagEffect = 3 // sets flags after float comparison
)

func (f FlagEffect) String() string {
	switch f {
	case FLAGEFFECT_NONE:
		return ""
	case FLAGEFFECT_SETS:
		return "SETS"
	case FLAGEFFECT_SETS_NORMAL:
		return "SETS_NORMAL"
	case FLAGEFFECT_SETS_FLOAT:
		return "SETS_FLOAT"
	default:
		return fmt.Sprintf("FlagEffect(%d)", f)
	}
}

type implSpec []byte

func (i implSpec) GetSysReg() SystemReg {
	if len(i) != 5 {
		return SYSREG_NONE
	}
	return SystemReg(i[0])<<14 | SystemReg(i[1])<<11 | SystemReg(i[2])<<7 | SystemReg(i[3])<<3 | SystemReg(i[4])
}

// Operand is an arm64 instruction operand object
type Operand struct {
	Class     operandClass    `json:"class,omitempty"`
	ArrSpec   arrangementSpec `json:"arr_spec,omitempty"`
	Registers []Register      `json:"regs,omitempty"`

	Condition condition `json:"cond,omitempty"` // for class CONDITION

	ImplSpec implSpec `json:"impl_spec,omitempty"` // for class IMPLEMENTATION_SPECIFIC

	SysReg SystemReg `json:"sys_reg,omitempty"` // for class SYS_REG

	LaneUsed       bool      `json:"lane_used,omitempty"`
	Lane           uint32    `json:"lane,omitempty"`
	Immediate      uint64    `json:"imm,omitempty"`
	ShiftType      shiftType `json:"type,omitempty"`
	ShiftValueUsed bool      `json:"used,omitempty"`
	ShiftValue     uint32    `json:"shift,omitempty"`
	Extend         shiftType `json:"extend,omitempty"`
	SignedImm      bool      `json:"signed,omitempty"`
	PredQual       byte      `json:"pred_qual,omitempty"` // predicate register qualifier ('z' or 'm')
	MulVl          bool      `json:"mul_vl,omitempty"`    // whether MEM_OFFSET has the offset "mul vl"
	/* for class SME_TILE */
	Tile  uint16    `json:"tile,omitempty"`
	Slice sliceType `json:"slice,omitempty"`
	Name  string    `json:"name,omitempty"` // or class NAME
}

// MarshalJSON is the operand's custom JSON marshaler
func (o *Operand) MarshalJSON() ([]byte, error) {
	var regs []string
	for _, r := range o.Registers {
		regs = append(regs, r.String())
	}
	return json.Marshal(struct {
		Class          string   `json:"class,omitempty"`
		ArrSpec        string   `json:"arr_spec,omitempty"`
		Registers      []string `json:"regs,omitempty"`
		Condition      string   `json:"cond,omitempty"`      // for class CONDITION
		ImplSpec       []byte   `json:"impl_spec,omitempty"` // for class IMPLEMENTATION_SPECIFIC
		SysReg         string   `json:"sys_reg,omitempty"`   // for class SYS_REG
		LaneUsed       bool     `json:"lane_used,omitempty"`
		Lane           uint32   `json:"lane,omitempty"`
		Immediate      int64    `json:"imm,omitempty"` // TODO: is it dangerous casting this as a int64 without checking SignedImm first
		ShiftType      string   `json:"type,omitempty"`
		ShiftValueUsed bool     `json:"used,omitempty"`
		ShiftValue     uint32   `json:"shift,omitempty"`
		Extend         string   `json:"extend,omitempty"`
		SignedImm      bool     `json:"signed,omitempty"`
		PredQual       byte     `json:"pred_qual,omitempty"` // predicate register qualifier ('z' or 'm')
		MulVl          bool     `json:"mul_vl,omitempty"`    // whether MEM_OFFSET has the offset "mul vl"
		Tile           uint16   `json:"tile,omitempty"`
		Slice          string   `json:"slice,omitempty"`
		Name           string   `json:"name,omitempty"` // or class NAME
	}{
		Class:          o.Class.String(),
		ArrSpec:        o.ArrSpec.String(),
		Registers:      regs,
		Condition:      o.Condition.String(o.Class),
		ImplSpec:       o.ImplSpec,
		SysReg:         o.SysReg.String(),
		LaneUsed:       o.LaneUsed,
		Lane:           o.Lane,
		Immediate:      int64(o.Immediate),
		ShiftType:      o.ShiftType.String(),
		ShiftValueUsed: o.ShiftValueUsed,
		ShiftValue:     o.ShiftValue,
		Extend:         o.Extend.String(),
		SignedImm:      o.SignedImm,
		PredQual:       o.PredQual,
		MulVl:          o.MulVl,
		Tile:           o.Tile,
		Slice:          o.Slice.String(),
		Name:           o.Name,
	})
}

func (o *Operand) GetImmediate() uint64 {
	imm := o.Immediate
	if o.ShiftValueUsed {
		switch o.ShiftType {
		case SHIFT_TYPE_LSL:
			imm = imm << uint64(o.ShiftValue)
		case SHIFT_TYPE_LSR:
			imm = imm >> uint64(o.ShiftValue)
		case SHIFT_TYPE_MSL:
			imm = imm<<uint64(o.ShiftValue) | ^uint64(1)>>(64-o.ShiftValue)
		}
	}
	return imm
}

type Instructions []*Instruction

// Instruction is an arm64 instruction object
type Instruction struct {
	Address     uint64     `json:"addr,omitempty"`
	Raw         uint32     `json:"raw,omitempty"`
	Encoding    encoding   `json:"enc,omitempty"`
	Operation   Operation  `json:"op,omitempty"`
	Operands    []Operand  `json:"oprnds,omitempty"`
	SetFlags    FlagEffect `json:"set_flags,omitempty"`
	Disassembly string     `json:"disass,omitempty"`
}

// OpCodes returns the instruction's opcodes as a string of hex bytes
func (i *Instruction) OpCodes() string {
	return GetOpCodeByteString(i.Raw)
}

func (i *Instruction) String() string {
	return i.Disassembly
}

// MarshalJSON is the instruction's custom JSON marshaler
func (i *Instruction) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Address     uint64    `json:"addr,omitempty"`
		Raw         uint32    `json:"raw,omitempty"`
		Encoding    string    `json:"enc,omitempty"`
		Operation   string    `json:"op,omitempty"`
		Operands    []Operand `json:"oprnds,omitempty"`
		SetFlags    string    `json:"set_flags,omitempty"`
		Disassembly string    `json:"disass,omitempty"`
	}{
		Address:     i.Address,
		Raw:         i.Raw,
		Encoding:    i.Encoding.String(),
		Operation:   i.Operation.String(),
		Operands:    i.Operands,
		SetFlags:    i.SetFlags.String(),
		Disassembly: i.Disassembly,
	})
}

// GetOpCodeByteString returns the opcodes as a string of hex bytes
func GetOpCodeByteString(opcode uint32) string {
	const digits = "0123456789abcdef"
	buf := [11]byte{2: ' ', 5: ' ', 8: ' '}
	for i := 0; i < len(buf); i += 3 {
		buf[i] = digits[opcode>>4&0xf]
		buf[i+1] = digits[opcode&0xf]
		opcode >>= 8
	}
	return string(buf[:])
}

// Disassemble disassembles an instruction
func Disassemble(addr uint64, instructionValue uint32, results *[1024]byte) (string, error) {

	if rc := C.disassemble(
		C.uint64_t(addr),                   // uint64_t addr
		C.uint32_t(instructionValue),       // uint32_t instrValue
		C.int(4),                           // int len
		(*C.char)(unsafe.Pointer(results)), // char *result
	); returnCode(rc) != SUCCESS_OK {
		return "", fmt.Errorf("failed to disassemble instruction %#x: %s", instructionValue, returnCode(rc).String())
	}

	return string(cText(results)), nil
}

// cText returns the NUL-terminated text C wrote to buf. Unlike C.GoString, it
// does not make buf escape to the heap.
func cText(buf *[1024]byte) []byte {
	return buf[:bytes.IndexByte(buf[:], 0)]
}

// Decompose decomposes an instruction
func Decompose(addr uint64, instructionValue uint32, results *[1024]byte) (*Instruction, error) {
	d := singleDecoders.Get().(*Decoder)
	defer singleDecoders.Put(d)
	rc := C.decompose_disassemble(
		C.uint64_t(addr),
		C.uint32_t(instructionValue),
		&d.cInstr,
		(*C.char)(unsafe.Pointer(results)),
	)
	if returnCode(rc) != SUCCESS_OK {
		return nil, decodeTextError(instructionValue, returnCode(rc))
	}

	var inst Inst
	inst.Address = addr
	fillInst(&d.cInstr, &inst)
	i := inst.ToInstruction()
	i.Disassembly = string(cText(results))
	return i, nil
}

// GetInstructions returns an array of arm64 instruction pointers for a given start address and data blob
func GetInstructions(startAddr uint64, data []byte) (Instructions, error) {
	var results [1024]byte
	var instrValue uint32
	var intrs Instructions

	r := bytes.NewReader(data)

	for {
		err := binary.Read(r, binary.LittleEndian, &instrValue)
		if err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("failed to read 32-bit instruction value: %v", err)
		}

		if instruction, err := Decompose(startAddr, instrValue, &results); err != nil {
			return nil, err
		} else {
			intrs = append(intrs, instruction)
		}

		startAddr += uint64(binary.Size(uint32(0)))
	}

	return intrs, nil
}

// transfersControl reports whether op is a branch, return or exception return,
// after which execution does not simply continue with the next instruction.
func transfersControl(op Operation) bool {
	switch op {
	case ARM64_B, ARM64_BR, ARM64_BRAA, ARM64_BRAAZ, ARM64_BRAB, ARM64_BRABZ,
		ARM64_RET, ARM64_RETAA, ARM64_RETAB, ARM64_RETAASPPC, ARM64_RETABSPPC,
		ARM64_RETAASPPCR, ARM64_RETABSPPCR,
		ARM64_ERET, ARM64_ERETAA, ARM64_ERETAB, ARM64_DRPS, ARM64_TEXIT, ARM64_GEXIT,
		ARM64_CBZ, ARM64_CBNZ, ARM64_TBZ, ARM64_TBNZ,
		ARM64_B_AL, ARM64_B_CC, ARM64_B_CS, ARM64_B_EQ, ARM64_B_GE, ARM64_B_GT,
		ARM64_B_HI, ARM64_B_LE, ARM64_B_LS, ARM64_B_LT, ARM64_B_MI, ARM64_B_NE,
		ARM64_B_NV, ARM64_B_PL, ARM64_B_VC, ARM64_B_VS:
		return true
	default:
		return false
	}
}

func isCall(op Operation) bool {
	switch op {
	case ARM64_BL, ARM64_BLR, ARM64_BLRAA, ARM64_BLRAAZ, ARM64_BLRAB, ARM64_BLRABZ:
		return true
	default:
		return false
	}
}

// Blocks splits the instructions into blocks. A block ends after every branch,
// return and exception return (including TEXIT and GEXIT), and after a call
// unless the next instruction is a CBNZ checking the call's result.
func (intrs Instructions) Blocks() []Instructions {
	var block Instructions
	var blocks []Instructions

	for idx, i := range intrs {
		block = append(block, i)
		checksCallResult := idx+1 < len(intrs) && intrs[idx+1].Operation == ARM64_CBNZ
		if transfersControl(i.Operation) || (isCall(i.Operation) && !checksCallResult) {
			blocks = append(blocks, block)
			block = Instructions{}
		}
	}
	if len(block) > 0 {
		blocks = append(blocks, block)
	}
	return blocks
}

// GetInstructionBlock returns the block containing a given instruction
func (intrs Instructions) GetInstructionBlock(i *Instruction) (Instructions, error) {
	for _, block := range intrs.Blocks() {
		for _, ii := range block {
			if ii.Address == i.Address {
				return block, nil
			}
		}
	}
	return nil, fmt.Errorf("failed to find block for instruction: %s", i.Disassembly)
}

// GetAddressBlock returns the block containing a given instruction address
func (intrs Instructions) GetAddressBlock(addr uint64) (Instructions, error) {
	for _, block := range intrs.Blocks() {
		for _, i := range block {
			if i.Address == addr {
				return block, nil
			}
		}
	}
	return nil, fmt.Errorf("failed to find block for address: %#x", addr)
}

// fillInst copies fields from a C Instruction into an Inst with
// zero heap allocations.
func fillInst(cInstr *C.Instruction, inst *Inst) {
	inst.Raw = uint32(cInstr.insword)
	inst.Encoding = encoding(cInstr.encoding)
	inst.SetFlags = FlagEffect(cInstr.setflags)
	inst.Operation = Operation(cInstr.operation)
	inst.NumOps = 0

	for idx := 0; idx < MAX_OPERANDS; idx++ {
		cop := &cInstr.operands[idx]
		if cop.operandClass == C.OperandClass(NONE) {
			continue
		}

		op := &inst.Operands[inst.NumOps]
		// A reused Inst may hold a previous decode in this slot; fields
		// below are only written when present (registers, name bytes,
		// impl spec, tile), so start from the zero value.
		*op = Op{}
		op.Class = operandClass(cop.operandClass)
		op.ArrSpec = arrangementSpec(cop.arrSpec)
		op.Condition = condition(cop.cond)
		op.SysReg = SystemReg(cop.sysreg)
		op.LaneUsed = bool(cop.laneUsed)
		op.Lane = uint32(cop.lane)
		op.Immediate = uint64(cop.immediate)
		op.ShiftType = shiftType(cop.shiftType)
		op.ShiftValueUsed = bool(cop.shiftValueUsed)
		op.ShiftValue = uint32(cop.shiftValue)
		op.Extend = shiftType(cop.extend)
		op.SignedImm = bool(cop.signedImm)
		op.PredQual = byte(cop.pred_qual)
		op.MulVl = bool(cop.mul_vl)

		if op.Class == SME_TILE {
			op.Tile = uint16(cop.tile)
			op.Slice = sliceType(cop.slice)
		} else {
			op.Slice = SLICE_NONE
		}

		// Copy name bytes without C.GoString allocation
		op.NameLen = 0
		for k := 0; k < MAX_NAME; k++ {
			b := byte(cop.name[k])
			if b == 0 {
				break
			}
			op.Name[k] = b
			op.NameLen++
		}

		// Copy registers
		op.NumRegisters = 0
		for k := range cop.reg {
			if reg := cop.reg[k]; reg != C.Register(REG_NONE) {
				op.Registers[op.NumRegisters] = Register(reg)
				op.NumRegisters++
			}
		}

		// Copy impl spec
		op.HasImplSpec = false
		for k := range cop.implspec {
			if cop.implspec[k] != 0 {
				op.HasImplSpec = true
				break
			}
		}
		if op.HasImplSpec {
			for k := range cop.implspec {
				op.ImplSpec[k] = byte(cop.implspec[k])
			}
		}

		inst.NumOps++
	}

	// Zero trailing operand slots so reused Inst structs don't
	// carry stale data from a previous decode.
	for i := inst.NumOps; i < MAX_OPERANDS; i++ {
		inst.Operands[i] = Op{}
	}
}

// DecomposeInto decodes a single instruction into a caller-provided
// Inst. This convenience wrapper borrows a pooled Decoder.
func DecomposeInto(addr uint64, instrValue uint32, inst *Inst) error {
	d := singleDecoders.Get().(*Decoder)
	defer singleDecoders.Put(d)
	return d.DecomposeInto(addr, instrValue, inst)
}

// DecomposeInto decodes a single instruction into a caller-provided
// Inst using reusable cgo-side decode buffers.
func (d *Decoder) DecomposeInto(
	addr uint64, instrValue uint32, inst *Inst,
) error {
	rc := C.aarch64_decompose_zeroed(
		C.uint32_t(instrValue),
		&d.cInstr,
		C.uint64_t(addr),
	)
	if returnCode(rc) != SUCCESS_OK {
		return decomposeError(instrValue, returnCode(rc))
	}

	inst.Address = addr
	fillInst(&d.cInstr, inst)
	return nil
}

// DecodeText decodes word once, in a single cgo crossing, and appends its
// text to dst, returning the extended slice. If inst is not nil it receives
// the decoded instruction. The results are those of DecomposeInto followed by
// Inst.Disassemble. For a valid instruction it makes no heap allocations if dst
// has enough spare capacity for the text.
//
// On error dst is returned unchanged with a newly allocated error that names
// word and the reason. If word does not decode, inst is left untouched and the
// error is the one DecomposeInto returns; if it decodes but has no text form,
// inst is still filled in.
func (d *Decoder) DecodeText(
	dst []byte, addr uint64, word uint32, inst *Inst,
) ([]byte, error) {
	var buf [1024]byte
	rc := returnCode(C.decompose_disassemble(
		C.uint64_t(addr),
		C.uint32_t(word),
		&d.cInstr,
		(*C.char)(unsafe.Pointer(&buf)),
	))
	if rc >= SUCCESS_OK && inst != nil {
		inst.Address = addr
		fillInst(&d.cInstr, inst)
	}
	if rc != SUCCESS_OK {
		return dst, decodeTextError(word, rc)
	}
	return append(dst, cText(&buf)...), nil
}

// rangeChunkWords is how many instructions Range decodes per cgo crossing.
const rangeChunkWords = 256

// Range decodes code as contiguous little-endian instructions, the first at
// address base, and calls fn for each in order until fn returns false. One to
// three trailing bytes that do not form a whole instruction are ignored.
//
// Each inst and status is what DecomposeBatchStatus reports for that word: a
// word that fails to decode has a status that is not OK and leaves only the
// address in inst. The word itself is at code[inst.Address-base:].
//
// Range decodes in fixed-size chunks, so its memory use does not grow with
// len(code), and the instructions after the one that stopped it may already
// have been decoded. inst is reused: it is valid only until fn returns. fn may
// use d.
func (d *Decoder) Range(
	base uint64, code []byte, fn func(inst *Inst, status DecodeStatus) bool,
) {
	var (
		addrs  [rangeChunkWords]uint64
		words  [rangeChunkWords]uint32
		status [rangeChunkWords]DecodeStatus
		inst   Inst
	)
	d.ensureBatch(min(len(code)/4, rangeChunkWords))
	// Own the buffer while fn runs, so that fn can decode batches with d.
	batch := d.batch
	d.batch = nil
	defer func() { d.batch = batch }()

	for len(code) >= 4 {
		n := min(len(code)/4, rangeChunkWords)
		for i := range n {
			addrs[i] = base + uint64(i)*4
			words[i] = binary.LittleEndian.Uint32(code[i*4:])
		}
		decodeWords(addrs[:n], words[:n], batch, status[:n])
		for i := range n {
			setBatchInst(&inst, addrs[i], &batch[i], status[i])
			if !fn(&inst, status[i]) {
				return
			}
		}
		base += uint64(n) * 4
		code = code[n*4:]
	}
}

// DecomposeBatch decodes multiple instructions with a single cgo
// crossing. This convenience wrapper creates a short-lived Decoder.
// addrs, words, and out must have the same length.
func DecomposeBatch(
	addrs []uint64, words []uint32, out []Inst,
) (int, error) {
	var decoder Decoder
	return decoder.DecomposeBatch(addrs, words, out)
}

// DecomposeBatch decodes multiple instructions with a single cgo
// crossing using reusable cgo-side decode buffers. addrs, words, and
// out must have the same length. Every instruction is attempted; it
// returns the number that decoded successfully. An instruction that
// fails to decode leaves Inst{Address: addrs[i]} in out[i]. Use
// DecomposeBatchStatus to learn which instructions failed and why.
//
// Memory grows with the batch: about 1.2 KB per word, or 300 times the size
// of the code. That is 592 bytes for the caller's Inst, 584 for d's C-side
// buffer, and 13 for the address, word, and status. d keeps its share, sized
// for the largest batch it has decoded, until d itself is freed. The exception
// is a batch decoded with d inside a Range callback: a C-side buffer allocated
// for it is released when the outer Range returns and restores its own. Decode
// long runs of code in chunks, or use Range, which does so.
func (d *Decoder) DecomposeBatch(
	addrs []uint64, words []uint32, out []Inst,
) (int, error) {
	n := len(words)
	if len(addrs) != n || len(out) != n {
		return 0, errBatchLenMismatch
	}
	if cap(d.status) < n {
		d.status = make([]DecodeStatus, n)
	}
	return d.decomposeBatch(addrs, words, out, d.status[:n])
}

// DecomposeBatchStatus decodes multiple instructions with a single cgo
// crossing. This convenience wrapper creates a short-lived Decoder.
// addrs, words, out, and status must have the same length.
func DecomposeBatchStatus(
	addrs []uint64, words []uint32, out []Inst, status []DecodeStatus,
) (int, error) {
	var decoder Decoder
	return decoder.DecomposeBatchStatus(addrs, words, out, status)
}

// DecomposeBatchStatus decodes multiple instructions with a single cgo
// crossing, recording each instruction's decoder status in status: the
// same result DecomposeInto reports for that word alone. Every
// instruction is attempted; it returns the number that decoded
// successfully. A failed instruction leaves Inst{Address: addrs[i]} in
// out[i], never a partial decode. addrs, words, out, and status must
// have the same length. Its memory use is that of DecomposeBatch.
func (d *Decoder) DecomposeBatchStatus(
	addrs []uint64, words []uint32, out []Inst, status []DecodeStatus,
) (int, error) {
	n := len(words)
	if len(addrs) != n || len(out) != n || len(status) != n {
		return 0, errBatchStatusLenMismatch
	}
	return d.decomposeBatch(addrs, words, out, status)
}

// decomposeBatch decodes words with slices of equal length.
func (d *Decoder) decomposeBatch(
	addrs []uint64, words []uint32, out []Inst, status []DecodeStatus,
) (int, error) {
	n := len(words)
	if n == 0 {
		return 0, nil
	}
	if err := checkBatchLen(n); err != nil {
		return 0, err
	}

	d.ensureBatch(n)

	decodeWords(addrs, words, d.batch, status)

	decoded := 0
	for idx := range n {
		setBatchInst(&out[idx], addrs[idx], &d.batch[idx], status[idx])
		if status[idx].OK() {
			decoded++
		}
	}
	return decoded, nil
}

// decodeWords decodes words into batch and status in one cgo crossing. words
// must not be empty, and the other slices must be at least as long.
func decodeWords(
	addrs []uint64, words []uint32, batch []C.Instruction, status []DecodeStatus,
) {
	C.aarch64_decompose_batch(
		(*C.uint32_t)(unsafe.Pointer(&words[0])),
		(*C.uint64_t)(unsafe.Pointer(&addrs[0])),
		&batch[0],
		(*C.int8_t)(unsafe.Pointer(&status[0])),
		C.int(len(words)),
	)
}

// setBatchInst sets inst from one result of decodeWords. A failed decode
// leaves only the address, never a partial decode.
func setBatchInst(
	inst *Inst, addr uint64, cInstr *C.Instruction, status DecodeStatus,
) {
	if !status.OK() {
		*inst = Inst{Address: addr}
		return
	}
	inst.Address = addr
	fillInst(cInstr, inst)
}
