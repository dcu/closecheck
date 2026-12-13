package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/types/typeutil"
)

// closerIface is a structural copy of io.Closer. types.Implements is
// structural, so there is no need to load the real "io" package.
var closerIface = types.NewInterfaceType([]*types.Func{
	types.NewFunc(token.NoPos, nil, "Close", types.NewSignatureType(nil, nil, nil, nil,
		types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Universe.Lookup("error").Type())), false)),
}, nil).Complete()

// closerInfo describes why a value must be closed.
type closerInfo struct {
	// direct is set when the value itself implements io.Closer.
	direct bool
	// fields lists the exported io.Closer fields of a struct pointer, like
	// (*http.Response).Body, when the struct itself has no Close method.
	fields []*types.Var
}

func (ci closerInfo) needsClosing() bool { return ci.direct || len(ci.fields) > 0 }

// resultCloser is a result of a call that must be closed.
type resultCloser struct {
	index int
	typ   types.Type
	info  closerInfo
}

// ignoredCallees return values that implement io.Closer but don't need to be
// closed by the caller. The value lists the result indexes ignored; nil means
// all of them.
var ignoredCallees = map[string][]int{
	"io.NopCloser":        nil,
	"io/ioutil.NopCloser": nil,
	// Wait closes the pipes returned by these.
	"(*os/exec.Cmd).StdoutPipe": nil,
	"(*os/exec.Cmd).StderrPipe": nil,
	"(*os/exec.Cmd).StdinPipe":  nil,
	// The recorded body is an in-memory buffer.
	"(*net/http/httptest.ResponseRecorder).Result": nil,
	// The read side of a pipe doesn't need to be closed; the write side does.
	"io.Pipe": {0},
	// Close has no effect on files created with NewFile instead of Open.
	"debug/elf.NewFile":      nil,
	"debug/macho.NewFile":    nil,
	"debug/macho.NewFatFile": nil,
	"debug/pe.NewFile":       nil,
	"debug/plan9obj.NewFile": nil,
	// It wraps the request body, which the server closes.
	"net/http.MaxBytesReader": nil,
	// The body reads from the caller's reader: closing it only drains it,
	// and the connection is released by whoever owns the reader.
	"net/http.ReadResponse": nil,
	// The reader closes the previous part when moving to the next one.
	"(*mime/multipart.Reader).NextPart":    nil,
	"(*mime/multipart.Reader).NextRawPart": nil,
	// Closing a decompressing reader releases nothing and doesn't close the
	// underlying reader. (The writers must be closed: Close flushes them.)
	"compress/gzip.NewReader":      nil,
	"compress/zlib.NewReader":      nil,
	"compress/zlib.NewReaderDict":  nil,
	"compress/flate.NewReader":     nil,
	"compress/flate.NewReaderDict": nil,
	"compress/lzw.NewReader":       nil,
}

// releaseMethods are methods, other than Close, that release a value of a
// given type.
var releaseMethods = map[string]map[string]bool{
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver.Batch": {"Send": true, "Abort": true},
}

// isReleaseMethod reports whether calling method name on a value of type t
// releases it.
func isReleaseMethod(t types.Type, name string) bool {
	if closeMethods[name] {
		return true
	}

	if t == nil {
		return false
	}

	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}

	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}

	return releaseMethods[named.Obj().Pkg().Path()+"."+named.Obj().Name()][name]
}

// ownershipSinks are functions that take ownership of any io.Closer passed
// to them even though the parameter type isn't an io.Closer: the request
// body is closed by the transport.
var ownershipSinks = map[string]bool{
	"net/http.NewRequest":            true,
	"net/http.NewRequestWithContext": true,
	"net/http.Post":                  true,
	"(*net/http.Client).Post":        true,
}

// noopCloseTypes have a Close method that releases nothing. For an interface
// this holds for every implementation in its module: every font.Face of
// golang.org/x/image returns nil from Close.
var noopCloseTypes = map[string]bool{
	"golang.org/x/image/font.Face":           true,
	"golang.org/x/image/font/opentype.Face":  true,
	"golang.org/x/image/font/basicfont.Face": true,
}

