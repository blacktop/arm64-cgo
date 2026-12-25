package disassemble_test

import "testing"

const rotateRightHarness = `
#include "pcode.c"

int main(void)
{
	static const struct { uint64_t x; unsigned width, amount; uint64_t want; } tests[] = {
		{0x8000000000000001, 64, 0, 0x8000000000000001},
		{0x8000000000000001, 64, 64, 0x8000000000000001},
		{0x8000000000000001, 64, 1, 0xc000000000000000},
		{0x80000001, 32, 0, 0x80000001},
		{0x80000001, 32, 33, 0xc0000000},
		{0x100000001, 32, 0, 0x1},
		{0x1, 2, 1, 0x2},
	};
	for (unsigned i = 0; i < sizeof(tests) / sizeof(tests[0]); i++)
		if (rotate_right(tests[i].x, tests[i].width, tests[i].amount) != tests[i].want)
			return (int)i + 1;
	return 0;
}
`

// A shift by the full width gives the right answer on common hardware, so only
// a build with the undefined behaviour sanitizer can detect it.
func TestRotateRightHasNoUndefinedShift(t *testing.T) {
	runCHarness(t, rotateRightHarness)
}
