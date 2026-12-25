package server

import (
	"bytes"
	"embed"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Status-Labs/shyup/internal/store"
)

// Server-rendered HTML for humans. Plain forms, no JavaScript. html/template escapes every value.

const cookieName = "shyup_session"

//go:embed templates
var templateFiles embed.FS

var pages = func() map[string]*template.Template {
	funcs := template.FuncMap{
		"day":    func(t time.Time) string { return t.Format("2006-01-02") },
		"minute": func(t time.Time) string { return t.Format("2006-01-02 15:04") },
		"orDash": func(s *string) string {
			if s == nil {
				return "–"
			}
			return *s
		},
	}
	set := map[string]*template.Template{}
	for _, name := range []string{"login", "verify", "board", "task", "notfound"} {
		set[name] = template.Must(template.New("layout.html").Funcs(funcs).
			ParseFS(templateFiles, "templates/layout.html", "templates/"+name+".html"))
	}
	return set
}()

// page is what every template gets.
type page struct {
	Title    string
	Projects []store.Project // links in the header
	Current  string          // key of the project being shown
	Session  *store.Session  // nil when signed out
	Error    string
	Data     any
}

type column struct {
	Status string
	Tasks  []store.Task
}

func (s *server) webRoutes(mux *http.ServeMux) {
	// Refuses form posts from other sites, on top of SameSite=Lax cookies.
	sameSite := http.NewCrossOriginProtection()
	handle := func(pattern string, fn http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := sameSite.Check(r); err != nil {
				sendError(w, r, &httpError{http.StatusForbidden, "Cross-origin request refused"})
				return
			}
			fn(w, r)
		})
	}
	signedIn := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, session *store.Session) error) {
		handle(pattern, func(w http.ResponseWriter, r *http.Request) {
			session, err := s.session(r)
			if err != nil {
				sendError(w, r, err)
				return
			}
			if session == nil {
				redirect(w, r, "/login")
				return
			}
			if err := fn(w, r, session); err != nil {
				sendError(w, r, err)
			}
		})
	}

	handle("GET /login", func(w http.ResponseWriter, r *http.Request) { render(w, 200, "login", page{Title: "Sign in"}) })
	handle("POST /login", s.requestLink)
	// The emailed link opens a page with a button, so mail scanners that prefetch links can't use it up.
	handle("GET /login/verify", func(w http.ResponseWriter, r *http.Request) {
		render(w, 200, "verify", page{Title: "Sign in", Data: r.URL.Query().Get("token")})
	})
	handle("POST /login/verify", s.signIn)
	handle("/logout", s.signOut)

	signedIn("GET /{$}", s.board)
	signedIn("POST /new", s.newTask)
	signedIn("POST /workspace", s.switchWorkspace)
	signedIn("GET /t/{ref}", func(w http.ResponseWriter, r *http.Request, session *store.Session) error {
		return s.taskPage(w, r, session, nil)
	})
	signedIn("POST /t/{ref}", s.updateTask)
	signedIn("/", func(w http.ResponseWriter, r *http.Request, _ *store.Session) error {
		render(w, 404, "notfound", page{Title: "Not found", Data: "Nothing at " + r.URL.Path})
		return nil
	})
}

// ---- signing in ----

func (s *server) requestLink(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		sendError(w, r, formError(err))
		return
	}
	secret, email, err := s.store.CreateLoginLink(r.Context(), r.PostForm.Get("email"))
	if err != nil {
		sendError(w, r, err)
		return
	}
	if secret != "" {
		base := s.BaseURL
		if base == "" {
			base = "http://" + r.Host
		}
		if err := s.Mailer.SendLoginLink(r.Context(), email, base+"/login/verify?token="+url.QueryEscape(secret)); err != nil {
			log.Print(err)
			render(w, http.StatusBadGateway, "login", page{Title: "Sign in", Error: "We couldn't send the email just now. Try again in a minute."})
			return
		}
	}
	// Same answer whether or not the address has an account.
	render(w, 200, "login", page{Title: "Sign in", Data: "sent"})
}

func (s *server) signIn(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		sendError(w, r, formError(err))
		return
	}
	session, err := s.store.RedeemLoginLink(r.Context(), r.PostForm.Get("token"))
	if err != nil {
		sendError(w, r, err)
		return
	}
	if session == "" {
		render(w, http.StatusBadRequest, "login", page{Title: "Sign in", Error: "That link has expired or was already used. Ask for a new one."})
		return
	}
	http.SetCookie(w, s.cookie(r, session, int(store.SessionFor.Seconds())))
	redirect(w, r, "/")
}

func (s *server) signOut(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(cookieName); err == nil {
		if err := s.store.EndSession(r.Context(), cookie.Value); err != nil {
			sendError(w, r, err)
			return
		}
	}
	http.SetCookie(w, s.cookie(r, "", -1))
	redirect(w, r, "/login")
}

