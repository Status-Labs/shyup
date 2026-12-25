package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Status-Labs/shyup/internal/store"
)

// client runs a command against a Shyup server's REST API.
func client(ctx context.Context, command string, args []string, opts flags) error {
	ref := func() string { return "/api/tasks/" + url.PathEscape(arg(args, 0)) }
	rest := strings.Join(args[min(1, len(args)):], " ")
	need := func(ok bool, usage string) error {
		if ok {
			return nil
		}
		return fmt.Errorf("Usage: shyup %s. Run shyup --help", usage)
	}

	switch command {
	case "projects":
		var reply struct{ Projects []store.Project }
		if err := call(ctx, "GET", "/api/projects", nil, &reply); err != nil {
			return err
		}
		for _, p := range reply.Projects {
			fmt.Printf("%-8s %s\n", p.Key, p.Name)
		}
		return nil

	case "tasks":
		query := url.Values{}
		for option, param := range map[string]string{"project": "project", "status": "status", "assignee": "assignee", "query": "q"} {
			if opts[option] != "" {
				query.Set(param, opts[option])
			}
		}
		var reply struct{ Tasks []store.Task }
		if err := call(ctx, "GET", "/api/tasks?"+query.Encode(), nil, &reply); err != nil {
			return err
		}
		if opts["json"] == "true" {
			return printJSON(reply.Tasks)
		}
		if len(reply.Tasks) == 0 {
			fmt.Println("No tasks.")
		}
		for _, t := range reply.Tasks {
			printTaskLine(t)
		}
		return nil

	case "show":
		if err := need(len(args) == 1, "show <REF>"); err != nil {
			return err
		}
		var task store.TaskDetail
		if err := call(ctx, "GET", ref(), nil, &task); err != nil {
			return err
		}
		if opts["json"] == "true" {
			return printJSON(task)
		}
		printTask(task)
		return nil

	case "add":
		if err := need(rest != "", "add <KEY> <title>"); err != nil {
			return err
		}
		body := pick(opts, "body", "priority", "assignee")
		body["project"], body["title"] = args[0], rest
		var task store.Task
		if err := call(ctx, "POST", "/api/tasks", body, &task); err != nil {
			return err
		}
		if opts["json"] == "true" {
			return printJSON(task)
		}
		fmt.Printf("Created %s\n", task.Ref)
		return nil

	case "update":
		if err := need(len(args) == 1, "update <REF> [--status S] [--comment C] ..."); err != nil {
			return err
		}
		var task store.Task
		body := pick(opts, "status", "priority", "assignee", "title", "body", "comment")
		if err := call(ctx, "PATCH", ref(), body, &task); err != nil {
			return err
		}
		if opts["json"] == "true" {
			return printJSON(task)
		}
		printTaskLine(task)
		return nil

	case "comment":
		if err := need(rest != "", "comment <REF> <text>"); err != nil {
			return err
		}
		if err := call(ctx, "POST", ref()+"/comments", store.Input{"body": rest}, nil); err != nil {
			return err
		}
		fmt.Println("Comment added.")
		return nil

	case "close":
		if err := need(rest != "", "close <REF> <comment>"); err != nil {
			return err
		}
		status := "done"
		if opts["dropped"] == "true" {
			status = "dropped"
		}
		var task store.Task
		if err := call(ctx, "PATCH", ref(), store.Input{"status": status, "comment": rest}, &task); err != nil {
			return err
		}
		fmt.Printf("Closed %s as %s.\n", task.Ref, task.Status)
		return nil
	}
	return fmt.Errorf("Unknown command %q. Run shyup --help", command)
}

// pick keeps only the options that were given, so the others are left alone.
func pick(opts flags, names ...string) store.Input {
	body := store.Input{}
	for _, name := range names {
		if value, ok := opts[name]; ok {
			body[name] = value
		}
	}
	return body
}

func call(ctx context.Context, method, path string, body store.Input, reply any) error {
	base, token := strings.TrimSuffix(os.Getenv("SHYUP_URL"), "/"), os.Getenv("SHYUP_TOKEN")
	if base == "" || token == "" {
		return errors.New("Set SHYUP_URL and SHYUP_TOKEN first")
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode > 299 {
		var problem struct{ Error string }
		if json.Unmarshal(raw, &problem) == nil && problem.Error != "" {
			return errors.New(problem.Error)
		}
		return fmt.Errorf("Request failed: %s", res.Status)
	}
	if reply == nil {
		return nil
	}
	if err := json.Unmarshal(raw, reply); err != nil {
		return fmt.Errorf("%s didn't answer like a Shyup server: %w", base, err)
	}
	return nil
}

func printJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func printTaskLine(t store.Task) {
	flag := map[string]string{"high": "!", "low": "↓"}[t.Priority]
	if flag == "" {
		flag = " "
	}
	line := fmt.Sprintf("%-9s %s %-8s %s", t.Ref, flag, t.Status, t.Title)
	if t.Assignee != nil {
		line += "  (" + *t.Assignee + ")"
	}
	fmt.Println(line)
}

func printTask(t store.TaskDetail) {
	who := "unassigned"
	if t.Assignee != nil {
		who = *t.Assignee
	}
	fmt.Printf("%s  %s\n", t.Ref, t.Title)
	fmt.Printf("%s · %s · %s · opened by %s %s\n", t.Status, t.Priority, who, t.CreatedBy, t.CreatedAt.Format(time.RFC3339))
	if t.Body != "" {
		fmt.Printf("\n%s\n", t.Body)
	}
	for _, c := range t.Comments {
		fmt.Printf("\n— %s, %s\n%s\n", c.Author, c.CreatedAt.Format(time.RFC3339), c.Body)
	}
}
