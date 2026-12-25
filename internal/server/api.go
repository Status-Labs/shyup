package server

import (
	"net/http"
	"strconv"

	"github.com/Status-Labs/shyup/internal/store"
)

func (s *server) apiRoutes(mux *http.ServeMux) {
	handle := func(pattern string, fn func(r *http.Request, actor string) (int, any, error)) {
		mux.HandleFunc(pattern, s.json(func(r *http.Request) (int, any, error) {
			actor, err := s.authenticate(r)
			if err != nil {
				return 0, nil, err
			}
			return fn(r, actor)
		}))
	}

	handle("GET /api/me", func(_ *http.Request, actor string) (int, any, error) {
		return http.StatusOK, map[string]string{"name": actor}, nil
	})
	handle("GET /api/projects", func(r *http.Request, _ string) (int, any, error) {
		projects, err := s.store.ListProjects(r.Context())
		return http.StatusOK, map[string]any{"projects": projects}, err
	})
	handle("POST /api/projects", func(r *http.Request, _ string) (int, any, error) {
		input, err := readJSON(r)
		if err != nil {
			return 0, nil, err
		}
		project, err := s.store.CreateProject(r.Context(), input)
		return http.StatusCreated, project, err
	})
	handle("GET /api/tasks", func(r *http.Request, _ string) (int, any, error) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		tasks, err := s.store.ListTasks(r.Context(), store.Filter{
			Project: q.Get("project"), Status: q.Get("status"), Assignee: q.Get("assignee"), Query: q.Get("q"), Limit: limit,
		})
		return http.StatusOK, map[string]any{"tasks": tasks}, err
	})
	handle("POST /api/tasks", func(r *http.Request, actor string) (int, any, error) {
		input, err := readJSON(r)
		if err != nil {
			return 0, nil, err
		}
		task, err := s.store.CreateTask(r.Context(), actor, input)
		return http.StatusCreated, task, err
	})
	handle("GET /api/tasks/{ref}", func(r *http.Request, _ string) (int, any, error) {
		task, err := s.store.GetTask(r.Context(), r.PathValue("ref"))
		return http.StatusOK, task, err
	})
	handle("PATCH /api/tasks/{ref}", func(r *http.Request, actor string) (int, any, error) {
		input, err := readJSON(r)
		if err != nil {
			return 0, nil, err
		}
		task, err := s.store.UpdateTask(r.Context(), actor, r.PathValue("ref"), input)
		return http.StatusOK, task, err
	})
	handle("POST /api/tasks/{ref}/comments", func(r *http.Request, actor string) (int, any, error) {
		input, err := readJSON(r)
		if err != nil {
			return 0, nil, err
		}
		comment, err := s.store.AddComment(r.Context(), actor, r.PathValue("ref"), input)
		return http.StatusCreated, comment, err
	})
	handle("/api/", func(r *http.Request, _ string) (int, any, error) { return 0, nil, noRoute(r) })
}
