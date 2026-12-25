package test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
)

func withProject(t *testing.T) *app {
	a := start(t)
	if status, reply := a.api("POST", "/api/projects", object{"key": "wem", "name": "WeMail"}); status != 201 {
		t.Fatal(status, reply)
	}
	return a
}

func TestAPI(t *testing.T) {
	t.Parallel()
	a := withProject(t)

	t.Run("needs a valid token", func(t *testing.T) {
		req, _ := http.NewRequest("GET", a.url+"/api/tasks", nil)
		req.Header.Set("Authorization", "Bearer sy_nope")
		status, body, _ := a.do(req)
		equal(t, status, 401)
		contains(t, body, "Missing or invalid token")
		_, me := a.api("GET", "/api/me", nil)
		equal(t, me, object{"name": "tester", "workspace": "default"})
	})

	t.Run("creates, updates, comments on and closes a task", func(t *testing.T) {
		status, task := a.api("POST", "/api/tasks", object{"project": "wem", "title": "Add <retries> & more", "priority": "high"})
		equal(t, status, 201)
		equal(t, []any{task["ref"], task["number"], task["status"], task["created_by"], task["assignee"], task["title"]},
			[]any{"WEM-1", 1, "todo", "tester", nil, "Add <retries> & more"})

		status, task = a.api("PATCH", "/api/tasks/wem-1", object{"status": "doing", "assignee": "claude@wemail", "comment": "On it"})
		equal(t, status, 200)
		equal(t, []any{task["status"], task["assignee"], task["closed_at"]}, []any{"doing", "claude@wemail", nil})

		_, done := a.api("PATCH", "/api/tasks/WEM-1", object{"status": "done"})
		_, dropped := a.api("PATCH", "/api/tasks/WEM-1", object{"status": "dropped"})
		if done["closed_at"] == nil {
			t.Error("a done task has no closed_at")
		}
		equal(t, dropped["closed_at"], done["closed_at"])

		_, detail := a.api("GET", "/api/tasks/WEM-1", nil)
		comment := detail["comments"].([]any)[0].(object)
		equal(t, []any{comment["author"], comment["body"]}, []any{"tester", "On it"})
		change := detail["history"].([]any)[0].(object)["change"]
		equal(t, change, object{"status": []any{"todo", "doing"}, "assignee": []any{nil, "claude@wemail"}})

		_, reopened := a.api("PATCH", "/api/tasks/WEM-1", object{"status": "todo", "assignee": nil, "priority": nil})
		equal(t, []any{reopened["closed_at"], reopened["assignee"], reopened["priority"]}, []any{nil, nil, "high"})
	})

	t.Run("updating to the same values records nothing", func(t *testing.T) {
		_, task := a.api("POST", "/api/tasks", object{"project": "WEM", "title": "Same"})
		path := "/api/tasks/" + task["ref"].(string)
		a.api("PATCH", path, object{"title": "Same", "status": "todo", "assignee": ""})
		_, detail := a.api("GET", path, nil)
		equal(t, []any{detail["history"], detail["comments"], detail["updated_at"]}, []any{[]any{}, []any{}, task["updated_at"]})
	})

	t.Run("filters", func(t *testing.T) {
		a.api("POST", "/api/projects", object{"key": "FIL", "name": "Filters"})
		a.api("POST", "/api/tasks", object{"project": "FIL", "title": "Later", "priority": "low"})
		a.api("POST", "/api/tasks", object{"project": "FIL", "title": "Bounces 100% handled", "assignee": "ada"})
		a.api("POST", "/api/tasks", object{"project": "FIL", "title": "Shipped", "status": "done"})
		a.api("POST", "/api/tasks", object{"project": "FIL", "title": "Now", "priority": "high"})
		for query, want := range map[string][]string{
			"status=open":           {"FIL-4", "FIL-2", "FIL-1"},
			"status=done":           {"FIL-3"},
			"assignee=ada":          {"FIL-2"},
			"q=BOUNCES":             {"FIL-2"},
			"q=100%25":              {"FIL-2"},
			"q=_":                   {},
			"limit=1":               {"FIL-4"},
			"limit=nonsense&q=ship": {"FIL-3"},
		} {
			_, reply := a.api("GET", "/api/tasks?project=fil&"+query, nil)
			refs := []string{}
			for _, task := range reply["tasks"].([]any) {
				refs = append(refs, task.(object)["ref"].(string))
			}
			if !slices.Equal(refs, want) {
				t.Errorf("%s: got %v, want %v", query, refs, want)
			}
		}
	})

	t.Run("explains bad input", func(t *testing.T) {
		for _, c := range []struct {
			method, path string
			body         any
			status       int
			message      string
		}{
			{"POST", "/api/tasks", object{"project": "NOPE", "title": "x"}, 400, "No project NOPE. Projects: "},
			{"POST", "/api/tasks", object{"project": "WEM"}, 400, `"title" is required`},
			{"POST", "/api/tasks", object{"project": "WEM", "title": " "}, 400, `"title" can't be empty`},
			{"POST", "/api/tasks", object{"project": "WEM", "title": "a\x00b"}, 400, "null characters"},
			{"POST", "/api/tasks", object{"project": "WEM", "title": strings.Repeat("é", 201)}, 400, "longer than 200"},
			{"POST", "/api/tasks", []string{"x"}, 400, "Expected a JSON object"},
			{"POST", "/api/tasks", nil, 400, "Expected a JSON object"},
			{"POST", "/api/projects", object{"key": "WEM", "name": "Again"}, 400, "Project WEM already exists"},
			{"POST", "/api/projects", object{"key": "1", "name": "x"}, 400, "2-10 letters or digits"},
			{"PATCH", "/api/tasks/WEM-1", object{"status": "finished"}, 400, `"status" must be one of: todo`},
			{"PATCH", "/api/tasks/WEM-1", object{"assignee": 5}, 400, `"assignee" must be a string`},
			{"POST", "/api/tasks/WEM-1/comments", object{}, 400, `"body" is required`},
			{"GET", "/api/tasks?status=nope", nil, 400, `"status" must be one of`},
			{"GET", "/api/tasks?q=%00", nil, 400, "null characters"},
			{"GET", "/api/tasks/WEM-99", nil, 404, "No task WEM-99"},
			{"GET", "/api/tasks/WEM-99999999999999999999", nil, 404, "No task WEM-"},
			{"GET", "/api/tasks/what", nil, 400, "isn't a task ref"},
			{"DELETE", "/api/tasks/WEM-1", nil, 404, "No route DELETE"},
			{"POST", "/api/tasks", object{"title": strings.Repeat("x", 1_000_001)}, 413, "too large"},
		} {
			status, reply := a.api(c.method, c.path, c.body)
			if message, _ := reply["error"].(string); status != c.status || !strings.Contains(message, c.message) {
				t.Errorf("%s %s: got %d %q, want %d %q", c.method, c.path, status, message, c.status, c.message)
			}
		}
	})

	t.Run("concurrent creates get different numbers", func(t *testing.T) {
		a.api("POST", "/api/projects", object{"key": "RACE", "name": "Race"})
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { a.api("POST", "/api/tasks", object{"project": "RACE", "title": "x"}) })
		}
		wg.Wait()
		_, reply := a.api("GET", "/api/tasks?project=RACE", nil)
		seen := map[any]bool{}
		for _, task := range reply["tasks"].([]any) {
			seen[task.(object)["number"]] = true
		}
		if len(seen) != 20 || !seen[1.0] || !seen[20.0] {
			t.Errorf("numbers: %v", seen)
		}
	})

	t.Run("health", func(t *testing.T) {
		for _, path := range []string{"/healthz", "/readyz"} {
			status, _, _ := a.get(path, "")
			equal(t, status, 200)
		}
	})
}

