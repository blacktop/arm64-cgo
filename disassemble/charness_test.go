package disassemble_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runCHarness builds a C program with the given C files of this package and
// fails the test if it exits non-zero. Undefined behaviour aborts the program,
// and uninitialised locals hold a non-zero pattern, so that defects which
// usually go unnoticed in the cgo build fail every time. The test is skipped if
// the C compiler does not support these checks.
func runCHarness(t *testing.T, program string, files ...string) {
	t.Helper()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("no C compiler: ", err)
	}
	dir := t.TempDir()
	src, bin := filepath.Join(dir, "main.c"), filepath.Join(dir, "main")
	if err := os.WriteFile(src, []byte(program), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"-I.", "-fsanitize=undefined", "-fno-sanitize-recover=all",
		"-ftrivial-auto-var-init=pattern", "-o", bin,
	}
	build := exec.Command(cc, slices.Concat(args, []string{src}, files)...)
	if out, err := build.CombinedOutput(); err != nil {
		probe := exec.Command(cc, slices.Concat(args, []string{"-x", "c", "-"})...)
		probe.Stdin = strings.NewReader("int main(void) { return 0; }\n")
		if probeOut, probeErr := probe.CombinedOutput(); probeErr != nil {
			t.Skipf("C compiler lacks the needed checks: %v\n%s", probeErr, probeOut)
		}
		t.Fatalf("build C harness: %v\n%s", err, out)
	}
	if out, err := exec.Command(bin).CombinedOutput(); err != nil {
		t.Errorf("C harness: %v\n%s", err, out)
	}
}
