package discovery

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestAffectedPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 unavailable")
	}
	t.Chdir(t.TempDir())
	write(t, "calc.py", "value = 1\n")
	write(t, "api.py", "from calc import value as answer\n")
	write(t, "tests/test_api.py", `import unittest
import api as lib
class TestAPI(unittest.TestCase):
    def test_answer(self):
        self.assertEqual(lib.answer, 2)
`)
	write(t, "tests/test_other.py", `open("imported", "w").close()
raise RuntimeError("unrelated module")
`)
	const suite = "python3 -m unittest discover -s tests -p test_*.py"
	got, _, _ := inventoryFor(t, suite, "calc.py")
	if !slices.Equal(got, strings.Fields("python3 -m unittest discover -s tests -p test_api.py")) {
		t.Fatalf("unittest: %q", got)
	}
	cmd := exec.CommandContext(t.Context(), got[0], got[1:]...)
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "AssertionError") {
		t.Fatalf("lost failure: %v %s", err, out)
	}
	for _, dynamic := range []string{"import builtins\ncalc = builtins.__import__('calc')", "from builtins import __import__ as load\ncalc = load('calc')"} {
		write(t, "tests/test_extra.py", dynamic)
		if got, _, _ := inventoryFor(t, suite, "calc.py"); got != nil {
			t.Fatalf("omitted dynamic dependency %q: %q", dynamic, got)
		}
	}
	write(t, "tests/test_extra.py", "from . import api\n")
	got, _, _ = inventoryFor(t, "pytest -q tests -x", "calc.py")
	if !slices.Equal(got, strings.Fields("pytest -q tests/test_api.py tests/test_extra.py -x")) {
		t.Fatalf("pytest: %q", got)
	}
	if _, err := os.Stat("imported"); !os.IsNotExist(err) {
		t.Fatal("imported tests during discovery")
	}
	if got, _, _ := inventoryFor(t, suite, "calc.py"); got != nil {
		t.Fatalf("ambiguous unittest pattern: %q", got)
	}
	write(t, "tests/dynamic.py", "import importlib\n")
	if got, _, _ := inventoryFor(t, "python3 -m pytest", "calc.py"); got != nil {
		t.Fatalf("dynamic imports: %q", got)
	}
}

func TestAffectedTypeScript(t *testing.T) {
	a := Affected(strings.Fields("nix develop -c jest --ci"), []string{"src/Button.tsx"})
	if a == nil || !slices.Equal(a.Probe, strings.Fields("nix develop -c jest --ci --listTests --json --findRelatedTests src/Button.tsx")) {
		t.Fatalf("unexpected probe: %v", a)
	}
	got := a.Select([]byte(`["/repo/tests/A.spec.ts","/repo/src/Z.test.tsx"]`), "/repo")
	if !slices.Equal(got, strings.Fields("nix develop -c jest --ci --runTestsByPath src/Z.test.tsx tests/A.spec.ts")) {
		t.Fatalf("selection: %q", got)
	}
	for _, data := range []string{`[]`, `["/repo/other.ts","/repo/other.ts"]`, `["/repository/test.ts"]`, `["/repo/-x.ts"]`, `["/repo/a/../b.ts"]`, `["/repo/test.ts"`} {
		if got := a.Select([]byte(data), "/repo"); got != nil {
			t.Fatalf("unexpected selection for %s: %q", data, got)
		}
	}
}

func TestAffectedJestRunner(t *testing.T) {
	if _, err := exec.LookPath("jest"); err != nil {
		t.Skip("jest unavailable")
	}
	t.Chdir(t.TempDir())
	write(t, "jest.config.cjs", "module.exports = {transform: {}}")
	write(t, "src/amount.ts", "module.exports = 42")
	write(t, "src/api.ts", "module.exports = require('./amount')")
	write(t, "src/bill.test.ts", "test('amount', () => expect(require('./api')).toBe(42))")
	write(t, "src/other.test.ts", "throw new Error('unrelated')")
	got, _, _ := inventoryFor(t, "jest --runInBand", "src/amount.ts")
	if !slices.Equal(got, strings.Fields("jest --runInBand --runTestsByPath src/bill.test.ts")) {
		t.Fatalf("selection: %q", got)
	}
	if out, err := exec.CommandContext(t.Context(), got[0], got[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("runner: %s %v", out, err)
	}
}

func TestAffectedScriptFallback(t *testing.T) {
	for _, tc := range []struct{ cmd, file string }{
		{"pytest", "tests/conftest.py"},
		{"python3 -m pytest -k filters", "lib.py"},
		{"pytest tests", "src/__init__.py"},
		{"pytest --lf", "tests/test_api.py"},
		{"jest --watch", "src/bill.ts"},
		{"jest", "src/types.d.ts"},
		{"jest", "src/setupTests.ts"},
		{"jest", "jest.config.ts"},
		{"jest", "package.json"},
		{"jest", "-x.ts"},
	} {
		if Affected(strings.Fields(tc.cmd), []string{tc.file}) != nil {
			t.Errorf("unsafe selection: %+v", tc)
		}
	}
}
