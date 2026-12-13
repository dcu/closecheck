package analyzer

import (
	"testing"

	"golang.org/x/tools/go/analysis"
	analysischecker "golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"
)

// BenchmarkAnalyzer measures the analysis of a few large standard library
// packages, loaded once, so that package loading isn't measured.
func BenchmarkAnalyzer(b *testing.B) {
	cfg := &packages.Config{
		Mode: packages.LoadSyntax,
	}

	pkgs, err := packages.Load(cfg, "net/http", "os/exec", "database/sql", "archive/zip", "net/http/httputil")
	if err != nil {
		b.Fatal(err)
	}

	if packages.PrintErrors(pkgs) > 0 {
		b.Fatal("failed to load packages")
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		if _, err := analysischecker.Analyze([]*analysis.Analyzer{Analyzer}, pkgs, &analysischecker.Options{Sequential: true}); err != nil {
			b.Fatal(err)
		}
	}
}