func TestMCP(t *testing.T) {
	t.Parallel()
	a := withProject(t)
	rpc := func(method string, params any) object {
		_, reply := a.api("POST", "/mcp", object{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		equal(t, reply["id"], 1)
		result, _ := reply["result"].(object)
		return result
	}
	call := func(name string, args object) object {
		return rpc("tools/call", object{"name": name, "arguments": args})
	}

	result := rpc("initialize", object{"protocolVersion": "2025-03-26", "capabilities": object{}, "clientInfo": object{"name": "t"}})
	equal(t, result["protocolVersion"], "2025-03-26")

	names := []string{}
	for _, tool := range rpc("tools/list", nil)["tools"].([]any) {
		names = append(names, tool.(object)["name"].(string))
	}
	equal(t, names, []string{"list_projects", "list_tasks", "get_task", "create_task", "update_task", "add_comment", "close_task", "create_project"})

	created := call("create_task", object{"project": "WEM", "title": "From an agent"})["structuredContent"].(object)
	args := object{"ref": created["ref"], "comment": "Shipped in #12"}
	equal(t, call("close_task", args)["structuredContent"].(object)["status"], "done")
	equal(t, len(call("list_tasks", object{"status": "open"})["structuredContent"].(object)["tasks"].([]any)), 0)

	for ref, want := range map[any]string{"WEM-404": "No task WEM-404", nil: "isn't a task ref"} {
		result = call("get_task", object{"ref": ref})
		equal(t, result["isError"], true)
		contains(t, result["content"].([]any)[0].(object)["text"].(string), want)
	}

	// Notifications get no response body.
	req, _ := http.NewRequest("POST", a.url+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	req.Header.Set("Authorization", "Bearer "+a.token)
	status, body, _ := a.do(req)
	equal(t, []any{status, body}, []any{202, ""})
	status, _, _ = a.get("/mcp", "")
	equal(t, status, 405)
}

func TestCLI(t *testing.T) {
	t.Parallel()
	a := start(t)
	contains(t, a.run("project", "create", "WEM", "WeMail", "App", "--description", "Email"), "Created project WEM.")
	contains(t, a.run("projects"), "WEM      WeMail App")
	contains(t, a.run("add", "WEM", "Write", "the", "docs", "--priority", "low", "--assignee", "ada"), "Created WEM-1")
	contains(t, a.run("tasks", "--project", "WEM", "--status", "todo"), "Write the docs  (ada)")
	contains(t, a.run("update", "--assignee", "", "WEM-1", "--status=doing"), "doing    Write the docs\n")
	a.run("comment", "WEM-1", "--", "--half", "done")
	contains(t, a.run("show", "WEM-1"), "--half done")
	contains(t, a.run("close", "WEM-1", "Not", "needed", "--dropped"), "Closed WEM-1 as dropped.")
	contains(t, a.run("tasks", "--status", "open"), "No tasks.")

	for want, args := range map[string][]string{
		"No task WEM-9":        {"show", "WEM-9"},
		"Unknown command":      {"dance"},
		"not defined":          {"tasks", "--colour", "red"},
		"Usage: shyup comment": {"comment", "WEM-1"},
		"already exists":       {"token", "create", "tester"},
	} {
		out, err := a.tryRun(args...)
		if err == nil {
			t.Errorf("shyup %v should fail", args)
		}
		contains(t, out, want)
	}

	// A revoked token stops working, and its name can be used again.
	a.run("token", "revoke", "tester")
	out, _ := a.tryRun("projects")
	contains(t, out, "Missing or invalid token")
	contains(t, a.run("token", "create", "tester"), "sy_")
	contains(t, a.run("token", "list"), "revoked")
}

func TestSignIn(t *testing.T) {
	t.Parallel()
	a := start(t)
	a.run("user", "add", "ada", "Ada@Example.com")
	_, _, header := a.get("/", "")
	equal(t, header.Get("Location"), "/login")

	token := a.loginToken("ada@example.com ")
	// Opening the link alone (as a mail scanner would) doesn't use it up.
	status, page, _ := a.get("/login/verify?token="+token, "")
	equal(t, status, 200)
	contains(t, page, token)

	// Used by several requests at once, it still works only once.
	var wg sync.WaitGroup
	var mu sync.Mutex
	statuses := map[int]int{}
	cookie := ""
	for range 8 {
		wg.Go(func() {
			status, _, header := a.post("/login/verify", "", url.Values{"token": {token}})
			mu.Lock()
			defer mu.Unlock()
			statuses[status]++
			if status == 303 {
				cookie, _, _ = strings.Cut(header.Get("Set-Cookie"), ";")
			}
		})
	}
	wg.Wait()
	equal(t, statuses, map[int]int{303: 1, 400: 7})
	_, page, _ = a.get("/", cookie)
	contains(t, page, "Signed in as ada")

	// Unknown addresses, and asking again within a minute, look the same and send nothing.
	before := a.log.String()
	for _, email := range []string{"nobody@example.com", "ada@example.com", "\xff\x00"} {
		_, page, _ := a.post("/login", "", url.Values{"email": {email}})
		contains(t, page, "Check your email")
	}
	equal(t, a.log.String(), before)

	a.run("user", "remove", "ada")
	_, _, header = a.get("/", cookie)
	equal(t, header.Get("Location"), "/login")
}

func TestBoard(t *testing.T) {
	t.Parallel()
	a := withProject(t)
	cookie := a.signIn("ada")

	_, _, header := a.post("/new", cookie, url.Values{
		"project": {"WEM"}, "title": {"<script>alert(1)</script>"}, "body": {`"quoted" & <b>`}, "priority": {"high"}, "assignee": {""},
	})
	equal(t, header.Get("Location"), "/t/WEM-1")
	for _, path := range []string{"/", "/?project=wem", "/t/WEM-1"} {
		status, page, _ := a.get(path, cookie)
		equal(t, status, 200)
		contains(t, page, "&lt;script&gt;alert(1)&lt;/script&gt;")
		if strings.Contains(page, "<script") || strings.Contains(page, "ZgotmplZ") {
			t.Errorf("%s isn't escaped properly:\n%s", path, page)
		}
	}

	update := url.Values{"status": {"doing"}, "priority": {"high"}, "assignee": {"ada"}, "comment": {"Started"}}
	status, _, _ := a.post("/t/WEM-1", cookie, update)
	equal(t, status, 303)
	_, page, _ := a.get("/t/WEM-1", cookie)
	contains(t, page, "Started")
	contains(t, page, "status: todo → doing")
	contains(t, page, "assignee: – → ada")
	contains(t, page, "<option selected>doing</option>")

	// Another site can't post with someone's cookie.
	status, _, _ = a.post("/t/WEM-1", cookie, update, "Origin", "https://evil.example")
	equal(t, status, 403)

	status, page, _ = a.post("/t/WEM-1", cookie, url.Values{"status": {"nope"}})
	equal(t, status, 400)
	contains(t, page, "must be one of")
	status, page, _ = a.get("/t/WEM-99", cookie)
	equal(t, status, 404)
	contains(t, page, "No task WEM-99")
	status, _, _ = a.get("/nowhere", cookie)
	equal(t, status, 404)

	a.get("/logout", cookie)
	_, _, header = a.get("/", cookie)
	equal(t, header.Get("Location"), "/login")
}

func TestEmailThroughWeMail(t *testing.T) {
	t.Parallel()
	type sent struct {
		auth string
		body object
	}
	messages := make(chan sent, 1)
	reply := http.StatusCreated
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body object
		json.NewDecoder(r.Body).Decode(&body)
		messages <- sent{r.Header.Get("Authorization"), body}
		w.Header().Set("Location", "/login")
		w.WriteHeader(reply)
	}))
	defer fake.Close()
	a := start(t, "SHYUP_BASE_URL=https://tasks.example.com/", "SHYUP_WEMAIL_URL="+fake.URL,
		"SHYUP_WEMAIL_API_KEY=wm_test", "SHYUP_WEMAIL_INBOX_ID=ibx_1")
	a.run("user", "add", "ben", "ben@example.com")
	a.post("/login", "", url.Values{"email": {"ben@example.com"}})
	message := <-messages
	equal(t, []any{message.auth, message.body["inbox_id"], message.body["to"]}, []any{"Bearer wm_test", "ibx_1", []any{"ben@example.com"}})
	contains(t, message.body["text"].(string), "https://tasks.example.com/login/verify?token=")

	// A redirect to a login page isn't a sent email.
	reply = http.StatusFound
	a.run("user", "add", "eve", "eve@example.com")
	status, page, _ := a.post("/login", "", url.Values{"email": {"eve@example.com"}})
	equal(t, status, 502)
	contains(t, page, "couldn&#39;t send the email")
	if strings.Contains(a.log.String(), "token=") {
		t.Error("the sign-in link is in the log")
	}
}

func TestEmailOverSMTP(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprint(conn, "220 test ESMTP\r\n")
		var all strings.Builder
		inData := false
		for lines := bufio.NewScanner(conn); lines.Scan(); {
			line := lines.Text()
			all.WriteString(line + "\n")
			switch {
			case inData && line == ".":
				inData = false
				received <- all.String()
				fmt.Fprint(conn, "250 ok\r\n")
			case inData:
			case line == "DATA":
				inData = true
				fmt.Fprint(conn, "354 go\r\n")
			default:
				fmt.Fprint(conn, "250 ok\r\n")
			}
		}
	}()
	a := start(t, "SHYUP_BASE_URL=https://tasks.example.com", "SHYUP_SMTP_URL=smtp://"+listener.Addr().String(),
		"SHYUP_SMTP_FROM=Shyup <shyup@example.com>")
	a.run("user", "add", "ben", "ben@example.com")
	status, _, _ := a.post("/login", "", url.Values{"email": {"ben@example.com"}})
	equal(t, status, 200)
	message := <-received
	contains(t, message, "MAIL FROM:<shyup@example.com>")
	contains(t, message, "RCPT TO:<ben@example.com>")
	contains(t, message, "https://tasks.example.com/login/verify?token=")
}
