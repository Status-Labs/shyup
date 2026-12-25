package test

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestWorkspacesAreSeparate(t *testing.T) {
	t.Parallel()
	a := withProject(t) // WEM in "default"
	a.api("POST", "/api/tasks", object{"project": "WEM", "title": "Default secret"})
	contains(t, a.run("workspace", "create", "acme", "Acme", "Inc"), "Created workspace acme")
	contains(t, a.run("workspace", "list"), "Acme Inc")

	// With two workspaces, admin commands have to say which.
	out, err := a.tryRun("token", "list")
	if err == nil {
		t.Error("token list should ask for a workspace")
	}
	contains(t, out, "--workspace: acme, default")
	out, _ = a.tryRun("token", "list", "--workspace", "nope")
	contains(t, out, `No workspace "nope"`)

	// Names, project keys and numbers can repeat across workspaces.
	lines := strings.Split(strings.TrimSpace(a.run("token", "create", "tester", "--workspace", "acme")), "\n")
	acme := *a
	acme.token = lines[len(lines)-1]
	_, me := acme.api("GET", "/api/me", nil)
	equal(t, me, object{"name": "tester", "workspace": "acme"})
	_, reply := acme.api("GET", "/api/projects", nil)
	equal(t, reply["projects"], []any{})
	status, _ := acme.api("POST", "/api/tasks", object{"project": "WEM", "title": "x"})
	equal(t, status, 400)

	check := func(method, path string, body any) {
		t.Helper()
		if status, reply := acme.api(method, path, body); status != 404 {
			t.Errorf("%s %s reached another workspace: %d %v", method, path, status, reply)
		}
	}
	probe := func() {
		t.Helper()
		check("GET", "/api/tasks/WEM-1", nil)
		check("PATCH", "/api/tasks/WEM-1", object{"title": "Taken over"})
		check("POST", "/api/tasks/WEM-1/comments", object{"body": "Hi"})
	}
	probe()
	acme.api("POST", "/api/projects", object{"key": "WEM", "name": "Acme's own"})
	probe()
	_, task := acme.api("POST", "/api/tasks", object{"project": "WEM", "title": "Acme secret"})
	equal(t, task["ref"], "WEM-1")
	acme.api("PATCH", "/api/tasks/WEM-1", object{"status": "doing", "comment": "Acme only"})

	for who, want := range map[*app]string{a: "Default secret", &acme: "Acme secret"} {
		_, reply := who.api("GET", "/api/tasks?q=secret", nil)
		tasks := reply["tasks"].([]any)
		equal(t, len(tasks), 1)
		equal(t, tasks[0].(object)["title"], want)
		_, mcp := who.api("POST", "/mcp", object{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": object{"name": "get_task", "arguments": object{"ref": "WEM-1"}}})
		equal(t, mcp["result"].(object)["structuredContent"].(object)["title"], want)
	}
	_, detail := a.api("GET", "/api/tasks/WEM-1", nil)
	equal(t, []any{detail["status"], detail["comments"], detail["history"]}, []any{"todo", []any{}, []any{}})

	// Revoking a token leaves its namesake alone.
	a.run("token", "revoke", "tester", "--workspace", "default")
	status, _ = a.api("GET", "/api/me", nil)
	equal(t, status, 401)
	status, _ = acme.api("GET", "/api/me", nil)
	equal(t, status, 200)
}

func TestSwitchingWorkspace(t *testing.T) {
	t.Parallel()
	a := withProject(t)
	cookie := a.signIn("ada")
	a.api("POST", "/api/tasks", object{"project": "WEM", "title": "Default secret"})
	_, page, _ := a.get("/", cookie)
	if strings.Contains(page, `action="/workspace"`) {
		t.Error("someone in one workspace sees a switcher")
	}
	a.run("workspace", "create", "acme", "Acme")
	a.run("workspace", "create", "other", "Other")
	a.run("user", "add", "ada.l", "ada@example.com", "--workspace", "acme")

	switchTo := func(slug string) int {
		status, _, _ := a.post("/workspace", cookie, url.Values{"workspace": {slug}})
		return status
	}
	equal(t, switchTo("other"), 400) // she's not in it
	equal(t, switchTo("a\x00\xff"), 400)
	equal(t, switchTo("acme"), 303)
	_, page, _ = a.get("/", cookie)
	contains(t, page, "Signed in as ada.l")
	contains(t, page, "Default</button>")
	status, page, _ := a.get("/t/WEM-1", cookie)
	equal(t, status, 404)
	if strings.Contains(page, "Default secret") {
		t.Error("a task from another workspace is shown")
	}
	equal(t, switchTo("default"), 303)
	_, page, _ = a.get("/t/WEM-1", cookie)
	contains(t, page, "Default secret")

	// Leaving the workspace she's looking at signs her out; she can still sign in to the other.
	a.run("user", "remove", "ada", "--workspace", "default")
	_, _, header := a.get("/", cookie)
	equal(t, header.Get("Location"), "/login")
	contains(t, a.run("user", "list", "--workspace", "acme"), "ada@example.com")
	a.run("user", "remove", "ada.l", "--workspace", "acme")
	conn, err := pgx.Connect(context.Background(), a.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	var users int
	if err := conn.QueryRow(context.Background(), "SELECT count(*) FROM users").Scan(&users); err != nil {
		t.Fatal(err)
	}
	equal(t, users, 0)
}

// A server from before workspaces keeps its data, sessions and tokens, all in "default".
func TestUpgradeToWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newDatabase(t)
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	first, err := os.ReadFile("../internal/store/migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, string(first)+`;
		CREATE TABLE schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now());
		INSERT INTO schema_migrations (name) VALUES ('0001_init.sql');
		INSERT INTO projects (key, name, next_number) VALUES ('OLD', 'Old', 2);
		INSERT INTO tasks (project, number, title, status, priority, created_by) VALUES ('OLD', 1, 'Kept', 'todo', 'normal', 'ben');
		INSERT INTO comments (task_id, author, body) SELECT id, 'ben', 'Still here' FROM tasks;
		INSERT INTO users (name, email) VALUES ('ben', 'ben@example.com');
		INSERT INTO tokens (name, hash) VALUES ('old-agent', encode(sha256('sy_old'), 'hex'));
		INSERT INTO sessions (hash, user_id, expires_at) SELECT encode(sha256('old-session'), 'hex'), id, now() + interval '1 day' FROM users;
	`); err != nil {
		t.Fatal(err)
	}
	a := startOn(t, database)
	a.token = "sy_old"
	_, me := a.api("GET", "/api/me", nil)
	equal(t, me, object{"name": "old-agent", "workspace": "default"})
	_, page, _ := a.get("/t/OLD-1", "shyup_session=old-session")
	contains(t, page, "Kept")
	contains(t, page, "Still here")
	_, task := a.api("POST", "/api/tasks", object{"project": "OLD", "title": "Next"})
	equal(t, task["ref"], "OLD-2")
}
