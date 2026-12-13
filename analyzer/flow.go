package analyzer

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/types/typeutil"
)

// closeMethods are the methods that release a resource.
var closeMethods = map[string]bool{
	"Close":          true,
	"CloseWithError": true,
}

// funcCtx holds the state for one top-level function declaration, including
// the function literals nested in it.
type funcCtx struct {
	c    *checker
	decl inspector.Cursor
	// uses maps each local variable to the identifiers that use it. It is
	// built lazily, only for functions that obtain a closer.
	uses map[types.Object][]inspector.Cursor
	// releases, when not nil, collects the positions where the closer being
	// followed is released, and makes objConsumed look at every use.
	releases *[]token.Pos
	// cfgs caches the control flow graph of each function body.
	cfgs map[*ast.BlockStmt]*cfg.CFG
}

// mark records n as a place where the closer is released, and returns true.
func (fc *funcCtx) mark(n ast.Node) bool {
	if fc.releases != nil {
		*fc.releases = append(*fc.releases, n.Pos())
	}

	return true
}

func (fc *funcCtx) usesOf(obj types.Object) []inspector.Cursor {
	if fc.uses == nil {
		fc.uses = map[types.Object][]inspector.Cursor{}

		for cur := range fc.decl.Preorder((*ast.Ident)(nil)) {
			if v, ok := fc.c.pass.TypesInfo.Uses[cur.Node().(*ast.Ident)].(*types.Var); ok && !v.IsField() {
				fc.uses[v] = append(fc.uses[v], cur)
			}
		}
	}

	return fc.uses[obj]
}

// checkCall reports the results of the call at cur that must be closed but
// never are.
func (fc *funcCtx) checkCall(cur inspector.Cursor, closers []resultCloser) {
	call := cur.Node().(*ast.CallExpr)
	pcur, kind, idx := parentSkippingParens(cur)

	switch p := pcur.Node().(type) {
	case *ast.ExprStmt:
		fc.c.pass.Reportf(call.Pos(), "return value won't be closed because it wasn't assigned")

		return
	case *ast.DeferStmt:
		fc.c.pass.Reportf(call.Pos(), "return value won't be closed because it's on defer statement")

		return
	case *ast.GoStmt:
		fc.c.pass.Reportf(call.Pos(), "return value won't be closed because it's on go statement")

		return
	case *ast.AssignStmt:
		if kind != edge.AssignStmt_Rhs {
			return
		}

		if isExplicitDiscard(p) {
			// `_ = f()` deliberately ignores the result
			return
		}

		fc.checkAssigned(pcur, p.Lhs, p.Rhs, idx, closers)

		return
	case *ast.ValueSpec:
		if kind != edge.ValueSpec_Values {
			return
		}

		lhs := make([]ast.Expr, len(p.Names))
		for i, n := range p.Names {
			lhs[i] = n
		}

		fc.checkAssigned(pcur, lhs, p.Values, idx, closers)

		return
	case *ast.CallExpr:
		// f(g()) where g returns multiple values
		if kind == edge.CallExpr_Args && len(p.Args) == 1 {
			if _, isTuple := fc.c.pass.TypesInfo.TypeOf(call).(*types.Tuple); isTuple {
				for _, rc := range closers {
					if !fc.argTakesOwnership(pcur, rc.index) {
						fc.reportExpr(call, rc, "")
					}
				}

				return
			}
		}
	case *ast.ReturnStmt:
		return
	}

	// the call is used in an expression, like get().Body or wrap(open())
	for _, rc := range closers {
		if rc.info.direct {
			if !fc.consumed(cur, "", map[types.Object]bool{}) {
				fc.reportExpr(call, rc, "")
			}

			continue
		}

		for _, f := range rc.info.fields {
			if !fc.consumed(cur, f.Name(), map[types.Object]bool{}) {
				fc.reportExpr(call, rc, f.Name())
			}
		}
	}
}

func isExplicitDiscard(assign *ast.AssignStmt) bool {
	if assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return false
	}

	id, ok := assign.Lhs[0].(*ast.Ident)

	return ok && id.Name == "_"
}

func (fc *funcCtx) reportExpr(call *ast.CallExpr, rc resultCloser, field string) {
	name := types.ExprString(call.Fun) + "()"
	typeName := rc.typ.String()

	if field != "" {
		name += "." + field
		typeName = fieldType(rc, field).String()
	}

	fc.c.pass.Reportf(call.Pos(), "result of %s (%s) was not closed", name, typeName)
}

