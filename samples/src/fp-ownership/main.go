// Package main hands its closers to other functions, or gets closers it
// doesn't own; none of these should be reported.
package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"database/sql"
	"debug/elf"
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"

	"golang.org/x/image/font"
)

func closeQuietly(c io.Closer) {
	_ = c.Close()
}

func drainAndClose(res *http.Response) {
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
}

func keep[T any](v T) T {
	return v
}

func register(v interface{}) {}

// passed to functions whose parameter is itself a closer
func handOff() {
	f, _ := os.Open("a")
	defer closeQuietly(f)

	res, _ := http.Get("https://example.com")
	defer drainAndClose(res)

	conn, _ := net.Dial("tcp", "example.com:443")
	tlsConn := tls.Client(conn, &tls.Config{})
	defer tlsConn.Close()
}

// passed to a generic function or one taking interface{}
func genericAndAny() {
	f, _ := os.Open("g")
	_ = keep(f)

	g, _ := os.Open("h")
	register(g)
}

// a file used as a request body is closed by the transport
func requestBody() {
	f, _ := os.Open("upload")
	req, _ := http.NewRequest(http.MethodPost, "https://example.com", f)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
}

// *http.Request has an io.ReadCloser Body, but its holder doesn't own it
func newRequest() *http.Request {
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	_ = req.Header

	return nil
}

// closers that don't need closing
func noNeedToClose(rec *httptest.ResponseRecorder, cmd *exec.Cmd) {
	rc := ioutil.NopCloser(bytes.NewReader(nil))
	_, _ = io.ReadAll(rc)

	rc2 := io.NopCloser(bytes.NewReader(nil))
	_, _ = io.ReadAll(rc2)

	res := rec.Result()
	_ = res.StatusCode

	out, _ := cmd.StdoutPipe()
	_ = cmd.Start()
	_, _ = io.ReadAll(out)
	_ = cmd.Wait()

	r, w := io.Pipe()
	go func() {
		defer w.Close()
	}()
	_, _ = io.ReadAll(r)
}

// a getter returns a closer owned by its receiver
func getters(c *tls.Conn) {
	raw := c.NetConn()
	_ = raw.LocalAddr()
}

type app struct {
	db *sql.DB
}

func (a *app) DB() *sql.DB {
	return a.db
}

var defaultDB *sql.DB

func getDB() *sql.DB {
	return defaultDB
}

func pick(a, b *sql.DB, first bool) *sql.DB {
	if first {
		return a
	}

	return b
}

// same-package functions that return a field, a global or a parameter
func borrowed(a *app) {
	db := a.DB()
	_ = db.Ping()

	db2 := getDB()
	_ = db2.Ping()

	db3 := pick(a.db, defaultDB, true)
	_ = db3.Ping()
}

// a struct with its own Close method closes its fields itself
type client struct {
	Conn net.Conn
}

func (c *client) Close() {
	_ = c.Conn.Close()
}

func newClient() *client {
	return &client{}
}

func structWithCloseMethod() {
	c := newClient()
	defer c.Close()
}

// Close has no effect on an ELF file created from a reader
func elfFromReader(data []byte) {
	ef, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return
	}

	_ = ef.Section(".text")
}

// `_ = f()` deliberately ignores a closer that manages itself
func selfManaged() {
	_ = serve()
}

func serve() net.Conn {
	c, _ := net.Dial("tcp", "example.com:80")

	return c
}

// the returned cleanup function closes the closers
func setup() (net.Conn, net.Conn, func()) {
	a, b := net.Pipe()

	return a, b, func() {
		a.Close()
		b.Close()
	}
}

func withCleanup() {
	a, b, done := setup()
	defer done()

	_, _ = a.Write(nil)
	_, _ = b.Read(nil)
}

// an interface getter returns a closer owned by the implementation
type session interface {
	getConn() net.Conn
}

func interfaceGetter(s session) {
	_ = s.getConn().LocalAddr()
}

// captured by a closure that outlives the function
func newHandler(path string) (func() string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	return func() string { return f.Name() }, nil
}

func storedHandler(path string) func() string {
	f, _ := os.Open(path)
	h := func() string { return f.Name() }

	return h
}

// copied into a package variable through a dereference
var lastResult sql.Rows

func rowsFromQuery() *sql.Rows {
	rows, _ := defaultDB.Query("SELECT 1")

	return rows
}

func derefIntoGlobal() {
	lastResult = *rowsFromQuery()
}

// the call is expected to fail, so the closer is nil
type assertions struct{}

func (assertions) ErrorIs(err, target error) {}
func (assertions) Error(err error)           {}
func (assertions) Equal(want, got any)       {}

func expectedErrors(c assertions) {
	_, err := os.Open("missing")
	c.ErrorIs(err, os.ErrNotExist)

	res, err := http.Get("bad://url")
	c.Error(err)
	_ = res

	_, err = os.Open("missing")
	c.Equal(os.ErrNotExist, err)
}

// closers that release nothing, or that wrap a closer owned by someone else
func wrappers(w http.ResponseWriter, r *http.Request, body io.Reader) {
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(nil)

	gz, err := gzip.NewReader(body)
	if err != nil {
		return
	}
	_, _ = io.ReadAll(gz)

	mr := multipart.NewReader(body, "boundary")
	for {
		part, err := mr.NextPart()
		if err != nil {
			return
		}
		_, _ = io.ReadAll(part)
	}
}

// getOrCreate caches the client before returning it
var cachedConn net.Conn

func getOrCreateConn() (net.Conn, error) {
	if cachedConn != nil {
		return cachedConn, nil
	}

	conn, err := net.Dial("tcp", "example.com:80")
	if err != nil {
		return nil, err
	}

	cachedConn = conn

	return conn, nil
}

func useCachedConn() {
	_, err := getOrCreateConn()
	if err != nil {
		return
	}
}

// the helper reads and closes the body, and returns the response for its
// status and headers (seen in the wild)
func readBody(res *http.Response) ([]byte, error) {
	defer res.Body.Close()

	return io.ReadAll(res.Body)
}

func execute(req *http.Request) ([]byte, *http.Response, error) {
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("execute: %w", err)
	}

	body, err := readBody(res)
	if err != nil {
		return nil, res, err
	}

	return body, res, nil
}

func useExecute(req *http.Request) int {
	_, res, err := execute(req)
	if err != nil {
		return 0
	}

	return res.StatusCode
}

func main() {}

// the body of a response read from a connection only drains the reader when
// closed: the connection is released by whoever owns it
func readConnectResponse(conn net.Conn) error {
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("refused: %s", res.Status)
	}

	return nil
}

// closing a font face releases nothing
func fontFace() font.Face {
	return font.NewFace()
}

func drawWithFace() {
	face := fontFace()
	_ = face
}
