package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"
)

// checkPaths enables the path-sensitive check: a closer that is closed
// somewhere must be closed on every path that returns after obtaining it.
var checkPaths bool

func init() {
	Analyzer.Flags.BoolVar(&checkPaths, "check-paths", false,
		"also report closers that are closed, but not on every path that returns (experimental)")
}

// flushOnlyTypes have a Close method that only flushes buffered data: not
// closing them on an error path, where the output is discarded anyway,
// leaks nothing. They are still reported when they are never closed.
var flushOnlyTypes = map[string]bool{
	"compress/gzip.Writer":             true,
	"compress/zlib.Writer":             true,
	"compress/flate.Writer":            true,
	"compress/lzw.Writer":              true,
	"archive/zip.Writer":               true,
	"archive/tar.Writer":               true,
	"mime/multipart.Writer":            true,
	"mime/quotedprintable.Writer":      true,
	"gopkg.in/yaml.v3.Encoder":         true,
	"github.com/xuri/excelize/v2.File": true,
}

func isFlushOnly(t types.Type) bool {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}

	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}

	return flushOnlyTypes[named.Obj().Pkg().Path()+"."+named.Obj().Name()]
}

// noReturnFuncs are functions and methods that never return. Methods are
// matched by name, to cover testing.T, log.Logger and other loggers.
var (
	noReturnFuncs   = map[string]bool{"os.Exit": true, "runtime.Goexit": true}
	noReturnMethods = map[string]bool{
		"Fatal": true, "Fatalf": true, "Fatalln": true,
		"Panic": true, "Panicf": true, "Panicln": true,
		"FailNow": true, "Skip": true, "Skipf": true, "SkipNow": true,
	}
)

func (fc *funcCtx) mayReturn(call *ast.CallExpr) bool {
	switch callee := typeutil.Callee(fc.c.pass.TypesInfo, call).(type) {
	case *types.Builtin:
		return callee.Name() != "panic"
	case *types.Func:
		if noReturnFuncs[callee.FullName()] {
			return false
		}

		if noReturnMethods[callee.Name()] {
			// log.Fatal and t.Fatal alike
			return false
		}
	}

	return true
}

func (fc *funcCtx) cfgOf(body *ast.BlockStmt) *cfg.CFG {
	if fc.cfgs == nil {
		fc.cfgs = map[*ast.BlockStmt]*cfg.CFG{}
	}

	g, ok := fc.cfgs[body]
	if !ok {
		g = cfg.New(body, fc.mayReturn)
		fc.cfgs[body] = g
	}

	return g
}

// pathCheck holds the state to find a path that returns without releasing
// a closer.
type pathCheck struct {
	fc       *funcCtx
	obj      types.Object // the variable holding the closer
	field    string       // the closer field of obj, if any
	errObj   types.Object // the error returned along with the closer
	start    ast.Node     // the statement that obtains the closer
	releases []token.Pos
	// reassigns are the statements that assign obj another value
	reassigns map[ast.Node]bool
	visited   map[visitKey]bool
}

type visitKey struct {
	block    int32
	errGuard bool
}

// checkPaths reports the closer assigned to id at assign when a path from
// the assignment reaches a return without releasing it.
func (fc *funcCtx) checkPaths(assign inspector.Cursor, id *ast.Ident, obj types.Object, field, desc string, typ types.Type) {
	if isFlushOnly(typ) {
		return
	}

	var releases []token.Pos

	fc.releases = &releases
	fc.objConsumed(obj, field, map[types.Object]bool{})
	fc.releases = nil

	start := assign.Node()

	for _, pos := range releases {
		if pos < start.Pos() {
			// released by code written before it's obtained, like a cleanup
			// closure: the order of the code says nothing about the paths
			return
		}
	}

	body := enclosingBody(assign)
	if body == nil || obj.Pos() < body.Pos() || obj.Pos() >= body.End() {
		// declared outside the function that obtains it: it's released
		// by the enclosing function
		return
	}

	g := fc.cfgOf(body)

	block, idx := findNode(g, start)
	if block == nil {
		return
	}

	pc := &pathCheck{
		fc:       fc,
		obj:      obj,
		field:    field,
		errObj:   fc.errorAssigned(start),
		releases: releases,
		visited:  map[visitKey]bool{},
	}

	pc.start = start
	pc.reassigns = fc.reassignments(start, obj)

	exit := pc.leak(block, idx+1, pc.errObj != nil)
	if exit == nil {
		return
	}

	line := fc.c.pass.Fset.Position(exit.Pos()).Line

	switch {
	case pc.reassigns[exit]:
		fc.c.pass.Reportf(id.Pos(), "%s is not closed before it's reassigned at line %d", desc, line)
	case exit == start:
		// the path loops back to where the closer is obtained
		fc.c.pass.Reportf(id.Pos(), "%s is not closed before the next iteration of the loop", desc)
	default:
		fc.c.pass.Reportf(id.Pos(), "%s is not closed on the path that returns at line %d", desc, line)
	}
}

