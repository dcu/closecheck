// Package analyzer implements closecheck, which reports io.Closer values
// returned by function calls that are never closed.
package analyzer

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

// Analyzer defines the analyzer for closecheck.
//
// It uses no facts, so drivers only need to analyze the packages being
// checked, not all of their dependencies.
var Analyzer = &analysis.Analyzer{
	Name:     "closecheck",
	Doc:      "check that any io.Closer in a return value is closed",
	URL:      "https://github.com/dcu/closecheck",
	Run:      run,
	Requires: []*analysis.Analyzer{inspect.Analyzer},
}

// printStatementsMode is kept so that existing command lines that pass the
// flag keep working; it has no effect.
var printStatementsMode bool

func init() {
	Analyzer.Flags.BoolVar(&printStatementsMode, "print-statements", false, "deprecated: no effect")
}

// checker holds the per-package state.
type checker struct {
	pass        *analysis.Pass
	infoCache   typeutil.Map
	borrowCache map[borrowKey]bool
	funcDecls   map[*types.Func]*ast.FuncDecl
	ins         *inspector.Inspector
	// releasedCache records which results of functions of the current
	// package are already released when they're returned.
	releasedCache map[borrowKey]bool
}

func run(pass *analysis.Pass) (interface{}, error) {
	ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	c := &checker{
		pass:          pass,
		ins:           ins,
		borrowCache:   map[borrowKey]bool{},
		releasedCache: map[borrowKey]bool{},
	}

	generated := map[*ast.File]bool{}
	for _, f := range pass.Files {
		if ast.IsGenerated(f) {
			generated[f] = true
		}
	}

	for fileCur := range ins.Root().Children() {
		if generated[fileCur.Node().(*ast.File)] {
			continue
		}

		for declCur := range fileCur.Preorder((*ast.FuncDecl)(nil)) {
			if declCur.Node().(*ast.FuncDecl).Body == nil {
				continue
			}

			fc := &funcCtx{c: c, decl: declCur}

			for callCur := range declCur.Preorder((*ast.CallExpr)(nil)) {
				if closers := c.callResultClosers(callCur.Node().(*ast.CallExpr)); len(closers) > 0 {
					fc.checkCall(callCur, closers)
				}
			}
		}
	}

	return nil, nil
}
