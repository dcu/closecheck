package analyzer

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

var samplePackages = []string{
	"anonymous-close",
	"global-var",
	"http-response-assigned",
	"http-response-external-closer",
	"http-response-funclit",
	"http-response-ignored",
	"http-response-nopcloser",
	"http-response-not-assigned",
	"http-response-on-defer-statement",
	"http-response-on-go-statement",
	"http-response-return",
	"multi-assign",
	"struct-field",
	"testhelper",
	"fp-control-flow",
	"fp-escape",
	"fp-generated",
	"fp-ownership",
	"tp-leaks",
	"fp-test-doubles",
	"paths-off",
}

func Test(t *testing.T) {
	path, err := filepath.Abs("../samples")
	if err != nil {
		t.Fatal(err)
	}

	analysistest.Run(t, path, Analyzer, samplePackages...)
}

// TestCheckPaths runs the path-sensitive check. The other samples must not
// get any new report from it.
func TestCheckPaths(t *testing.T) {
	path, err := filepath.Abs("../samples")
	if err != nil {
		t.Fatal(err)
	}

	if err := Analyzer.Flags.Set("check-paths", "true"); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = Analyzer.Flags.Set("check-paths", "false") })

	packages := []string{"paths"}

	for _, p := range samplePackages {
		if p != "paths-off" { // it asserts that the check is off by default
			packages = append(packages, p)
		}
	}

	analysistest.Run(t, path, Analyzer, packages...)
}