// enclosingBody returns the body of the innermost function enclosing cur.
func enclosingBody(cur inspector.Cursor) *ast.BlockStmt {
	for fcur := range cur.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)) {
		switch f := fcur.Node().(type) {
		case *ast.FuncDecl:
			return f.Body
		case *ast.FuncLit:
			return f.Body
		}
	}

	return nil
}

func findNode(g *cfg.CFG, n ast.Node) (*cfg.Block, int) {
	for _, b := range g.Blocks {
		if !b.Live {
			continue
		}

		for i, node := range b.Nodes {
			if node == n {
				return b, i
			}
		}
	}

	return nil, 0
}

// errorAssigned returns the error variable assigned along with the closer.
func (fc *funcCtx) errorAssigned(n ast.Node) types.Object {
	var lhs []ast.Expr

	switch n := n.(type) {
	case *ast.AssignStmt:
		lhs = n.Lhs
	case *ast.ValueSpec:
		for _, name := range n.Names {
			lhs = append(lhs, name)
		}
	}

	errType := types.Universe.Lookup("error").Type()

	for _, e := range lhs {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok && id.Name != "_" {
			if obj := fc.c.pass.TypesInfo.ObjectOf(id); obj != nil && types.Identical(obj.Type(), errType) {
				return obj
			}
		}
	}

	return nil
}

// leak looks for a return, or a loop back to the statement that obtains the
// closer, reachable from the idx-th node of b without passing through a
// release, and returns it. errGuard is set while the error assigned along
// with the closer hasn't been reassigned: while it's non-nil, the closer is
// nil and doesn't need closing.
func (pc *pathCheck) leak(b *cfg.Block, idx int, errGuard bool) ast.Node {
	for i := idx; i < len(b.Nodes); i++ {
		n := b.Nodes[i]

		if pc.releasesIn(n) {
			return nil
		}

		if _, ok := n.(*ast.ReturnStmt); ok || n == pc.start || pc.reassigns[n] {
			return n
		}

		if errGuard && pc.assignsErr(n) {
			errGuard = false
		}
	}

	succs := b.Succs

	if len(succs) == 2 && len(b.Nodes) > 0 {
		if cond, ok := b.Nodes[len(b.Nodes)-1].(ast.Expr); ok {
			var kept []*cfg.Block

			if !pc.excludedWhen(cond, true, errGuard) {
				kept = append(kept, succs[0])
			}

			if !pc.excludedWhen(cond, false, errGuard) {
				kept = append(kept, succs[1])
			}

			succs = kept
		}
	}

	for _, s := range succs {
		key := visitKey{s.Index, errGuard}
		if pc.visited[key] {
			continue
		}

		pc.visited[key] = true

		if ret := pc.leak(s, 0, errGuard); ret != nil {
			return ret
		}
	}

	// no successors: the path ends in a panic, os.Exit or t.Fatal
	return nil
}

func (pc *pathCheck) releasesIn(n ast.Node) bool {
	for _, pos := range pc.releases {
		if n.Pos() <= pos && pos < n.End() {
			return true
		}
	}

	return false
}

