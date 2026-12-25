// Package test runs the real binary against a throwaway Postgres database.
package test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	binary      string
	databaseURL = "postgres://shyup:shyup@127.0.0.1:5434/shyup?sslmode=disable" // compose.yaml
)

func TestMain(m *testing.M) {
	if custom := os.Getenv("SHYUP_TEST_DATABASE_URL"); custom != "" {
		databaseURL = custom
	}
	dir, err := os.MkdirTemp("", "shyup-test-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "shyup")
	if out, err := exec.Command("go", "build", "-race", "-o", binary, "../cmd/shyup").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type app struct {
	t        *testing.T
	url      string
	token    string
	database string
	env      []string
	log      logFile
}

// logFile is the server's stderr. The server writes to the file itself, so a line logged before a
// response is there by the time the response arrives.
type logFile struct{ *os.File }

func (f logFile) String() string {
	raw, err := os.ReadFile(f.Name())
	if err != nil {
		return err.Error()
	}
	return string(raw)
}

func start(t *testing.T, extraEnv ...string) *app {
	t.Helper()
	return startOn(t, newDatabase(t), extraEnv...)
}

func startOn(t *testing.T, database string, extraEnv ...string) *app {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	a := &app{t: t, database: database, log: logFile{file}}
	// Never let a developer's real settings leak into tests.
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "SHYUP_") && !strings.HasPrefix(pair, "DATABASE_URL=") {
			a.env = append(a.env, pair)
		}
	}
	a.env = append(a.env, "DATABASE_URL="+database, "PORT=0", "HOST=127.0.0.1",
		"GORACE=atexit_sleep_ms=0") // race builds otherwise wait a second before exiting
	a.env = append(a.env, extraEnv...)
	lines := strings.Split(strings.TrimSpace(a.run("token", "create", "tester")), "\n")
	a.token = lines[len(lines)-1]

	cmd := exec.Command(binary, "serve")
	cmd.Env = a.env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = a.log.File
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		if err := cmd.Wait(); err != nil {
			t.Errorf("server didn't stop cleanly: %v\n%s", err, a.log)
		}
	})
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() {
		t.Fatalf("server didn't start:\n%s", a.log)
	}
	a.url = strings.TrimPrefix(scanner.Text(), "Shyup listening on ")
	a.env = append(a.env, "SHYUP_URL="+a.url, "SHYUP_TOKEN="+a.token)
	return a
}

func newDatabase(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("tests need Postgres: run `just db-up`, or set SHYUP_TEST_DATABASE_URL (%v)", err)
	}
	name := fmt.Sprintf("shyup_test_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		conn.Close(context.Background())
	})
	u, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func (a *app) tryRun(args ...string) (string, error) {
	cmd := exec.Command(binary, args...)
	cmd.Env = a.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (a *app) run(args ...string) string {
	a.t.Helper()
	out, err := a.tryRun(args...)
	if err != nil {
		a.t.Fatalf("shyup %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

type object = map[string]any

// api sends JSON with the test token and returns the status and decoded reply.
func (a *app) api(method, path string, body any) (int, object) {
	a.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		a.t.Fatal(err)
	}
	req, _ := http.NewRequest(method, a.url+path, bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer "+a.token)
	status, raw, _ := a.do(req)
	var reply object
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		a.t.Fatalf("%s %s: not JSON: %s", method, path, raw)
	}
	return status, reply
}

func (a *app) do(req *http.Request) (int, string, http.Header) {
	a.t.Helper()
	noRedirects := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noRedirects.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return res.StatusCode, string(raw), res.Header
}

func (a *app) get(path, cookie string) (int, string, http.Header) {
	a.t.Helper()
	req, _ := http.NewRequest("GET", a.url+path, nil)
	req.Header.Set("Cookie", cookie)
	return a.do(req)
}

func (a *app) post(path, cookie string, form url.Values, headers ...string) (int, string, http.Header) {
	a.t.Helper()
	req, _ := http.NewRequest("POST", a.url+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", cookie)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return a.do(req)
}

var linkToken = regexp.MustCompile(`/login/verify\?token=(\S+)`)

// loginToken asks for a sign-in link and reads it from the server's log.
func (a *app) loginToken(email string) string {
	a.t.Helper()
	a.post("/login", "", url.Values{"email": {email}})
	matches := linkToken.FindAllStringSubmatch(a.log.String(), -1)
	if len(matches) == 0 {
		a.t.Fatalf("no sign-in link in the log:\n%s", a.log)
	}
	return matches[len(matches)-1][1]
}

func (a *app) signIn(name string) (cookie string) {
	a.t.Helper()
	a.run("user", "add", name, name+"@example.com")
	_, _, header := a.post("/login/verify", "", url.Values{"token": {a.loginToken(name + "@example.com")}})
	cookie, _, _ = strings.Cut(header.Get("Set-Cookie"), ";")
	if cookie == "" {
		a.t.Fatal("signing in set no cookie")
	}
	return cookie
}

func contains(t *testing.T, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Errorf("want %q in:\n%s", want, text)
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if !bytes.Equal(g, w) {
		t.Errorf("got %s, want %s", g, w)
	}
}