func fieldType(rc resultCloser, field string) types.Type {
	for _, f := range rc.info.fields {
		if f.Name() == field {
			return f.Type()
		}
	}

	return rc.typ
}

// checkAssigned checks the closers of the call at rhs[idx], assigned to lhs.
func (fc *funcCtx) checkAssigned(assign inspector.Cursor, lhs, rhs []ast.Expr, idx int, closers []resultCloser) {
	if len(rhs) == 1 && fc.errorIsExpected(assign, lhs) {
		// _, err := open(); require.Error(t, err): the closer is nil
		return
	}

	for _, rc := range closers {
		var target ast.Expr

		switch {
		case len(rhs) == 1 && len(lhs) > 1: // a, b := f()
			if rc.index < len(lhs) {
				target = lhs[rc.index]
			}
		case len(lhs) == len(rhs): // a, b := 1, f()
			target = lhs[idx]
		}

		if target == nil {
			continue
		}

		fc.checkTarget(assign, target, rc)
	}
}

func (fc *funcCtx) checkTarget(assign inspector.Cursor, target ast.Expr, rc resultCloser) {
	id, ok := ast.Unparen(target).(*ast.Ident)
	if !ok {
		// assigned to a field, an index or a pointer: it escapes
		return
	}

	var obj types.Object

	if id.Name != "_" {
		obj = fc.c.pass.TypesInfo.ObjectOf(id)
		if obj == nil || !fc.isLocal(assign, obj) {
			return
		}
	}

	if rc.info.direct {
		desc := fmt.Sprintf("%s (%s)", id.Name, rc.typ.String())

		if obj == nil || !fc.valueConsumed(assign, obj, "") {
			fc.c.pass.Reportf(id.Pos(), "%s was not closed", desc)
		} else if checkPaths {
			fc.checkPaths(assign, id, obj, "", desc, rc.typ)
		}

		return
	}

	for _, f := range rc.info.fields {
		desc := fmt.Sprintf("%s.%s (%s)", id.Name, f.Name(), f.Type().String())

		if obj == nil || !fc.valueConsumed(assign, obj, f.Name()) {
			fc.c.pass.Reportf(id.Pos(), "%s was not closed", desc)
		} else if checkPaths {
			fc.checkPaths(assign, id, obj, f.Name(), desc, f.Type())
		}
	}
}

// errorAssertionPrefixes are prefixes of assertion functions, like those of
// testify, that check that an error is not nil.
var errorAssertionPrefixes = []string{"Error", "EqualError"}

// isErrorParam reports whether the idx-th parameter of fn, which isn't
// variadic, has type error.
func isErrorParam(fn *types.Func, idx int) bool {
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return false
	}

	params := sig.Params()
	if idx >= params.Len() || (sig.Variadic() && idx >= params.Len()-1) {
		return false
	}

	return types.Identical(params.At(idx).Type(), types.Universe.Lookup("error").Type())
}

// errorIsExpected reports whether the error assigned among lhs is asserted
// to be non-nil by the statement that uses it next, as in
// `_, err := open(); require.Error(t, err)`.
func (fc *funcCtx) errorIsExpected(assign inspector.Cursor, lhs []ast.Expr) bool {
	errType := types.Universe.Lookup("error").Type()

	for _, e := range lhs {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}

		obj := fc.c.pass.TypesInfo.ObjectOf(id)
		if obj == nil || !types.Identical(obj.Type(), errType) {
			continue
		}

		for _, use := range fc.usesOf(obj) {
			if use.Node().Pos() < assign.Node().End() {
				continue
			}

			pcur, kind, argIdx := parentSkippingParens(use)

			call, ok := pcur.Node().(*ast.CallExpr)
			if !ok || kind != edge.CallExpr_Args {
				return false
			}

			fn, ok := typeutil.Callee(fc.c.pass.TypesInfo, call).(*types.Func)
			if !ok {
				return false
			}

			if strings.HasPrefix(fn.Name(), "NotNil") {
				// assert.NotNil(t, err) takes the error as an interface{}
				return true
			}

			// require.Error(t, err) takes an error; log.Error(err) and
			// t.Errorf("%v", err) take it as a variadic ...any, so they
			// aren't assertions
			for _, prefix := range errorAssertionPrefixes {
				if strings.HasPrefix(fn.Name(), prefix) {
					return isErrorParam(fn, argIdx)
				}
			}

			// require.Equal(t, ErrNotFound, err)
			return strings.HasPrefix(fn.Name(), "Equal") && fc.comparedWithNonNilError(call, use.Node())
		}
	}

	return false
}

