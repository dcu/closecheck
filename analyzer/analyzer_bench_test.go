package analyzer

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

type benchmarkT struct {
	*testing.B
}

func (bt *benchmarkT) Errorf(format string, args ...interface{}) {
	bt.Fatalf(format, args...)
}

func BenchmarkAnalyzer(b *testing.B) {
	samplesPath, err := filepath.Abs("../samples")
	if err != nil {
		b.Fatalf("Failed to get samples path: %v", err)
	}

	samplePackages := []string{
		"http-response-ignored",
		"http-response-not-assigned",
		"multi-assign",
		"http-response-on-go-statement",
		"http-response-on-defer-statement",
		"http-response-nopcloser",
		"global-var",
	}

	bt := &benchmarkT{B: b}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		analysistest.Run(bt, samplesPath, Analyzer, samplePackages...)
	}
}