func (s *server) cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.BaseURL, "https:") || r.Header.Get("X-Forwarded-Proto") == "https",
	}
}

func (s *server) session(r *http.Request) (*store.Session, error) {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return nil, nil
	}
	return s.store.Session(r.Context(), cookie.Value)
}

// ---- the board ----

func (s *server) board(w http.ResponseWriter, r *http.Request, session *store.Session) error {
	projects, err := session.Workspace.ListProjects(r.Context())
	if err != nil {
		return err
	}
	if len(projects) == 0 {
		render(w, 200, "board", page{Title: "No projects", Session: session})
		return nil
	}
	project := projects[0]
	for _, p := range projects {
		if strings.EqualFold(p.Key, r.URL.Query().Get("project")) {
			project = p
		}
	}
	open, err := session.Workspace.ListTasks(r.Context(), store.Filter{Project: project.Key, Status: "open", Limit: 500})
	if err != nil {
		return err
	}
	done, err := session.Workspace.ListTasks(r.Context(), store.Filter{Project: project.Key, Status: "done", Recent: true, Limit: 20})
	if err != nil {
		return err
	}
	columns := []column{{Status: "todo"}, {Status: "doing"}, {Status: "blocked"}, {"done", done}}
	for _, task := range open {
		for i := range columns {
			if columns[i].Status == task.Status {
				columns[i].Tasks = append(columns[i].Tasks, task)
			}
		}
	}
	render(w, 200, "board", page{
		Title: project.Name, Projects: projects, Current: project.Key, Session: session,
		Data: map[string]any{"Project": project, "Columns": columns, "Priorities": store.Priorities},
	})
	return nil
}

func (s *server) switchWorkspace(w http.ResponseWriter, r *http.Request, _ *store.Session) error {
	if err := r.ParseForm(); err != nil {
		return formError(err)
	}
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return err
	}
	if err := s.store.SwitchWorkspace(r.Context(), cookie.Value, r.PostForm.Get("workspace")); err != nil {
		return err
	}
	redirect(w, r, "/")
	return nil
}

func (s *server) newTask(w http.ResponseWriter, r *http.Request, session *store.Session) error {
	input, err := formInput(r, "project", "title", "body", "priority", "assignee")
	if err != nil {
		return err
	}
	task, err := session.Workspace.CreateTask(r.Context(), session.Name, input)
	if err != nil {
		return err
	}
	redirect(w, r, "/t/"+task.Ref)
	return nil
}

func (s *server) updateTask(w http.ResponseWriter, r *http.Request, session *store.Session) error {
	input, err := formInput(r, "status", "priority", "assignee", "comment")
	if err != nil {
		return err
	}
	task, err := session.Workspace.UpdateTask(r.Context(), session.Name, r.PathValue("ref"), input)
	if err != nil {
		return s.taskPage(w, r, session, err)
	}
	redirect(w, r, "/t/"+task.Ref)
	return nil
}

// taskPage shows a task, with the problem from a failed update if there is one.
func (s *server) taskPage(w http.ResponseWriter, r *http.Request, session *store.Session, problem error) error {
	if problem != nil && !store.IsCallerError(problem) {
		return problem
	}
	task, err := session.Workspace.GetTask(r.Context(), r.PathValue("ref"))
	if store.IsCallerError(err) {
		var missing *store.NotFoundError
		status := http.StatusBadRequest
		if errors.As(err, &missing) {
			status = http.StatusNotFound
		}
		render(w, status, "notfound", page{Title: "Not found", Session: session, Data: err.Error()})
		return nil
	}
	if err != nil {
		return err
	}
	projects, err := session.Workspace.ListProjects(r.Context())
	if err != nil {
		return err
	}
	status, message := http.StatusOK, ""
	if problem != nil {
		status, message = http.StatusBadRequest, problem.Error()
	}
	render(w, status, "task", page{
		Title: task.Ref + " " + task.Title, Projects: projects, Current: task.Project, Session: session, Error: message,
		Data: map[string]any{"Task": task, "Statuses": store.Statuses, "Priorities": store.Priorities},
	})
	return nil
}

// ---- helpers ----

// formInput collects the submitted fields. Ones the form didn't have are left out.
func formInput(r *http.Request, fields ...string) (store.Input, error) {
	if err := r.ParseForm(); err != nil {
		return nil, formError(err)
	}
	input := store.Input{}
	for _, field := range fields {
		if r.PostForm.Has(field) {
			input[field] = r.PostForm.Get(field)
		}
	}
	return input, nil
}

func formError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return err
	}
	return &httpError{http.StatusBadRequest, "Body must be a valid form"}
}

func render(w http.ResponseWriter, status int, name string, data page) {
	var html bytes.Buffer
	if err := pages[name].Execute(&html, data); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	html.WriteTo(w)
}

func redirect(w http.ResponseWriter, r *http.Request, location string) {
	http.Redirect(w, r, location, http.StatusSeeOther)
}
