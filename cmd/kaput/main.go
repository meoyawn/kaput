// Command kaput is a single-binary crash reporting and error tracking server and CLI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/meoyawn/kaput/internal/remote"
	"github.com/meoyawn/kaput/internal/server"
	"github.com/meoyawn/kaput/internal/store"
	"github.com/meoyawn/kaput/web"
	"golang.org/x/sync/errgroup"
)

const usage = `kaput is a single-binary crash reporting and error tracking server.

On the server:
  kaput serve   --data DIR --base URL [--listen ADDR] [--trust-proxy]
                                    takes the socket systemd passes in place of ADDR (socket activation)
  kaput owner   --data DIR          print a new owner key, which signs in to the dashboard

Anywhere, as yourself:
  kaput login URL                   ask the dashboard's owner to let this computer in
  kaput logout
  kaput issues  [--state open|fixed|ignored|all] [--platform P] [--source S] [--search TEXT] [--json]
  kaput show ID [--json]            an issue, its latest stack and reports
  kaput fix ID [--version V] [--patch N] | ignore ID | reopen ID
  kaput builds  [--json]
  kaput sql 'SELECT ...' [--json]   read-only SQL over the SQLite schema (kaput sql .schema prints it)

In CI, with KAPUT_URL and KAPUT_KEY (a key of the upload scope, made in the dashboard):
  kaput build ID --platform P [--source S] [--version V] [--patch N] [--revision COMMIT] [--repository URL]
                    [--root PREFIX=FOLDER]... [MAP[=BUILT FILE]]...

"build" says what a build was made from and uploads its source maps. A map is kept under the name of
the built file it describes: its own name without ".map", unless one is given after "=".
SIGUSR1 makes the running server write a backup.
`

