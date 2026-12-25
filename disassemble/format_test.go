package disassemble_test

import (
	"testing"

	"github.com/blacktop/arm64-cgo/disassemble"
)

const indexedElementHarness = `
#include <stdio.h>
#include <string.h>

#include "decode.h"
#include "format.h"

int main(void)
{
	Instruction instr = {0};
	char buf[1024];

	instr.operation = ARM64_PSEL;
	instr.operands[0].operandClass = INDEXED_ELEMENT;
	instr.operands[0].reg[0] = REG_P2;
	instr.operands[0].reg[1] = REG_W12;
	instr.operands[0].arrSpec = ARRSPEC_1BYTE;
	int rc = aarch64_disassemble(&instr, buf, sizeof(buf));
	if (rc == 0 && strcmp(buf, "psel\tp2.b[w12]") == 0)
		return 0;
	printf("rc = %d, text = %s\n", rc, buf);
	return 1;
}
`

// With a zero immediate the offset text must be empty, not leftover stack bytes.
func TestIndexedElementZeroImmediateIsInitialized(t *testing.T) {
	runCHarness(t, indexedElementHarness,
		"format.c", "operations.c", "regs.c", "sysregs_gen.c", "sysregs_fmt_gen.c")
}

func TestPSELIndexedElement(t *testing.T) {
	tests := []struct {
		opcode uint32
		want   string
	}{
		{0x25244000, "psel\tp0, p0, p0.b[w12]"},
		{0x25644443, "psel\tp3, p1, p2.b[w12, #4]"},
		{0x25284443, "psel\tp3, p1, p2.h[w12]"},
		{0x25314443, "psel\tp3, p1, p2.s[w13]"},
		{0x25634443, "psel\tp3, p1, p2.d[w15]"},
		{0x25e34443, "psel\tp3, p1, p2.d[w15, #1]"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			var results [1024]byte
			got, err := disassemble.Disassemble(0, tt.opcode, &results)
			if err != nil {
				t.Fatalf("Disassemble(%#08x) error = %v", tt.opcode, err)
			}
			if got != tt.want {
				t.Errorf("Disassemble(%#08x) = %q, want %q", tt.opcode, got, tt.want)
			}
		})
	}
}
