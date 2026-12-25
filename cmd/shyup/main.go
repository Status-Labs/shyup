// Command shyup is the server, its admin commands (which talk to the database) and a client
// for its REST API.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Status-Labs/shyup/internal/mail"
	"github.com/Status-Labs/shyup/internal/server"
	"github.com/Status-Labs/shyup/internal/store"
)

const version = "0.2.0"

const help = `shyup: a small task manager for humans and AI agents

Server (needs DATABASE_URL; with several workspaces, say which with --workspace <slug>):
  shyup serve                         Start the server (PORT, HOST)
  shyup token create <name>           Make a token; <name> is who it acts as, e.g. claude@wemail
  shyup token list
  shyup token revoke <name>
  shyup project create <KEY> <name> [--description text]
  shyup user add <name> <email>       Let someone sign in to the web board by email
  shyup user list
  shyup user remove <name>
  shyup workspace create <slug> <name>  A separate team, with its own projects, people and tokens
  shyup workspace list

Client (needs SHYUP_URL and SHYUP_TOKEN):
  shyup projects
  shyup tasks [--project K] [--status S|open] [--assignee A] [--query text] [--json]
  shyup show <REF> [--json]
  shyup add <KEY> <title> [--body text] [--priority high|normal|low] [--assignee A]
  shyup update <REF> [--status S] [--priority P] [--assignee A] [--title T] [--body B] [--comment C]
  shyup comment <REF> <text>
  shyup close <REF> <comment> [--dropped]

  shyup version

Statuses: todo, doing, blocked, done, dropped.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// flags holds the options that were given, by name.
type flags map[string]string

// parse allows options before, between and after the arguments.
func parse(args []string) (positional []string, given flags, err error) {
	set := flag.NewFlagSet("shyup", flag.ContinueOnError)
	set.SetOutput(io.Discard)
	for _, name := range []string{"project", "status", "assignee", "query", "priority", "title", "body", "comment", "description", "workspace"} {
		set.String(name, "", "")
	}
	set.Bool("dropped", false, "")
	set.Bool("json", false, "")
	for {
		if err := set.Parse(args); err != nil {
			return nil, nil, err
		}
		consumed := len(args) - set.NArg()
		if consumed > 0 && args[consumed-1] == "--" { // everything after "--" is an argument
			positional = append(positional, set.Args()...)
			break
		}
		if set.NArg() == 0 {
			break
		}
		positional = append(positional, set.Arg(0))
		args = set.Args()[1:]
	}
	given = flags{}
	set.Visit(func(f *flag.Flag) { given[f.Name] = f.Value.String() })
	return positional, given, nil
}

func run(ctx context.Context, args []string) error {
	args, opts, err := parse(args)
	if errors.Is(err, flag.ErrHelp) || (err == nil && len(args) == 0) {
		fmt.Println(help)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w. Run shyup --help", err)
	}
	command, rest := args[0], args[1:]
	switch command {
	case "serve":
		return serve(ctx)
	case "token":
		return admin(ctx, rest, opts, tokenCommand)
	case "user":
		return admin(ctx, rest, opts, userCommand)
	case "project":
		return admin(ctx, rest, opts, projectCommand)
	case "workspace":
		return withStore(ctx, func(db *store.Store) error { return workspaceCommand(ctx, db, rest) })
	case "version":
		fmt.Println(version)
		return nil
	case "help":
		fmt.Println(help)
		return nil
	}
	return client(ctx, command, rest, opts)
}

func serve(ctx context.Context) error {
	mailer, sends, err := mail.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	baseURL := strings.TrimSuffix(os.Getenv("SHYUP_BASE_URL"), "/")
	// Emailed links must not be built from the request's Host header, which a client controls.
	if sends && baseURL == "" {
		return errors.New("Set SHYUP_BASE_URL (e.g. https://tasks.example.com) when sending email")
	}
	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()

	listener, err := net.Listen("tcp", net.JoinHostPort(env("HOST", "127.0.0.1"), env("PORT", "4000")))
	if err != nil {
		return err
	}
	fmt.Printf("Shyup listening on http://%s\n", listener.Addr())
	if !sends {
		fmt.Println("Email isn't configured: sign-in links are printed here.")
	}
	srv := server.New(db, server.Config{Version: version, BaseURL: baseURL, Mailer: mailer})
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	// Let requests in progress finish.
	stopping, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := srv.Shutdown(stopping); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func withStore(ctx context.Context, do func(*store.Store) error) error {
	db, err := store.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer db.Close()
	return do(db)
}

// admin runs a command in the workspace named by --workspace, or the only one.
func admin(ctx context.Context, args []string, opts flags, do func(context.Context, *store.Workspace, []string, flags) error) error {
	return withStore(ctx, func(db *store.Store) error {
		workspace, err := db.FindWorkspace(ctx, opts["workspace"])
		if err != nil {
			return err
		}
		return do(ctx, workspace, args, opts)
	})
}

func workspaceCommand(ctx context.Context, db *store.Store, args []string) error {
	switch action := arg(args, 0); {
	case action == "create" && len(args) >= 3:
		w, err := db.CreateWorkspace(ctx, args[1], strings.Join(args[2:], " "))
		if err != nil {
			return err
		}
		fmt.Printf("Created workspace %s. Add someone: shyup user add <name> <email> --workspace %s\n", w.Slug, w.Slug)
	case action == "list" && len(args) == 1:
		workspaces, err := db.ListWorkspaces(ctx)
		if err != nil {
			return err
		}
		for _, w := range workspaces {
			fmt.Printf("%-24s %s\n", w.Slug, w.Name)
		}
	default:
		return errors.New("Usage: shyup workspace create <slug> <name> | list")
	}
	return nil
}

func tokenCommand(ctx context.Context, db *store.Workspace, args []string, _ flags) error {
	switch action := arg(args, 0); {
	case action == "create" && len(args) == 2:
		token, err := db.CreateToken(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Printf("Token for %s (shown once, store it somewhere safe):\n%s\n", args[1], token)
	case action == "list" && len(args) == 1:
		tokens, err := db.ListTokens(ctx)
		if err != nil {
			return err
		}
		for _, t := range tokens {
			state := "last used never"
			if t.RevokedAt != nil {
				state = "revoked " + t.RevokedAt.Format(time.RFC3339)
			} else if t.LastUsedAt != nil {
				state = "last used " + t.LastUsedAt.Format(time.RFC3339)
			}
			fmt.Printf("%-24s %s\n", t.Name, state)
		}
	case action == "revoke" && len(args) == 2:
		if err := db.RevokeToken(ctx, args[1]); err != nil {
			return err
		}
		fmt.Printf("Revoked %s.\n", args[1])
	default:
		return errors.New("Usage: shyup token create <name> | list | revoke <name>")
	}
	return nil
}

func userCommand(ctx context.Context, db *store.Workspace, args []string, _ flags) error {
	switch action := arg(args, 0); {
	case action == "add" && len(args) == 3:
		user, err := db.AddUser(ctx, args[1], args[2])
		if err != nil {
			return err
		}
		fmt.Printf("Added %s <%s>. They can sign in at /login.\n", user.Name, user.Email)
	case action == "list" && len(args) == 1:
		users, err := db.ListUsers(ctx)
		if err != nil {
			return err
		}
		for _, u := range users {
			fmt.Printf("%-24s %s\n", u.Name, u.Email)
		}
	case action == "remove" && len(args) == 2:
		if err := db.RemoveUser(ctx, args[1]); err != nil {
			return err
		}
		fmt.Printf("Removed %s and signed them out.\n", args[1])
	default:
		return errors.New("Usage: shyup user add <name> <email> | list | remove <name>")
	}
	return nil
}

func projectCommand(ctx context.Context, db *store.Workspace, args []string, opts flags) error {
	if arg(args, 0) != "create" || len(args) < 3 {
		return errors.New("Usage: shyup project create <KEY> <name> [--description text]")
	}
	project, err := db.CreateProject(ctx, store.Input{
		"key": args[1], "name": strings.Join(args[2:], " "), "description": opts["description"],
	})
	if err != nil {
		return err
	}
	fmt.Printf("Created project %s.\n", project.Key)
	return nil
}

func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