func (pc *pathCheck) assignsErr(n ast.Node) bool {
	assign, ok := n.(*ast.AssignStmt)
	if !ok || pc.errObj == nil {
		return false
	}

	for _, e := range assign.Lhs {
		if id, ok := ast.Unparen(e).(*ast.Ident); ok && pc.fc.c.pass.TypesInfo.ObjectOf(id) == pc.errObj {
			return true
		}
	}

	return false
}

// excludedWhen reports whether cond evaluating to value implies that the
// closer is nil: the error assigned with it is non-nil (while errGuard is
// set), or the closer itself is nil.
func (pc *pathCheck) excludedWhen(cond ast.Expr, value, errGuard bool) bool {
	switch e := ast.Unparen(cond).(type) {
	case *ast.CallExpr:
		// errors.Is(err, ErrX) and errors.As(err, &target) are only true
		// when err isn't nil
		if fn, ok := typeutil.Callee(pc.fc.c.pass.TypesInfo, e).(*types.Func); ok && len(e.Args) > 0 {
			name := fn.FullName()
			if (name == "errors.Is" || name == "errors.As") && value && errGuard && pc.isErr(e.Args[0]) {
				return true
			}

			// a helper of this package like isConflict(err), whose body
			// is only true when err isn't nil
			if value && errGuard && pc.fc.c.guardsNonNilError(fn, pc.errArgIndex(e.Args), 0) {
				return true
			}
		}
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			return pc.excludedWhen(e.X, !value, errGuard)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			if value {
				return pc.excludedWhen(e.X, true, errGuard) || pc.excludedWhen(e.Y, true, errGuard)
			}

			return pc.excludedWhen(e.X, false, errGuard) && pc.excludedWhen(e.Y, false, errGuard)
		case token.LOR:
			if value {
				return pc.excludedWhen(e.X, true, errGuard) && pc.excludedWhen(e.Y, true, errGuard)
			}

			return pc.excludedWhen(e.X, false, errGuard) || pc.excludedWhen(e.Y, false, errGuard)
		case token.EQL, token.NEQ:
			other, ok := comparedWithNil(pc.fc.c.pass.TypesInfo, e)
			if !ok {
				return false
			}

			// is the compared value nil, given that cond is value?
			isNil := (e.Op == token.EQL) == value

			if errGuard && pc.isErr(other) {
				return !isNil
			}

			if pc.isCloser(other) {
				return isNil
			}
		}
	}

	return false
}

// comparedWithNil returns x when e is `x == nil` or `x != nil`.
func comparedWithNil(info *types.Info, e *ast.BinaryExpr) (ast.Expr, bool) {
	if info.Types[e.Y].IsNil() {
		return e.X, true
	}

	if info.Types[e.X].IsNil() {
		return e.Y, true
	}

	return nil, false
}

// errArgIndex returns the index of the tracked error among args, or -1.
func (pc *pathCheck) errArgIndex(args []ast.Expr) int {
	for i, arg := range args {
		if pc.isErr(arg) {
			return i
		}
	}

	return -1
}

// maxGuardDepth bounds how deep guardsNonNilError follows helpers that call
// other helpers.
const maxGuardDepth = 3

// guardsNonNilError reports whether fn is a function of this package whose
// body is a single return of an expression that is only true when its
// parameter at index param is a non-nil error, like
//
//	func isConflict(err error) bool {
//		return err != nil && strings.Contains(err.Error(), "conflict")
//	}
func (c *checker) guardsNonNilError(fn *types.Func, param, depth int) bool {
	if param < 0 || depth > maxGuardDepth {
		return false
	}

	decl := c.funcDecl(fn)
	if decl == nil || decl.Body == nil || len(decl.Body.List) != 1 {
		return false
	}

	ret, ok := decl.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}

	sig := fn.Signature()
	if param >= sig.Params().Len() {
		return false
	}

	return c.trueOnlyWhenNonNil(ret.Results[0], sig.Params().At(param), depth)
}