const (
	shutdownTimeout = 20 * time.Second
	exitUsage       = 2
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(exitUsage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kaput:", err)
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

// roots collects --root PREFIX=FOLDER flags.
type roots map[string]string

func (r roots) String() string { return fmt.Sprint(map[string]string(r)) }

func (r roots) Set(value string) error {
	prefix, folder, ok := strings.Cut(value, "=")
	if !ok || prefix == "" {
		return fmt.Errorf("root %q must be PREFIX=FOLDER", value)
	}
	r[prefix] = folder
	return nil
}

// flags are every command's, each of which reads its own few.
type flags struct {
	data, base, listen              string
	trustProxy, json                bool
	state, platform, source, search string
	version, revision, repository   string
	patch                           int
	roots                           roots
	// rest is what was given without a flag's name.
	rest []string
}

func parse(command string, args []string) (*flags, error) {
	given := &flags{roots: roots{}}
	set := flag.NewFlagSet(command, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.StringVar(&given.data, "data", "", "directory everything is kept in")
	set.StringVar(&given.base, "base", "", "public origin, such as https://errors.example.com")
	set.StringVar(&given.listen, "listen", "127.0.0.1:8791", "address to listen on")
	set.BoolVar(&given.trustProxy, "trust-proxy", false, "take callers' addresses from X-Forwarded-For")
	set.BoolVar(&given.json, "json", false, "print the server's JSON")
	set.StringVar(&given.state, "state", "open", "open, fixed, ignored or all")
	set.StringVar(&given.platform, "platform", "", "macos, windows, linux, ios, android or web")
	set.StringVar(&given.source, "source", "", "which part of the product sent")
	set.StringVar(&given.search, "search", "", "text to look for")
	set.StringVar(&given.version, "version", "", "the build's version")
	set.StringVar(&given.revision, "revision", "", "the commit the build was made from")
	set.StringVar(&given.repository, "repository", "", "where a person reads that commit")
	set.IntVar(&given.patch, "patch", 0, "the number of a patch over the release")
	set.Var(given.roots, "root", "PREFIX=FOLDER: a frame's file prefix and its folder in the repository")
	// Flags may come before, between and after what has no flag's name.
	for len(args) > 0 {
		if err := set.Parse(args); err != nil {
			return nil, errUsage
		}
		if set.NArg() == 0 {
			break
		}
		given.rest = append(given.rest, set.Arg(0))
		args = set.Args()[1:]
	}
	return given, nil
}

func run(ctx context.Context, args []string, output io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	command := args[0]
	given, err := parse(command, args[1:])
	if err != nil {
		return err
	}
	switch command {
	case "version":
		_, err := fmt.Fprintln(output, version)
		return err
	case "serve":
		return serve(ctx, given)
	case "owner":
		return owner(ctx, given, output)
	case "login":
		return login(ctx, given, output)
	}
	settings, err := remote.Load(os.Getenv)
	if err != nil {
		return err
	}
	client, err := remote.Connect(settings)
	if err != nil {
		return err
	}
	return call(ctx, client, command, given, output)
}

const (
	commandFix    = "fix"
	commandIgnore = "ignore"
	commandReopen = "reopen"
)

// call runs a command against a server somewhere else.
func call(ctx context.Context, client *remote.Client, command string, given *flags, output io.Writer) error {
	switch command {
	case "logout":
		return client.Logout(ctx)
	case "issues":
		state := given.state
		if state == "all" {
			state = ""
		}
		return client.Issues(ctx, remote.Filter{
			State: state, Platform: given.platform, Source: given.source, Search: given.search,
		}, given.json, output)
	case "builds":
		return client.Builds(ctx, given.json, output)
	case "sql":
		return query(ctx, client, given, output)
	case "build":
		return build(ctx, client, given, output)
	case "show", commandFix, commandIgnore, commandReopen:
		return onIssue(ctx, client, command, given, output)
	default:
		return errUsage
	}
}

func query(ctx context.Context, client *remote.Client, given *flags, output io.Writer) error {
	if len(given.rest) != 1 {
		return errUsage
	}
	text := given.rest[0]
	if text == ".schema" {
		text = "SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY rowid"
	}
	return client.Query(ctx, text, given.json, output)
}

func build(ctx context.Context, client *remote.Client, given *flags, output io.Writer) error {
	if len(given.rest) == 0 || given.platform == "" {
		return errUsage
	}
	return client.SaveBuild(ctx, &remote.NewBuild{
		ID: given.rest[0], Source: given.source, Platform: given.platform, Version: given.version,
		Patch: given.patch, Revision: given.revision, Repository: given.repository, Roots: given.roots,
		Maps: given.rest[1:],
	}, output)
}

func onIssue(ctx context.Context, client *remote.Client, command string, given *flags, output io.Writer) error {
	if len(given.rest) != 1 {
		return errUsage
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(given.rest[0], "#"), 10, 64)
	if err != nil {
		return fmt.Errorf("issue %q is not a number", given.rest[0])
	}
	state := store.StateOpen()
	fixedIn := ""
	switch command {
	case "show":
		return client.Issue(ctx, id, given.json, output)
	case commandFix:
		if given.patch < 0 {
			return fmt.Errorf("patch %d is negative", given.patch)
		}
		if given.patch > 0 && given.version == "" {
			return fmt.Errorf("--patch %d requires --version", given.patch)
		}
		state = store.StateFixed()
		fixedIn = store.VersionWithPatch(given.version, given.patch)
	case commandIgnore:
		state = store.StateIgnored()
	}
	if err := client.Move(ctx, id, state.String(), fixedIn); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "#%d is %s\n", id, state)
	return err
}

func login(ctx context.Context, given *flags, output io.Writer) error {
	if len(given.rest) != 1 {
		return errUsage
	}
	name, err := os.Hostname()
	if err != nil || name == "" {
		name = "a command line"
	}
	return remote.Login(ctx, given.rest[0], name, output, openBrowser)
}

// openBrowser shows a link where there is a browser to show it; the link is printed either way.
func openBrowser(link string) {
	opener := map[string]string{"darwin": "open", "linux": "xdg-open"}[runtime.GOOS]
	if opener == "" || os.Getenv("CI") != "" || os.Getenv("SSH_CONNECTION") != "" {
		return
	}
	// It outlives this command: the browser stays open.
	_ = exec.CommandContext(context.Background(), opener, link).Start()
}

func owner(ctx context.Context, given *flags, output io.Writer) error {
	if given.data == "" {
		return errUsage
	}
	opened, err := store.Open(ctx, given.data)
	if err != nil {
		return err
	}
	defer opened.Close()
	key, err := opened.NewOwnerKey(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, key)
	return err
}

func serve(ctx context.Context, given *flags) error {
	if given.data == "" {
		return errUsage
	}
	base, err := url.Parse(given.base)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") {
		return fmt.Errorf("base %q must be an origin, such as https://errors.example.com", given.base)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	running, err := server.New(ctx, server.Options{
		Data: given.data, Base: base, TrustProxy: given.trustProxy, Assets: web.Dashboard(), Log: log,
	})
	if err != nil {
		return err
	}
	listener, err := listen(ctx, given.listen)
	if err != nil {
		return errors.Join(err, running.Close())
	}
	log.InfoContext(ctx, "listening", "address", listener.Addr().String(), "version", version)
	return errors.Join(attend(ctx, running, listener, log), running.Close())
}

// systemdSocket is the first file descriptor systemd passes a socket-activated service (SD_LISTEN_FDS_START).
const systemdSocket = 3

// listen takes the one socket systemd passed this process, when it was started by socket activation, so that a server
// in a namespace with no network of its own takes requests on a Unix socket only its proxy may connect to. Otherwise
// it listens on the TCP address given.
func listen(ctx context.Context, address string) (net.Listener, error) {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) {
		listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
		if err != nil {
			return nil, fmt.Errorf("listen on %q: %w", address, err)
		}
		return listener, nil
	}
	if given := os.Getenv("LISTEN_FDS"); given != "1" {
		return nil, fmt.Errorf("systemd passed %q sockets, and kaput takes one", given)
	}
	for _, name := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		if err := os.Unsetenv(name); err != nil {
			return nil, err
		}
	}
	file := os.NewFile(systemdSocket, "systemd socket")
	defer file.Close()
	listener, err := net.FileListener(file)
	if err != nil {
		return nil, fmt.Errorf("take the socket systemd passed: %w", err)
	}
	return listener, nil
}

// attend serves until the context ends, then lets the requests in flight finish.
func attend(ctx context.Context, running *server.Server, listener net.Listener, log *slog.Logger) error {
	web := running.HTTP()
	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error {
		if err := web.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	})
	group.Go(func() error {
		<-ctx.Done()
		stopping, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		return web.Shutdown(stopping)
	})
	group.Go(func() error {
		running.Maintain(ctx)
		return nil
	})
	group.Go(func() error {
		backUpWhenAsked(ctx, running, log)
		return nil
	})
	return group.Wait()
}

func backUpWhenAsked(ctx context.Context, running *server.Server, log *slog.Logger) {
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGUSR1)
	defer signal.Stop(asked)
	for {
		select {
		case <-ctx.Done():
			return
		case <-asked:
			path, err := running.Backup(ctx)
			if err != nil {
				log.ErrorContext(ctx, "backup failed", "error", err)
				continue
			}
			log.InfoContext(ctx, "backed up", "path", path)
		}
	}
}
