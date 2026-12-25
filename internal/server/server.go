// Package server routes HTTP: REST under /api, MCP at /mcp, and the web board everywhere else.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Status-Labs/shyup/internal/mail"
	"github.com/Status-Labs/shyup/internal/mcp"
	"github.com/Status-Labs/shyup/internal/store"
)

const maxBody = 1_000_000

type Config struct {
	Version string
	// BaseURL is the public URL used in emailed sign-in links. Without it, links use the
	// request's Host header (fine locally).
	BaseURL string
	Mailer  mail.Mailer
}

type server struct {
	Config
	store *store.Store
}

type httpError struct {
	status  int
	message string
}

func (e *httpError) Error() string { return e.message }

// New returns the HTTP server. The caller sets its address and starts it.
func New(s *store.Store, config Config) *http.Server {
	srv := &server{config, s}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", srv.json(func(*http.Request) (int, any, error) {
		return http.StatusOK, map[string]bool{"ok": true}, nil
	}))
	mux.HandleFunc("GET /readyz", srv.json(func(r *http.Request) (int, any, error) {
		return http.StatusOK, map[string]bool{"ok": true}, s.Ping(r.Context())
	}))
	mux.HandleFunc("/mcp", srv.mcp)
	srv.apiRoutes(mux)
	srv.webRoutes(mux)
	return &http.Server{
		Handler:           limitBody(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
}

func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

// authenticate returns the workspace and who the request's bearer token acts as.
func (s *server) authenticate(r *http.Request) (*store.Workspace, string, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token = strings.TrimSpace(token); ok && token != "" {
		workspace, actor, err := s.store.Authenticate(r.Context(), token)
		if err != nil || workspace != nil {
			return workspace, actor, err
		}
	}
	return nil, "", &httpError{http.StatusUnauthorized, "Missing or invalid token. Send Authorization: Bearer <token>."}
}

func (s *server) mcp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		sendError(w, r, &httpError{http.StatusMethodNotAllowed, "Use POST for MCP"})
		return
	}
	workspace, actor, err := s.authenticate(r)
	if err != nil {
		sendError(w, r, err)
		return
	}
	message, err := io.ReadAll(r.Body)
	if err != nil {
		sendError(w, r, err)
		return
	}
	response, err := mcp.Handle(r.Context(), workspace, s.Version, actor, message)
	if err != nil {
		sendError(w, r, err)
		return
	}
	if response == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	sendJSON(w, http.StatusOK, response)
}

// json turns a function returning a status and value into a handler.
func (s *server) json(handle func(*http.Request) (int, any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, value, err := handle(r)
		if err != nil {
			sendError(w, r, err)
			return
		}
		sendJSON(w, status, value)
	}
}

// errorStatus also returns the message to show, which hides anything internal.
func errorStatus(r *http.Request, err error) (int, string) {
	var known *httpError
	var tooLarge *http.MaxBytesError
	var missing *store.NotFoundError
	switch {
	case errors.As(err, &known):
		return known.status, known.message
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge, "Request body too large"
	case errors.As(err, &missing):
		return http.StatusNotFound, missing.Error()
	case store.IsCallerError(err):
		return http.StatusBadRequest, err.Error()
	}
	log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	return http.StatusInternalServerError, "Internal error"
}

func sendError(w http.ResponseWriter, r *http.Request, err error) {
	status, message := errorStatus(r, err)
	sendJSON(w, status, map[string]string{"error": message})
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		log.Printf("write response: %v", err)
	}
}

func readJSON(r *http.Request) (any, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, &httpError{http.StatusBadRequest, "Body must be valid JSON"}
	}
	return value, nil
}

func noRoute(r *http.Request) error {
	return &httpError{http.StatusNotFound, fmt.Sprintf("No route %s %s", r.Method, r.URL.Path)}
}
