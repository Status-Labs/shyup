// Package mcp is a minimal MCP server over Streamable HTTP: one JSON-RPC request per POST,
// answered with plain JSON.
// Spec: https://modelcontextprotocol.io/specification/2025-06-18/basic/transports
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Status-Labs/shyup/internal/store"
)

var supportedVersions = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

const instructions = "Shyup is the team's task manager. Find your project with list_projects, pick up work with list_tasks, " +
	"set status to doing when you start, comment as you go, and close_task when it's done."

type object = map[string]any

type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema object `json:"inputSchema"`
	run         func(ctx context.Context, w *store.Workspace, actor string, args object) (any, error)
}

func str(description string) object {
	property := object{"type": "string"}
	if description != "" {
		property["description"] = description
	}
	return property
}

func enum(values ...string) object { return object{"type": "string", "enum": values} }

func schema(properties object, required ...string) object {
	s := object{"type": "object", "properties": properties}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// taskFields are the editable fields of a task, plus any extra ones.
func taskFields(extra object) object {
	fields := object{
		"title":    str(""),
		"body":     str("Markdown. What and why."),
		"status":   enum(store.Statuses...),
		"priority": enum(store.Priorities...),
		"assignee": str(`Who is on it, e.g. "claude@wemail". Empty string to unassign.`),
	}
	for name, property := range extra {
		fields[name] = property
	}
	return fields
}

var ref = str("Task ref, like WEM-12")

var tools = []tool{
	{
		Name:        "list_projects",
		Description: "List projects. Each product has one; its key prefixes task refs (WEM-12).",
		InputSchema: schema(object{}),
		run: func(ctx context.Context, w *store.Workspace, _ string, _ object) (any, error) {
			projects, err := w.ListProjects(ctx)
			return object{"projects": projects}, err
		},
	},
	{
		Name:        "list_tasks",
		Description: `List tasks, highest priority first. Filter by project, status ("open" = not done or dropped), assignee or text.`,
		InputSchema: schema(object{
			"project":  str(""),
			"status":   enum(append(slices.Clone(store.Statuses), "open")...),
			"assignee": str(""),
			"query":    str("Text to find in title or body"),
			"limit":    object{"type": "number", "description": "Max results, default 100"},
		}),
		run: func(ctx context.Context, w *store.Workspace, _ string, args object) (any, error) {
			filter := store.Filter{}
			filter.Project, _ = args["project"].(string)
			filter.Status, _ = args["status"].(string)
			filter.Assignee, _ = args["assignee"].(string)
			filter.Query, _ = args["query"].(string)
			if limit, ok := args["limit"].(float64); ok {
				filter.Limit = int(min(max(limit, 1), 500))
			}
			tasks, err := w.ListTasks(ctx, filter)
			return object{"tasks": tasks}, err
		},
	},
	{
		Name:        "get_task",
		Description: "Get one task with its comments and change history.",
		InputSchema: schema(object{"ref": ref}, "ref"),
		run: func(ctx context.Context, w *store.Workspace, _ string, args object) (any, error) {
			return w.GetTask(ctx, refArg(args))
		},
	},
	{
		Name:        "create_task",
		Description: "Create a task. Keep it to one outcome: a title that says what done looks like, a body with the why.",
		InputSchema: schema(taskFields(object{"project": str("Project key, like WEM")}), "project", "title"),
		run: func(ctx context.Context, w *store.Workspace, actor string, args object) (any, error) {
			return w.CreateTask(ctx, actor, args)
		},
	},
	{
		Name:        "update_task",
		Description: "Change a task's fields. Set status to doing when you start, blocked when stuck. Add a comment to explain the change.",
		InputSchema: schema(taskFields(object{"ref": ref, "comment": str("")}), "ref"),
		run: func(ctx context.Context, w *store.Workspace, actor string, args object) (any, error) {
			return w.UpdateTask(ctx, actor, refArg(args), args)
		},
	},
	{
		Name:        "add_comment",
		Description: "Comment on a task: progress, findings, blockers, PR links.",
		InputSchema: schema(object{"ref": ref, "body": str("")}, "ref", "body"),
		run: func(ctx context.Context, w *store.Workspace, actor string, args object) (any, error) {
			return w.AddComment(ctx, actor, refArg(args), args)
		},
	},
	{
		Name:        "close_task",
		Description: "Close a task as done (default) or dropped, with a comment saying what was done or why it was dropped.",
		InputSchema: schema(object{"ref": ref, "comment": str(""), "status": enum("done", "dropped")}, "ref", "comment"),
		run: func(ctx context.Context, w *store.Workspace, actor string, args object) (any, error) {
			status, given := args["status"]
			if !given {
				status = "done"
			} else if status != "done" && status != "dropped" {
				return nil, toolError(`"status" must be done or dropped`)
			}
			return w.UpdateTask(ctx, actor, refArg(args), object{"status": status, "comment": args["comment"]})
		},
	},
	{
		Name:        "create_project",
		Description: "Create a project. Only for a new product or area; check list_projects first.",
		InputSchema: schema(object{
			"key": str("2-10 letters/digits, like WEM"), "name": str(""), "description": str(""),
		}, "key", "name"),
		run: func(ctx context.Context, w *store.Workspace, _ string, args object) (any, error) {
			return w.CreateProject(ctx, args)
		},
	},
}

// refArg returns "" when ref is missing, which the store rejects with a message showing the format.
func refArg(args object) string {
	value, _ := args["ref"].(string)
	return value
}

type toolError string

func (e toolError) Error() string { return string(e) }

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func fail(id json.RawMessage, code int, message string) *response {
	return &response{JSONRPC: "2.0", ID: id, Error: &rpcError{code, message}}
}

// Handle answers one JSON-RPC message. The response is nil for notifications, which get none.
func Handle(ctx context.Context, w *store.Workspace, version, actor string, message []byte) (any, error) {
	null := json.RawMessage("null")
	if !json.Valid(message) {
		return fail(null, -32700, "Parse error: body must be valid JSON"), nil
	}
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
			Name            string `json:"name"`
			Arguments       object `json:"arguments"`
		} `json:"params"`
	}
	if !bytes.HasPrefix(bytes.TrimSpace(message), []byte("{")) {
		return fail(null, -32600, "Invalid request: send one JSON-RPC object"), nil
	}
	if err := json.Unmarshal(message, &request); err != nil {
		if request.ID == nil {
			request.ID = null
		}
		return fail(request.ID, -32600, "Invalid request: "+err.Error()), nil
	}
	if request.ID == nil {
		return nil, nil
	}
	reply := func(result any) (any, error) {
		return &response{JSONRPC: "2.0", ID: request.ID, Result: result}, nil
	}

	switch request.Method {
	case "initialize":
		protocol := request.Params.ProtocolVersion
		if !slices.Contains(supportedVersions, protocol) {
			protocol = supportedVersions[0]
		}
		return reply(object{
			"protocolVersion": protocol,
			"capabilities":    object{"tools": object{}},
			"serverInfo":      object{"name": "shyup", "version": version},
			"instructions":    instructions,
		})
	case "ping":
		return reply(object{})
	case "tools/list":
		return reply(object{"tools": tools})
	case "tools/call":
		i := slices.IndexFunc(tools, func(t tool) bool { return t.Name == request.Params.Name })
		if i < 0 {
			return fail(request.ID, -32602, "Unknown tool: "+request.Params.Name), nil
		}
		args := request.Params.Arguments
		if args == nil {
			args = object{}
		}
		result, err := tools[i].run(ctx, w, actor, args)
		if _, isToolError := err.(toolError); isToolError || store.IsCallerError(err) {
			return reply(object{"content": textContent(err.Error()), "isError": true})
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", request.Params.Name, err)
		}
		var text strings.Builder
		encoder := json.NewEncoder(&text)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			return nil, err
		}
		return reply(object{"content": textContent(strings.TrimSpace(text.String())), "structuredContent": result})
	default:
		return fail(request.ID, -32601, "Method not found: "+request.Method), nil
	}
}

func textContent(text string) []object { return []object{{"type": "text", "text": text}} }
