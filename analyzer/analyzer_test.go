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
}

func Test(t *testing.T) {
	path, err := filepath.Abs("../samples")
	if err != nil {
		t.Fatal(err)
	}

	analysistest.Run(t, path, Analyzer, samplePackages...)
}
