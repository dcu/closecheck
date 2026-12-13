# closecheck

`closecheck` is a static code analyzer which checks whether a return value that implements `io.Closer` is correctly closed

## Install

```bash
$ go install github.com/dcu/closecheck@latest
```

## QuickStart

```bash
$ closecheck package/...
```

## Analyzer

`closecheck` checks that a returned `io.Closer` is not ignored since that's a common cause of bugs and leaks in Go applications. Specially when dealing with `*http.Response.Body`

For example, the following code is reported as an error:

```go
_, err := http.Get("https://www.google.com")
...
```
Because the response body must be closed.

The checker detects whether the returned struct has a field that implements `io.Closer` or not. In the previous case the `*http.Response` struct has a field called `Body` which implements `io.Closer`. Structs that have their own `Close` method, and `*http.Request` (whose body is closed by the transport or the server), are not checked field by field.

### What counts as closed

A value is considered handled, and isn't reported, when anywhere in the enclosing function (including closures, loops and branches):

- its `Close` or `CloseWithError` method is called, or used as a method value (`defer must(f.Close)`);
- it's returned, or assigned to a named result;
- it's stored somewhere that outlives the function: a struct, slice or map literal, a field, a map or slice element, a package variable, a channel, or `append`;
- it's passed to a function whose parameter is itself a closer (`func closeIt(c io.Closer)`, `func drain(res *http.Response)`), a type parameter, or a non-variadic `interface{}`;
- its address is taken;
- the call also returns a function (`conn, cleanup := setup()`), which is assumed to close it;
- it's discarded explicitly with `_ = f()`.

Assignments to other local variables are followed: `body := res.Body; defer body.Close()` is fine.

Variables are tracked by identity, so shadowed variables with the same name don't mask each other, and every leak in a function is reported, not only the first one.

### Closers the caller doesn't own

These don't need to be closed and aren't reported:

- `io.NopCloser`, `ioutil.NopCloser`;
- the pipes of `(*exec.Cmd).StdoutPipe`, `StderrPipe` and `StdinPipe`, which `Wait` closes;
- `(*httptest.ResponseRecorder).Result`;
- the read side of `io.Pipe`;
- `debug/elf.NewFile` and its `macho`, `pe` and `plan9obj` siblings, whose `Close` has no effect;
- getters: functions of the current package that only return a field, a parameter or a package variable, and methods of other packages (or interface methods) with no parameters whose name doesn't start with an acquiring verb like `Open`, `New`, `Dial`, `Accept`, `Next` or `Get` (so `(*tls.Conn).NetConn()` is a getter, `listener.Accept()` is not);
- functions of the current package that release what they return on every path, like a helper that reads and closes a response body but still returns the response for its status code;
- `net/http.MaxBytesReader`, which wraps a request body the server closes, and the parts returned by `(*multipart.Reader).NextPart`, which the reader closes;
- the `compress/gzip`, `zlib`, `flate` and `lzw` readers, whose `Close` releases nothing (their writers are still checked: `Close` flushes them);
- the body of a response from `net/http.ReadResponse`, which reads from the caller's reader: closing it only drains it;
- `golang.org/x/image/font.Face` and its `opentype` and `basicfont` faces, whose `Close` releases nothing;
- test doubles, in test files and in files named like `*mock*`, `*fake*` or `*stub*`: values of types, and results of functions, named `Mock…`, `Fake…` or `Stub…`, or from packages named `mock`, `mocks`, `fake`, `fakes`, `stub` or `stubs`.

Besides `Close` and `CloseWithError`, `Send` and `Abort` release a ClickHouse `driver.Batch` (`github.com/ClickHouse/clickhouse-go/v2/lib/driver`).

When a variable holding a closer is assigned again, the first value must be released before it's replaced.

Generated files are skipped.

### Checking every path (experimental)

With `-check-paths`, a closer that is closed somewhere must also be closed on every path that returns after obtaining it. This catches the most common leak, an early return before the deferred `Close`:

```go
res, err := http.Get(url)
if err != nil {
	return err
}
if res.StatusCode != http.StatusOK {
	return errBadStatus // res.Body is not closed on the path that returns here
}
defer res.Body.Close()
```

It also catches a loop that skips to its next iteration without closing what it obtained, as in a retry loop that gives up on a response.

Paths where the error returned with the closer is non-nil (`err != nil`, `errors.Is(err, …)`, or a helper of the package whose body is a single return that is only true for a non-nil error, like `return err != nil && strings.Contains(err.Error(), "conflict")`, while `err` isn't reassigned) or where the closer is `nil` are ignored, as are paths that end in `panic`, `os.Exit`, `log.Fatal` or `t.Fatal`. Writers whose `Close` only flushes data aren't checked on error paths, where their output is discarded anyway: the `compress/gzip`, `zlib`, `flate` and `lzw` writers, `archive/zip` and `archive/tar` writers, `mime/multipart` and `mime/quotedprintable` writers, `gopkg.in/yaml.v3.Encoder` and `github.com/xuri/excelize/v2.File`.

### Performance

`closecheck` doesn't use analysis facts, so drivers like `go vet`, `golangci-lint` and the standalone binary only analyze the packages being checked, loading their dependencies from export data instead of type-checking them from source.
