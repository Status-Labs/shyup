package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	Statuses   = []string{"todo", "doing", "blocked", "done", "dropped"}
	Priorities = []string{"high", "normal", "low"}
)

func closed(status string) bool { return status == "done" || status == "dropped" }

type Project struct {
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

type Task struct {
	id        int64
	Ref       string     `json:"ref"` // "WEM-12"
	Project   string     `json:"project"`
	Number    int64      `json:"number"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Status    string     `json:"status"`
	Priority  string     `json:"priority"`
	Assignee  *string    `json:"assignee"`
	CreatedBy string     `json:"created_by"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

type Comment struct {
	Author    string    `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// Event is one change to a task. Change maps each field to its old and new value.
type Event struct {
	Actor     string                `json:"actor"`
	Change    map[string][2]*string `json:"change"`
	CreatedAt time.Time             `json:"created_at"`
}

type TaskDetail struct {
	Task
	Comments []Comment `json:"comments"`
	History  []Event   `json:"history"`
}

// ---- projects ----

var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

func (w *Workspace) CreateProject(ctx context.Context, raw any) (Project, error) {
	var p Project
	input, err := asInput(raw)
	if err != nil {
		return p, err
	}
	key, err := requiredText(input, "key", 10)
	if err != nil {
		return p, err
	}
	key = strings.ToUpper(key)
	if !keyPattern.MatchString(key) {
		return p, inputErrorf(`"key" must be 2-10 letters or digits, starting with a letter, like "WEM"`)
	}
	name, err := requiredText(input, "name", defaultMax)
	if err != nil {
		return p, err
	}
	description, err := text(input, "description", 2000)
	if err != nil {
		return p, err
	}
	p = Project{Key: key, Name: name, Description: or(description, "")}
	err = w.pool.QueryRow(ctx, "INSERT INTO projects (workspace_id, key, name, description) VALUES ($1, $2, $3, $4) RETURNING created_at",
		w.id, p.Key, p.Name, p.Description).Scan(&p.CreatedAt)
	if isDuplicate(err) {
		return p, inputErrorf("Project %s already exists", key)
	}
	return p, err
}

func (w *Workspace) ListProjects(ctx context.Context) ([]Project, error) {
	rows, _ := w.pool.Query(ctx, "SELECT key, name, description, created_at FROM projects WHERE workspace_id = $1 ORDER BY key", w.id)
	return collect(rows, pgx.RowToStructByPos[Project])
}

// collect is pgx.CollectRows, but no rows is [] in JSON rather than null.
func collect[T any](rows pgx.Rows, scan pgx.RowToFunc[T]) ([]T, error) {
	return pgx.AppendRows([]T{}, rows, scan)
}

// ---- tasks ----

const taskColumns = `id, project, number, title, body, status, priority, assignee, created_by, created_at, updated_at, closed_at`

func scanTask(row pgx.CollectableRow) (Task, error) {
	var t Task
	err := row.Scan(&t.id, &t.Project, &t.Number, &t.Title, &t.Body, &t.Status, &t.Priority, &t.Assignee,
		&t.CreatedBy, &t.CreatedAt, &t.UpdatedAt, &t.ClosedAt)
	t.Ref = fmt.Sprintf("%s-%d", t.Project, t.Number)
	return t, err
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

var refPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]{1,9})-(\d+)$`)

func (w *Workspace) findTask(ctx context.Context, q querier, ref, lock string) (Task, error) {
	match := refPattern.FindStringSubmatch(strings.TrimSpace(ref))
	if match == nil {
		return Task{}, inputErrorf("%q isn't a task ref like WEM-12", ref)
	}
	project := strings.ToUpper(match[1])
	missing := &NotFoundError{fmt.Sprintf("No task %s-%s", project, match[2])}
	number, err := strconv.ParseInt(match[2], 10, 64)
	if err != nil {
		return Task{}, missing // too big to be a task number
	}
	rows, _ := q.Query(ctx, "SELECT "+taskColumns+" FROM tasks WHERE workspace_id = $1 AND project = $2 AND number = $3"+lock,
		w.id, project, number)
	task, err := pgx.CollectExactlyOneRow(rows, scanTask)
	if errors.Is(err, pgx.ErrNoRows) {
		return Task{}, missing
	}
	return task, err
}

func (w *Workspace) CreateTask(ctx context.Context, actor string, raw any) (Task, error) {
	input, err := asInput(raw)
	if err != nil {
		return Task{}, err
	}
	project, err := requiredText(input, "project", 10)
	if err != nil {
		return Task{}, err
	}
	project = strings.ToUpper(project)
	title, err := requiredText(input, "title", defaultMax)
	if err != nil {
		return Task{}, err
	}
	body, err := text(input, "body", bodyMax)
	if err != nil {
		return Task{}, err
	}
	status, err := oneOf(input, "status", Statuses)
	if err != nil {
		return Task{}, err
	}
	priority, err := oneOf(input, "priority", Priorities)
	if err != nil {
		return Task{}, err
	}
	who, _, err := assignee(input)
	if err != nil {
		return Task{}, err
	}

	var task Task
	err = pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var number int64
		// Updating the project row also makes concurrent creates take turns, so numbers never clash.
		err := tx.QueryRow(ctx, `UPDATE projects SET next_number = next_number + 1 WHERE workspace_id = $1 AND key = $2
			RETURNING next_number - 1`, w.id, project).Scan(&number)
		if err != nil {
			return err
		}
		rows, _ := tx.Query(ctx, `INSERT INTO tasks (workspace_id, project, number, title, body, status, priority, assignee, created_by, closed_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, CASE WHEN $10::boolean THEN now() END) RETURNING `+taskColumns,
			w.id, project, number, title, or(body, ""), or(status, "todo"), or(priority, "normal"), who, actor, closed(or(status, "")))
		task, err = pgx.CollectExactlyOneRow(rows, scanTask)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return task, w.noProject(ctx, project)
	}
	return task, err
}

func (w *Workspace) noProject(ctx context.Context, key string) error {
	projects, err := w.ListProjects(ctx)
	if err != nil {
		return err
	}
	keys := make([]string, len(projects))
	for i, p := range projects {
		keys[i] = p.Key
	}
	if len(keys) == 0 {
		keys = []string{"none yet"}
	}
	return inputErrorf("No project %s. Projects: %s", key, strings.Join(keys, ", "))
}

func (w *Workspace) GetTask(ctx context.Context, ref string) (TaskDetail, error) {
	var detail TaskDetail
	task, err := w.findTask(ctx, w.pool, ref, "")
	if err != nil {
		return detail, err
	}
	detail.Task = task
	rows, _ := w.pool.Query(ctx, "SELECT author, body, created_at FROM comments WHERE task_id = $1 ORDER BY id", task.id)
	if detail.Comments, err = collect(rows, pgx.RowToStructByPos[Comment]); err != nil {
		return detail, err
	}
	rows, _ = w.pool.Query(ctx, "SELECT actor, change, created_at FROM events WHERE task_id = $1 ORDER BY id", task.id)
	detail.History, err = collect(rows, pgx.RowToStructByPos[Event])
	return detail, err
}

// Filter narrows ListTasks. Empty fields don't filter.
type Filter struct {
	Project  string
	Status   string // one of Statuses, or "open" for not done or dropped
	Assignee string
	Query    string // text in the title or body, ignoring case
	Limit    int    // 1-500; 0 means 100
	Recent   bool   // last updated first, instead of highest priority first
}

func (w *Workspace) ListTasks(ctx context.Context, f Filter) ([]Task, error) {
	for field, value := range map[string]string{"project": f.Project, "assignee": f.Assignee, "query": f.Query} {
		if !storable(value) {
			return nil, inputErrorf("%q must be valid UTF-8 text without null characters", field)
		}
	}
	where, args := []string{"workspace_id = $1"}, []any{w.id}
	add := func(condition string, value any) {
		args = append(args, value)
		where = append(where, strings.ReplaceAll(condition, "?", fmt.Sprintf("$%d", len(args))))
	}
	if f.Project != "" {
		add("project = ?", strings.ToUpper(f.Project))
	}
	switch {
	case f.Status == "open":
		where = append(where, "status NOT IN ('done', 'dropped')")
	case f.Status != "":
		if !slices.Contains(Statuses, f.Status) {
			return nil, inputErrorf(`"status" must be one of: %s, open`, strings.Join(Statuses, ", "))
		}
		add("status = ?", f.Status)
	}
	if f.Assignee != "" {
		add("assignee = ?", f.Assignee)
	}
	if f.Query != "" {
		add("(strpos(lower(title), lower(?)) > 0 OR strpos(lower(body), lower(?)) > 0)", f.Query)
	}
	sql := "SELECT " + taskColumns + " FROM tasks WHERE " + strings.Join(where, " AND ")
	if f.Recent {
		sql += " ORDER BY updated_at DESC, id DESC"
	} else {
		sql += " ORDER BY CASE priority WHEN 'high' THEN 0 WHEN 'normal' THEN 1 ELSE 2 END, created_at, id"
	}
	if f.Limit == 0 {
		f.Limit = 100
	}
	sql += fmt.Sprintf(" LIMIT %d", min(max(f.Limit, 1), 500))
	rows, _ := w.pool.Query(ctx, sql, args...)
	return collect(rows, scanTask)
}

// UpdateTask changes the given fields and records the change. An optional "comment" is added with it.
func (w *Workspace) UpdateTask(ctx context.Context, actor, ref string, raw any) (Task, error) {
	input, err := asInput(raw)
	if err != nil {
		return Task{}, err
	}
	title, err := text(input, "title", defaultMax)
	if err != nil {
		return Task{}, err
	}
	if title != nil && *title == "" {
		return Task{}, inputErrorf(`"title" can't be empty`)
	}
	body, err := text(input, "body", bodyMax)
	if err != nil {
		return Task{}, err
	}
	status, err := oneOf(input, "status", Statuses)
	if err != nil {
		return Task{}, err
	}
	priority, err := oneOf(input, "priority", Priorities)
	if err != nil {
		return Task{}, err
	}
	who, reassign, err := assignee(input)
	if err != nil {
		return Task{}, err
	}
	comment, err := text(input, "comment", bodyMax)
	if err != nil {
		return Task{}, err
	}

	var task Task
	err = pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var err error
		if task, err = w.findTask(ctx, tx, ref, " FOR UPDATE"); err != nil {
			return err
		}
		change := map[string][2]*string{}
		wasClosed := closed(task.Status)
		set := func(field string, current, value *string) {
			if value != nil && *value != *current {
				before := *current
				change[field] = [2]*string{&before, value}
				*current = *value
			}
		}
		set("title", &task.Title, title)
		set("body", &task.Body, body)
		set("status", &task.Status, status)
		set("priority", &task.Priority, priority)
		if reassign && (or(who, "") != or(task.Assignee, "")) {
			change["assignee"] = [2]*string{task.Assignee, who}
			task.Assignee = who
		}
		if len(change) > 0 {
			// Moving between done and dropped keeps the first closing time.
			_, err := tx.Exec(ctx, `UPDATE tasks SET title = $1, body = $2, status = $3, priority = $4, assignee = $5,
				updated_at = now(), closed_at = CASE WHEN NOT $6::boolean THEN NULL WHEN $7::boolean THEN closed_at ELSE now() END
				WHERE id = $8`,
				task.Title, task.Body, task.Status, task.Priority, task.Assignee, closed(task.Status), wasClosed, task.id)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO events (task_id, actor, change) VALUES ($1, $2, $3)", task.id, actor, change); err != nil {
				return err
			}
		}
		if or(comment, "") != "" {
			if _, err := insertComment(ctx, tx, task.id, actor, *comment); err != nil {
				return err
			}
		}
		task, err = w.findTask(ctx, tx, ref, "")
		return err
	})
	return task, err
}

func (w *Workspace) AddComment(ctx context.Context, actor, ref string, raw any) (Comment, error) {
	var comment Comment
	input, err := asInput(raw)
	if err != nil {
		return comment, err
	}
	body, err := requiredText(input, "body", bodyMax)
	if err != nil {
		return comment, err
	}
	err = pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		task, err := w.findTask(ctx, tx, ref, " FOR UPDATE")
		if err != nil {
			return err
		}
		comment, err = insertComment(ctx, tx, task.id, actor, body)
		return err
	})
	return comment, err
}

func insertComment(ctx context.Context, tx pgx.Tx, taskID int64, author, body string) (Comment, error) {
	c := Comment{Author: author, Body: body}
	err := tx.QueryRow(ctx, "INSERT INTO comments (task_id, author, body) VALUES ($1, $2, $3) RETURNING created_at",
		taskID, author, body).Scan(&c.CreatedAt)
	if err != nil {
		return c, err
	}
	_, err = tx.Exec(ctx, "UPDATE tasks SET updated_at = now() WHERE id = $1", taskID)
	return c, err
}