// comparedWithNonNilError reports whether call, an equality assertion on
// errVal, compares it with another error that isn't nil.
func (fc *funcCtx) comparedWithNonNilError(call *ast.CallExpr, errVal ast.Node) bool {
	errType := types.Universe.Lookup("error").Type()

	for _, arg := range call.Args {
		if arg == errVal {
			continue
		}

		tv, ok := fc.c.pass.TypesInfo.Types[arg]
		if ok && !tv.IsNil() && tv.Type != nil && types.Implements(tv.Type, errType.Underlying().(*types.Interface)) {
			return true
		}
	}

	return false
}

// valueConsumed reports whether the closer that assign stores in obj (or
// in its field) is released. When obj is reassigned, the release must be
// reachable before the next assignment replaces the value.
func (fc *funcCtx) valueConsumed(assign inspector.Cursor, obj types.Object, field string) bool {
	if !fc.objConsumed(obj, field, map[types.Object]bool{}) {
		return false
	}

	if released, ok := fc.releasedBeforeReassigned(assign, obj, field); ok {
		return released
	}

	return true
}

// isLocal reports whether obj is a variable local to the function enclosing
// cur, which is not a named result.
func (fc *funcCtx) isLocal(cur inspector.Cursor, obj types.Object) bool {
	v, ok := obj.(*types.Var)
	if !ok || v.IsField() || v.Pkg() != fc.c.pass.Pkg || isPackageLevel(v) {
		return false
	}

	decl := fc.decl.Node()
	if v.Pos() < decl.Pos() || v.Pos() >= decl.End() {
		return false
	}

	// named results are returned: assigning one hands the closer to the caller
	for fcur := range cur.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)) {
		var ftype *ast.FuncType

		switch f := fcur.Node().(type) {
		case *ast.FuncDecl:
			ftype = f.Type
		case *ast.FuncLit:
			ftype = f.Type
		}

		if ftype.Results == nil {
			continue
		}

		for _, field := range ftype.Results.List {
			for _, name := range field.Names {
				if fc.c.pass.TypesInfo.Defs[name] == obj {
					return false
				}
			}
		}
	}

	return true
}

// objConsumed reports whether the closer held by obj (or by its field when
// field is set) is closed, returned or handed to someone else.
func (fc *funcCtx) objConsumed(obj types.Object, field string, seen map[types.Object]bool) bool {
	if seen[obj] {
		return false
	}

	seen[obj] = true

	found := false

	for _, use := range fc.usesOf(obj) {
		if fc.consumed(use, field, seen) || fc.capturedByEscapingClosure(use, obj, seen) {
			if fc.releases == nil {
				return true
			}

			found = true
		}
	}

	return found
}

// capturedByEscapingClosure reports whether the use of obj at cur is inside a
// function literal, declared after obj, that outlives the function: it's
// returned or stored, as in `return func() { use(db) }`.
func (fc *funcCtx) capturedByEscapingClosure(cur inspector.Cursor, obj types.Object, seen map[types.Object]bool) bool {
	for lit := range cur.Enclosing((*ast.FuncLit)(nil)) {
		if n := lit.Node(); obj.Pos() >= n.Pos() && obj.Pos() < n.End() {
			// obj is declared inside the closure: it isn't captured
			return false
		}

		if fc.consumed(lit, "", seen) {
			return true
		}
	}

	return false
}