// trueOnlyWhenNonNil reports whether e being true implies that v isn't nil.
func (c *checker) trueOnlyWhenNonNil(e ast.Expr, v *types.Var, depth int) bool {
	info := c.pass.TypesInfo

	isV := func(x ast.Expr) bool {
		id, ok := ast.Unparen(x).(*ast.Ident)

		return ok && info.ObjectOf(id) == v
	}

	switch e := ast.Unparen(e).(type) {
	case *ast.BinaryExpr:
		switch e.Op {
		case token.LAND:
			return c.trueOnlyWhenNonNil(e.X, v, depth) || c.trueOnlyWhenNonNil(e.Y, v, depth)
		case token.LOR:
			return c.trueOnlyWhenNonNil(e.X, v, depth) && c.trueOnlyWhenNonNil(e.Y, v, depth)
		case token.NEQ:
			other, ok := comparedWithNil(info, e)

			return ok && isV(other)
		}
	case *ast.CallExpr:
		fn, ok := typeutil.Callee(info, e).(*types.Func)
		if !ok {
			return false
		}

		name := fn.FullName()
		if (name == "errors.Is" || name == "errors.As") && len(e.Args) > 0 && isV(e.Args[0]) {
			return true
		}

		for i, arg := range e.Args {
			if isV(arg) {
				return c.guardsNonNilError(fn, i, depth+1)
			}
		}
	}

	return false
}

func (pc *pathCheck) isErr(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)

	return ok && pc.fc.c.pass.TypesInfo.ObjectOf(id) == pc.errObj
}

func (pc *pathCheck) isCloser(e ast.Expr) bool {
	e = ast.Unparen(e)

	if pc.field != "" {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != pc.field {
			// res == nil also means that res.Body is nil
			id, ok := e.(*ast.Ident)

			return ok && pc.fc.c.pass.TypesInfo.ObjectOf(id) == pc.obj
		}

		e = ast.Unparen(sel.X)
	}

	id, ok := e.(*ast.Ident)

	return ok && pc.fc.c.pass.TypesInfo.ObjectOf(id) == pc.obj
}

// returnsReleased reports whether fn, declared in the current package,
// releases its idx-th result on every path before returning it, like a
// helper that reads and closes a response body but still returns the
// response for its status and headers. The caller doesn't own it then.
func (c *checker) returnsReleased(fn *types.Func, idx int, info closerInfo) bool {
	key := borrowKey{fn, idx}
	if v, ok := c.releasedCache[key]; ok {
		return v
	}

	// assume it's owned while it's being computed, for recursive functions
	c.releasedCache[key] = false
	released := c.computeReturnsReleased(fn, idx, info)
	c.releasedCache[key] = released

	return released
}

func (c *checker) computeReturnsReleased(fn *types.Func, idx int, info closerInfo) bool {
	decl := c.funcDecl(fn)
	if decl == nil || decl.Body == nil {
		return false
	}

	declCur, ok := c.ins.Root().FindNode(decl)
	if !ok {
		return false
	}

	sig := fn.Type().(*types.Signature)

	// the local variables returned as the idx-th result
	returned := map[*types.Var]bool{}
	owned := false

	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) != sig.Results().Len() {
				owned = true

				return false
			}

			e := ast.Unparen(n.Results[idx])
			if tv := c.pass.TypesInfo.Types[e]; tv.IsNil() {
				return false
			}

			id, ok := e.(*ast.Ident)
			if !ok {
				owned = true

				return false
			}

			v, ok := c.pass.TypesInfo.Uses[id].(*types.Var)
			if !ok || isPackageLevel(v) {
				owned = true

				return false
			}

			returned[v] = true
		}

		return true
	})

	if owned || len(returned) == 0 {
		return false
	}

	fc := &funcCtx{c: c, decl: declCur}

	field := ""
	if !info.direct {
		if len(info.fields) != 1 {
			return false
		}

		field = info.fields[0].Name()
	}

	for v := range returned {
		if !fc.releasedBeforeReturn(declCur, v, field) {
			return false
		}
	}

	return true
}