func isNoopCloser(t types.Type) bool {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}

	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}

	return noopCloseTypes[named.Obj().Pkg().Path()+"."+named.Obj().Name()]
}

// ignoredStructs have io.Closer fields that the holder doesn't own.
var ignoredStructs = map[string]bool{
	// The body of an outgoing request is closed by the transport, and the
	// body of an incoming request by the server.
	"net/http.Request": true,
}

// acquirePrefixes are name prefixes of methods without parameters that hand
// out a new resource, like (net.Listener).Accept. Methods without parameters
// and other names, like (*tls.Conn).NetConn, are taken to be getters for a
// resource owned by the receiver.
var acquirePrefixes = []string{
	"Accept", "Acquire", "Borrow", "Clone", "Connect", "Create", "Dial", "Dup",
	"Listen", "New", "Next", "Open", "Subscribe",
}

// acquireNames are exact method names that hand out a new resource, like
// the Get method of a connection pool.
var acquireNames = map[string]bool{"Get": true}

func isAcquireName(name string) bool {
	if acquireNames[name] {
		return true
	}

	for _, p := range acquirePrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}

	return false
}

// typeCloserInfo returns why a value of type t must be closed.
func (c *checker) typeCloserInfo(t types.Type) closerInfo {
	if v := c.infoCache.At(t); v != nil {
		return v.(closerInfo)
	}

	info := computeCloserInfo(t)
	c.infoCache.Set(t, info)

	return info
}

func computeCloserInfo(t types.Type) closerInfo {
	if _, ok := t.(*types.TypeParam); ok {
		return closerInfo{}
	}

	if isNoopCloser(t) {
		return closerInfo{}
	}

	if types.Implements(t, closerIface) {
		return closerInfo{direct: true}
	}

	// special case: a struct containing exported io.Closer fields, like http.Response.Body
	ptr, ok := t.Underlying().(*types.Pointer)
	if !ok {
		return closerInfo{}
	}

	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok {
		return closerInfo{}
	}

	str, ok := named.Underlying().(*types.Struct)
	if !ok {
		return closerInfo{}
	}

	if obj := named.Obj(); obj.Pkg() != nil && ignoredStructs[obj.Pkg().Path()+"."+obj.Name()] {
		return closerInfo{}
	}

	// A struct with its own Close method (whatever its signature) closes its
	// fields itself.
	if m, _, _ := types.LookupFieldOrMethod(t, true, named.Obj().Pkg(), "Close"); m != nil {
		if _, isFunc := m.(*types.Func); isFunc {
			return closerInfo{}
		}
	}

	var fields []*types.Var

	for i := 0; i < str.NumFields(); i++ {
		f := str.Field(i)
		if f.Exported() && !f.Embedded() && types.Implements(f.Type(), closerIface) {
			fields = append(fields, f)
		}
	}

	return closerInfo{fields: fields}
}

// callResultClosers returns the results of call that must be closed by the
// caller. It returns nil for the vast majority of calls, cheaply.
func (c *checker) callResultClosers(call *ast.CallExpr) []resultCloser {
	tv, ok := c.pass.TypesInfo.Types[call]
	if !ok || tv.Type == nil || !tv.IsValue() {
		return nil
	}

	// conversions like io.ReadCloser(x) don't create a resource
	if fun, ok := c.pass.TypesInfo.Types[ast.Unparen(call.Fun)]; ok && fun.IsType() {
		return nil
	}

	var results []resultCloser

	if tuple, ok := tv.Type.(*types.Tuple); ok {
		for i := 0; i < tuple.Len(); i++ {
			t := tuple.At(i).Type()
			if _, isFunc := t.Underlying().(*types.Signature); isFunc {
				// conn, cleanup := setup(): the cleanup function closes it
				return nil
			}

			if info := c.typeCloserInfo(t); info.needsClosing() {
				results = append(results, resultCloser{index: i, typ: t, info: info})
			}
		}
	} else if info := c.typeCloserInfo(tv.Type); info.needsClosing() {
		results = append(results, resultCloser{index: 0, typ: tv.Type, info: info})
	}

	if len(results) == 0 {
		return nil
	}

	switch callee := typeutil.Callee(c.pass.TypesInfo, call).(type) {
	case *types.Builtin:
		return nil
	case *types.Func:
		if c.inTestCode(call.Pos()) && isTestDoubleName(callee.Name()) {
			// InitMockClient(), NewFakeConn(): test doubles hold no resources
			return nil
		}

		results = c.filterOwnedResults(callee, results)
	}

	if !c.inTestCode(call.Pos()) {
		return results
	}

	kept := results[:0:0]

	for _, r := range results {
		if !isTestDoubleType(r.typ) {
			kept = append(kept, r)
		}
	}

	return kept
}