// consumed reports whether the expression at cur, which holds a closer (or a
// struct whose field holds it, when field is set), is closed, returned or
// handed to someone else.
func (fc *funcCtx) consumed(cur inspector.Cursor, field string, seen map[types.Object]bool) bool {
	pcur, kind, idx := parentSkippingParens(cur)

	switch p := pcur.Node().(type) {
	case *ast.SelectorExpr:
		if field != "" {
			if p.Sel.Name == field {
				return fc.consumed(pcur, "", seen)
			}

			// another field or method, like res.StatusCode
			return false
		}

		// f.Close() or a method value like f.Close; other methods like
		// f.Read don't release the resource
		return isReleaseMethod(fc.c.pass.TypesInfo.TypeOf(cur.Node().(ast.Expr)), p.Sel.Name) && fc.mark(p)
	case *ast.ReturnStmt:
		return fc.mark(p)
	case *ast.CallExpr:
		if kind == edge.CallExpr_Fun {
			return false
		}

		if tv, ok := fc.c.pass.TypesInfo.Types[ast.Unparen(p.Fun)]; ok && tv.IsType() {
			// a conversion like io.Closer(f) still holds the closer
			return fc.consumed(pcur, field, seen)
		}

		return fc.argTakesOwnership(pcur, idx) && fc.mark(p)
	case *ast.CompositeLit, *ast.KeyValueExpr:
		// stored in a struct, slice or map
		return fc.mark(p)
	case *ast.UnaryExpr:
		// its address is taken: it can be closed through the pointer
		return p.Op == token.AND && fc.mark(p)
	case *ast.TypeAssertExpr, *ast.StarExpr:
		// *p copies the value holding the closer: follow the copy
		return fc.consumed(pcur, field, seen)
	case *ast.AssignStmt:
		if kind != edge.AssignStmt_Rhs {
			return false
		}

		if len(p.Lhs) != len(p.Rhs) {
			return fc.mark(p)
		}

		return fc.assignedConsumed(pcur, p.Lhs[idx], field, seen)
	case *ast.ValueSpec:
		if kind != edge.ValueSpec_Values || len(p.Names) != len(p.Values) {
			return false
		}

		return fc.assignedConsumed(pcur, p.Names[idx], field, seen)
	case *ast.SendStmt:
		return kind == edge.SendStmt_Value && fc.mark(p)
	case *ast.BinaryExpr, *ast.IndexExpr, *ast.IndexListExpr, *ast.SliceExpr,
		*ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.ExprStmt,
		*ast.IncDecStmt, *ast.RangeStmt, *ast.ForStmt:
		// compared, dereferenced or inspected: still owned here
		return false
	}

	// an unexpected context: assume the closer is handed off rather than
	// report a false positive
	return fc.mark(pcur.Node())
}

// assignedConsumed follows a closer assigned to lhs.
func (fc *funcCtx) assignedConsumed(assign inspector.Cursor, lhs ast.Expr, field string, seen map[types.Object]bool) bool {
	id, ok := ast.Unparen(lhs).(*ast.Ident)
	if !ok {
		// stored in a field, a map or through a pointer
		return fc.mark(assign.Node())
	}

	if id.Name == "_" {
		return false
	}

	obj := fc.c.pass.TypesInfo.ObjectOf(id)
	if obj == nil || !fc.isLocal(assign, obj) {
		return fc.mark(assign.Node())
	}

	return fc.objConsumed(obj, field, seen)
}

// argTakesOwnership reports whether passing a closer as the idx-th argument
// of the call at cur hands it to the callee.
func (fc *funcCtx) argTakesOwnership(cur inspector.Cursor, idx int) bool {
	call := cur.Node().(*ast.CallExpr)
	info := fc.c.pass.TypesInfo

	switch callee := typeutil.Callee(info, call).(type) {
	case *types.Builtin:
		// append stores it; len, cap, print and friends don't
		return callee.Name() == "append"
	case *types.Func:
		if ownershipSinks[callee.Origin().FullName()] {
			return true
		}
	}

	funType := info.TypeOf(call.Fun)
	if funType == nil {
		// an ill-typed call: assume it's handed off
		return true
	}

	sig, ok := funType.Underlying().(*types.Signature)
	if !ok {
		return true
	}

	params := sig.Params()

	var paramType types.Type

	switch {
	case sig.Variadic() && idx >= params.Len()-1:
		slice, _ := params.At(params.Len() - 1).Type().(*types.Slice)
		if call.Ellipsis.IsValid() || slice == nil {
			return true
		}

		paramType = slice.Elem()

		if isEmptyInterface(paramType) {
			// fmt.Println(f), log.Printf("%v", f)
			return false
		}
	case idx < params.Len():
		paramType = params.At(idx).Type()
	default:
		return true
	}

	if _, ok := paramType.(*types.TypeParam); ok {
		return true
	}

	if isEmptyInterface(paramType) {
		return true
	}

	return fc.c.typeCloserInfo(paramType).needsClosing()
}

func isEmptyInterface(t types.Type) bool {
	iface, ok := t.Underlying().(*types.Interface)

	return ok && iface.NumMethods() == 0 && iface.IsMethodSet()
}

// parentSkippingParens returns the parent of cur, skipping parentheses, and
// the edge from the parent to the outermost parenthesized expression.
func parentSkippingParens(cur inspector.Cursor) (inspector.Cursor, edge.Kind, int) {
	for {
		kind, idx := cur.ParentEdge()
		pcur := cur.Parent()

		if _, ok := pcur.Node().(*ast.ParenExpr); ok {
			cur = pcur

			continue
		}

		return pcur, kind, idx
	}
}