// releasedBeforeReturn reports whether the closer held by v (or its field)
// is released, other than by returning it, on every path from the statement
// that obtains it to a return.
func (fc *funcCtx) releasedBeforeReturn(declCur inspector.Cursor, v *types.Var, field string) bool {
	// find the statement that defines v
	var assign inspector.Cursor

	found := false

	for cur := range declCur.Preorder((*ast.Ident)(nil)) {
		if fc.c.pass.TypesInfo.Defs[cur.Node().(*ast.Ident)] != v {
			continue
		}

		pcur, _, _ := parentSkippingParens(cur)
		switch pcur.Node().(type) {
		case *ast.AssignStmt, *ast.ValueSpec:
			assign, found = pcur, true
		}

		break
	}

	if !found {
		return false
	}

	var releases []token.Pos

	fc.releases = &releases
	fc.objConsumed(v, field, map[types.Object]bool{})
	fc.releases = nil

	// returning it doesn't release it: that's what we're asking about
	var kept []token.Pos

	for _, pos := range releases {
		inReturn := false

		for cur := range declCur.Preorder((*ast.ReturnStmt)(nil)) {
			if n := cur.Node(); n.Pos() <= pos && pos < n.End() {
				inReturn = true

				break
			}
		}

		if !inReturn {
			kept = append(kept, pos)
		}
	}

	if len(kept) == 0 {
		return false
	}

	body := enclosingBody(assign)
	if body == nil {
		return false
	}

	g := fc.cfgOf(body)

	block, idx := findNode(g, assign.Node())
	if block == nil {
		return false
	}

	pc := &pathCheck{
		fc:       fc,
		obj:      v,
		field:    field,
		errObj:   fc.errorAssigned(assign.Node()),
		start:    assign.Node(),
		releases: kept,
		visited:  map[visitKey]bool{},
	}

	return pc.leak(block, idx+1, pc.errObj != nil) == nil
}

// reassignments returns the statements, other than assign, that assign a
// new value to obj.
func (fc *funcCtx) reassignments(assign ast.Node, obj types.Object) map[ast.Node]bool {
	var found map[ast.Node]bool

	for _, use := range fc.usesOf(obj) {
		pcur, kind, _ := parentSkippingParens(use)
		if kind != edge.AssignStmt_Lhs || pcur.Node() == assign {
			continue
		}

		if found == nil {
			found = map[ast.Node]bool{}
		}

		found[pcur.Node()] = true
	}

	return found
}

// releasedBeforeReassigned reports whether the closer that assign stores in
// obj can reach a release before obj is assigned another value. ok is false
// when it can't tell, or when obj is never reassigned.
func (fc *funcCtx) releasedBeforeReassigned(assign inspector.Cursor, obj types.Object, field string) (released, ok bool) {
	reassigns := fc.reassignments(assign.Node(), obj)
	if len(reassigns) == 0 {
		return false, false
	}

	var releases []token.Pos

	fc.releases = &releases
	fc.objConsumed(obj, field, map[types.Object]bool{})
	fc.releases = nil

	start := assign.Node()
	for _, pos := range releases {
		if pos < start.Pos() {
			return false, false
		}
	}

	body := enclosingBody(assign)
	if body == nil || obj.Pos() < body.Pos() || obj.Pos() >= body.End() {
		return false, false
	}

	for n := range reassigns {
		if n.Pos() < body.Pos() || n.End() > body.End() {
			// reassigned in a closure: the graph of this body doesn't see it
			return false, false
		}
	}

	block, idx := findNode(fc.cfgOf(body), start)
	if block == nil {
		return false, false
	}

	pc := &pathCheck{fc: fc, obj: obj, field: field, start: start, releases: releases, visited: map[visitKey]bool{}}

	return pc.reachesRelease(block, idx+1, reassigns), true
}

// reachesRelease reports whether a release is reachable from the idx-th
// node of b without going through a reassignment or back to the start.
func (pc *pathCheck) reachesRelease(b *cfg.Block, idx int, reassigns map[ast.Node]bool) bool {
	for i := idx; i < len(b.Nodes); i++ {
		n := b.Nodes[i]

		if pc.releasesIn(n) {
			return true
		}

		if reassigns[n] || n == pc.start {
			return false
		}

		if _, ok := n.(*ast.ReturnStmt); ok {
			return false
		}
	}

	for _, s := range b.Succs {
		key := visitKey{s.Index, false}
		if pc.visited[key] {
			continue
		}

		pc.visited[key] = true

		if pc.reachesRelease(s, 0, reassigns) {
			return true
		}
	}

	return false
}