// inTestCode reports whether pos is in a test file, or in a file holding
// test doubles like client_mock.go. Closers are only taken for test doubles
// there: in production code, a fakePool may hold real descriptors.
func (c *checker) inTestCode(pos token.Pos) bool {
	f := c.pass.Fset.File(pos)
	if f == nil {
		return false
	}

	name := strings.ToLower(filepath.Base(f.Name()))
	if strings.HasSuffix(name, "_test.go") {
		return true
	}

	for _, word := range []string{"mock", "fake", "stub"} {
		if strings.Contains(name, word) {
			return true
		}
	}

	return false
}

// testDoublePackages are package names that hold test doubles.
var testDoublePackages = map[string]bool{
	"mock": true, "mocks": true, "fake": true, "fakes": true, "stub": true, "stubs": true,
}

// isTestDoubleName reports whether name is the name of a mock, a fake or a
// stub, or of a function that creates one: MockConn, fakeClient, NewMockDB,
// InitMockClient.
func isTestDoubleName(name string) bool {
	lower := strings.ToLower(name)
	for _, p := range []string{"mock", "fake", "stub"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}

	return strings.Contains(name, "Mock") || strings.Contains(name, "Fake") || strings.Contains(name, "Stub")
}

// isTestDoubleType reports whether t is a mock, a fake or a stub, which
// holds no resources.
func isTestDoubleType(t types.Type) bool {
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}

	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}

	obj := named.Obj()
	if obj.Pkg() != nil && testDoublePackages[obj.Pkg().Name()] {
		return true
	}

	return isTestDoubleName(obj.Name())
}

// filterOwnedResults drops the results that the caller doesn't own.
func (c *checker) filterOwnedResults(fn *types.Func, results []resultCloser) []resultCloser {
	fullName := fn.Origin().FullName()
	if ignored, ok := ignoredCallees[fullName]; ok {
		if ignored == nil {
			return nil
		}

		kept := results[:0:0]

		for _, r := range results {
			if !containsInt(ignored, r.index) {
				kept = append(kept, r)
			}
		}

		return kept
	}

	fn = fn.Origin()
	sig, _ := fn.Type().(*types.Signature)

	if fn.Pkg() == c.pass.Pkg && c.hasBody(fn) {
		kept := results[:0:0]

		for _, r := range results {
			if !c.returnsBorrowed(fn, r.index) && !c.returnsReleased(fn, r.index, r.info) {
				kept = append(kept, r)
			}
		}

		return kept
	}

	if sig != nil && sig.Recv() != nil && sig.Params().Len() == 0 && !isAcquireName(fn.Name()) {
		// a getter like (*tls.Conn).NetConn, or an interface method like
		// getConn(): the receiver owns the resource
		return nil
	}

	return results
}

func containsInt(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}

	return false
}

// returnsBorrowed reports whether fn, declared in the current package, is a
// getter for result idx: each of its return statements returns a field, a
// parameter, a package variable or nil, and never a new value.
func (c *checker) returnsBorrowed(fn *types.Func, idx int) bool {
	key := borrowKey{fn, idx}
	if v, ok := c.borrowCache[key]; ok {
		return v
	}

	borrowed := c.computeReturnsBorrowed(fn, idx)
	c.borrowCache[key] = borrowed

	return borrowed
}

type borrowKey struct {
	fn  *types.Func
	idx int
}

