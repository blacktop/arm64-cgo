package disassemble

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
)

// matchesBetween returns the first group of every match of pattern in the part
// of the file between the start and end markers.
func matchesBetween(t *testing.T, file, start, end, pattern string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(data), start)
	if !found {
		t.Fatalf("%s: %q not found", file, start)
	}
	body, _, found = strings.Cut(body, end)
	if !found {
		t.Fatalf("%s: %q not found after %q", file, end, start)
	}
	var out []string
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// cRegisters returns the enumerators of enum Register in regs.h, in order.
func cRegisters(t *testing.T) []string {
	t.Helper()
	return matchesBetween(t, "regs.h", "enum Register", "};", `(?m)^\s*(REG_[^,\n]*?),?\s*$`)
}

// The Go register table is maintained by hand, so check it against the C one.
func TestRegisterConstantsMatchC(t *testing.T) {
	cEnum := cRegisters(t)
	goEnum := matchesBetween(t, "regs.go", "const (", "\n)", `(?m)^\s*(REG_\w+)`)
	if len(goEnum) != len(cEnum) {
		t.Fatalf("regs.go has %d constants, regs.h has %d", len(goEnum), len(cEnum))
	}
	for i, want := range cEnum {
		if goEnum[i] != want {
			t.Fatalf("regs.go constant %d is %s, want %s", i, goEnum[i], want)
		}
	}
	if got, want := int(REG_END), len(cEnum)-1; got != want {
		t.Fatalf("REG_END = %d, want %d", got, want)
	}
}

func TestRegisterNamesMatchC(t *testing.T) {
	cEnum := cRegisters(t)
	cNames := matchesBetween(t, "regs.c", "RegisterString[] = {", "};", `"([^"]*)"`)
	if len(cNames) != len(cEnum) {
		t.Fatalf("regs.c has %d names for %d registers", len(cNames), len(cEnum))
	}
	// Go callers rely on the numbered names of the frame pointer and link register.
	goNames := map[string]string{"fp": "x29", "lr": "x30"}
	for i, want := range cNames {
		if name, ok := goNames[want]; ok {
			want = name
		}
		if got := Register(i).String(); got != want {
			t.Errorf("%s.String() = %q, want %q", cEnum[i], got, want)
		}
	}
}

func TestDecodeZT0(t *testing.T) {
	var inst Inst
	if err := DecomposeInto(0, 0xe11f8000, &inst); err != nil { // ldr zt0, [x0]
		t.Fatal(err)
	}
	reg := inst.Operands[0].Registers[0]
	if got := reg.String(); got != "zt0" {
		t.Errorf("register = %q, want \"zt0\"", got)
	}
	if got := reg.Size(); got != 64 {
		t.Errorf("zt0 size = %d, want 64", got)
	}
}

func TestRegisterStringOutOfRange(t *testing.T) {
	for _, reg := range []Register{REG_END + 1, ^Register(0)} {
		want := fmt.Sprintf("Register(%d)", uint32(reg))
		if got := reg.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}