func (c *checker) computeReturnsBorrowed(fn *types.Func, idx int) bool {
	decl := c.funcDecl(fn)
	if decl == nil || decl.Body == nil {
		return false
	}

	sig := fn.Type().(*types.Signature)
	sawBorrowed := false
	owned := false

	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if owned {
			return false
		}

		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) != sig.Results().Len() {
				// a bare return of named results, or `return f()`
				owned = true

				return false
			}

			switch c.returnedValueKind(decl, sig, n.Results[idx]) {
			case returnsNil:
			case returnsBorrowed:
				sawBorrowed = true
			default:
				owned = true
			}

			return false
		}

		return true
	})

	return sawBorrowed && !owned
}

type returnKind int

const (
	returnsOwned returnKind = iota
	returnsBorrowed
	returnsNil
)

func (c *checker) returnedValueKind(decl *ast.FuncDecl, sig *types.Signature, e ast.Expr) returnKind {
	e = ast.Unparen(e)

	if id, ok := e.(*ast.Ident); ok {
		if _, isNil := c.pass.TypesInfo.Uses[id].(*types.Nil); isNil {
			return returnsNil
		}
	}

	// walk down to the root of x.f.g, x[i].f, *x
	root := e

loop:
	for {
		switch r := root.(type) {
		case *ast.SelectorExpr:
			sel, ok := c.pass.TypesInfo.Selections[r]
			if !ok {
				// a package-qualified identifier like pkg.Var
				root = r.Sel

				break loop
			}

			if sel.Kind() != types.FieldVal {
				return returnsOwned
			}

			root = r.X
		case *ast.IndexExpr:
			root = r.X
		case *ast.StarExpr:
			root = r.X
		case *ast.ParenExpr:
			root = r.X
		default:
			break loop
		}
	}

	id, ok := root.(*ast.Ident)
	if !ok {
		return returnsOwned
	}

	v, ok := c.pass.TypesInfo.Uses[id].(*types.Var)
	if !ok {
		return returnsOwned
	}

	if isPackageLevel(v) || isParam(sig, v) {
		return returnsBorrowed
	}

	if root == e && c.storedOutside(decl, v) {
		// getOrCreate(): the new value is cached in a field or a package
		// variable before being returned
		return returnsBorrowed
	}

	// a local variable, or one of its fields: likely a new value
	return returnsOwned
}

// storedOutside reports whether the local variable v is assigned to a field
// or a package variable in decl.
func (c *checker) storedOutside(decl *ast.FuncDecl, v *types.Var) bool {
	found := false

	ast.Inspect(decl.Body, func(n ast.Node) bool {
		if found {
			return false
		}

		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}

		for i, rhs := range assign.Rhs {
			id, ok := ast.Unparen(rhs).(*ast.Ident)
			if !ok || c.pass.TypesInfo.Uses[id] != v {
				continue
			}

			switch lhs := ast.Unparen(assign.Lhs[i]).(type) {
			case *ast.SelectorExpr, *ast.IndexExpr, *ast.StarExpr:
				found = true
			case *ast.Ident:
				if lv, ok := c.pass.TypesInfo.ObjectOf(lhs).(*types.Var); ok && isPackageLevel(lv) {
					found = true
				}
			}
		}

		return true
	})

	return found
}

func isPackageLevel(v *types.Var) bool {
	return v.Pkg() != nil && v.Parent() == v.Pkg().Scope()
}

func isParam(sig *types.Signature, v *types.Var) bool {
	if sig.Recv() == v {
		return true
	}

	for i := 0; i < sig.Params().Len(); i++ {
		if sig.Params().At(i) == v {
			return true
		}
	}

	return false
}

// hasBody reports whether fn is a function declared with a body in the
// current package, as opposed to an interface method.
func (c *checker) hasBody(fn *types.Func) bool {
	decl := c.funcDecl(fn)

	return decl != nil && decl.Body != nil
}

func (c *checker) funcDecl(fn *types.Func) *ast.FuncDecl {
	if c.funcDecls == nil {
		c.funcDecls = map[*types.Func]*ast.FuncDecl{}

		for _, f := range c.pass.Files {
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					if obj, ok := c.pass.TypesInfo.Defs[fd.Name].(*types.Func); ok {
						c.funcDecls[obj] = fd
					}
				}
			}
		}
	}

	return c.funcDecls[fn]
}
