// Package tshwrap wraps the `tsh` CLI for the subcommands prism uses.
package tshwrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// tshBin resolves the absolute path to tsh. On Windows, exec.LookPath
// may return a match from the current directory (ErrDot) which Go 1.19+
// rejects. When that happens, we search PATH directories explicitly,
// skipping CWD.
func tshBin() (string, error) {
	return lookPathStrict("tsh")
}

func lookPathStrict(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, exec.ErrDot) {
		return "", err
	}
	// ErrDot: found in CWD. Search PATH entries explicitly.
	return searchPATH(name)
}

// LookPathStrict resolves a binary from PATH, skipping the current
// directory. Use this instead of exec.LookPath to avoid the Go 1.19+
// ErrDot issue on Windows where CWD is searched first.
func LookPathStrict(name string) (string, error) {
	return lookPathStrict(name)
}

func searchPATH(name string) (string, error) {
	pathenv := os.Getenv("PATH")
	if pathenv == "" {
		return "", fmt.Errorf("%s not found in PATH", name)
	}

	var exts []string
	if runtime.GOOS == "windows" {
		for _, e := range strings.Split(strings.ToLower(os.Getenv("PATHEXT")), ";") {
			if e != "" {
				exts = append(exts, e)
			}
		}
		if len(exts) == 0 {
			exts = []string{".com", ".exe", ".bat", ".cmd"}
		}
	}

	cwd, _ := os.Getwd()

	for _, dir := range filepath.SplitList(pathenv) {
		if dir == "" || dir == "." {
			continue
		}
		abs, _ := filepath.Abs(dir)
		if abs == cwd {
			continue
		}
		if runtime.GOOS == "windows" {
			for _, ext := range exts {
				p := filepath.Join(dir, name+ext)
				if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
					return p, nil
				}
			}
		} else {
			p := filepath.Join(dir, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found in PATH (only in current directory)", name)
}

// App is a subset of `tsh apps ls --format=json`.
type App struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		PublicAddr string     `json:"public_addr"`
		URI        string     `json:"uri"`
		Inference  *Inference `json:"inference"`
	} `json:"spec"`
}

// Inference describes the wire format and model names an LLM app accepts.
type Inference struct {
	Format   string           `json:"format"`
	Provider string           `json:"provider"`
	Models   []InferenceModel `json:"models"`
	// Quota is the app's token quota, a Teleport v19 field: an 18.x tsh
	// drops it, so nil means "not said", never "unlimited".
	Quota *InferenceQuota `json:"quota,omitempty"`
}

// InferenceQuota is an LLM app's configured token limits, per interval.
type InferenceQuota struct {
	Intervals []InferenceQuotaInterval `json:"intervals"`
}

// InferenceQuotaInterval is one interval's limits. A zero count is no
// limit on that kind of token.
type InferenceQuotaInterval struct {
	Interval     string     `json:"interval"`
	InputTokens  TokenCount `json:"input_tokens,omitempty"`
	OutputTokens TokenCount `json:"output_tokens,omitempty"`
}

// TokenCount decodes a uint64 written either as a number or, the way
// protojson writes 64-bit integers, as a string. A listing that spelled
// it the other way must not cost prism the model list it shares a
// document with, so anything unreadable is zero rather than an error.
type TokenCount uint64

func (t *TokenCount) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseUint(strings.Trim(string(b), `"`), 10, 64)
	if err != nil {
		n = 0
	}
	*t = TokenCount(n)
	return nil
}

type InferenceModel struct {
	Name         string `json:"name"`
	ProviderName string `json:"provider_name,omitempty"`
}

// proxy is the cluster every tsh invocation prism makes is aimed at.
// It is set once from prism's configured proxy (see applyConfigEnv),
// and by the commands that resolve a proxy of their own.
//
// Being explicit matters. Otherwise tsh acts on whichever profile the
// user's shell last logged into, so prism's idea of "the cluster" and
// tsh's can differ with nothing to say so — and the only fix on offer
// would be telling people to change their login context, which is not
// prism's business and gets worse the moment a team shares a
// centralised cluster. prism's configured proxy is the authority;
// `tsh --proxy=<addr>` is how that gets honoured.
var proxy string

// SetProxy aims subsequent tsh invocations at addr. Empty leaves tsh
// to choose its own active profile, which is all prism can do when
// nothing is configured yet.
func SetProxy(addr string) { proxy = addr }

// Proxy returns the address tsh invocations are aimed at, or "".
func Proxy() string { return proxy }

// Args returns a tsh argument list aimed at prism's proxy, for callers
// that build their own exec.Cmd rather than going through this package
// — the tunnel supervisor's long-running `tsh proxy app`, which prism
// starts and watches rather than runs to completion.
func Args(args ...string) []string { return proxyArgs(args) }

// proxyArgs puts prism's --proxy in front of a tsh command. tsh takes
// it as a global flag, so it has to precede the subcommand.
func proxyArgs(args []string) []string {
	if proxy == "" {
		return args
	}
	return append([]string{"--proxy=" + proxy}, args...)
}

var (
	streamIn  io.Reader = os.Stdin
	streamOut io.Writer = os.Stdout
)

// SetStdio attaches interactive tsh commands, such as `tsh app login`,
// to in and out instead of prism's own stdin and stdout. A nil in gives
// tsh the null device.
func SetStdio(in io.Reader, out io.Writer) { streamIn, streamOut = in, out }

func runCtx(ctx context.Context, args ...string) ([]byte, error) {
	return runEnvCtx(ctx, nil, args...)
}

// runEnvCtx is runCtx with extra environment variables for tsh.
func runEnvCtx(ctx context.Context, env []string, args ...string) ([]byte, error) {
	bin, err := tshBin()
	if err != nil {
		return nil, fmt.Errorf("tsh not found: %w", err)
	}
	cmd := exec.CommandContext(ctx, bin, proxyArgs(args)...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("tsh %v: %w (stderr: %s)", args, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return stdout.Bytes(), nil
}

func runStream(args ...string) error {
	bin, err := tshBin()
	if err != nil {
		return fmt.Errorf("tsh not found: %w", err)
	}
	cmd := exec.Command(bin, proxyArgs(args)...)
	cmd.Stdout = streamOut
	cmd.Stderr = os.Stderr
	cmd.Stdin = streamIn
	return cmd.Run()
}

// AppsList returns all apps visible to the current user.
func AppsList() ([]App, error) {
	return appsList("apps", "ls", "--format=json")
}

// AppsListAs runs `tsh -i <identityFile> apps ls --format=json`: the same
// listing, as the identity in that file rather than the user's login.
func AppsListAs(identityFile string) ([]App, error) {
	return appsList("-i", identityFile, "apps", "ls", "--format=json")
}

// appsListTimeout bounds an app listing. It runs in the daemon's model
// refresher and in `prism models`, never on a launch path, but a tsh
// stuck on the network must still give up rather than hold either.
const appsListTimeout = 10 * time.Second

func appsList(args ...string) ([]App, error) {
	ctx, cancel := context.WithTimeout(context.Background(), appsListTimeout)
	defer cancel()
	out, err := runCtx(ctx, args...)
	if err != nil {
		return nil, err
	}
	var as []App
	if err := json.Unmarshal(out, &as); err != nil {
		return nil, fmt.Errorf("parse apps ls: %w", err)
	}
	return as, nil
}

// ClientVersion is which tsh actually runs prism's commands, and which
// one is installed. They differ under Teleport's managed client-tools
// updates: the installed tsh hands every command to the version recorded
// for the cluster at the last `tsh login` (kept in $TELEPORT_HOME/bin),
// even an older one, until a login records the cluster's current choice.
type ClientVersion struct {
	Ran       string // the tsh that answers prism's commands
	Installed string // the tsh on PATH, with managed updates off
}

// Reexecuted reports whether managed updates swapped the tsh.
func (v ClientVersion) Reexecuted() bool { return v.Installed != "" && v.Ran != v.Installed }

// ClientVersions asks `tsh version --client --format=json` twice: as
// prism runs every tsh command, aimed at prism's proxy (the pin is per
// cluster), and with TELEPORT_TOOLS_VERSION=off, tsh's documented switch
// for managed updates. Installed is "" when only the second call fails.
func ClientVersions() (ClientVersion, error) {
	ask := func(env []string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), appsListTimeout)
		defer cancel()
		out, err := runEnvCtx(ctx, env, "version", "--client", "--format=json")
		if err != nil {
			return "", err
		}
		var v struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal(out, &v); err != nil || v.Version == "" {
			return "", fmt.Errorf("parse tsh version: %q", bytes.TrimSpace(out))
		}
		return strings.TrimPrefix(v.Version, "v"), nil
	}
	ran, err := ask(nil)
	if err != nil {
		return ClientVersion{}, err
	}
	installed, _ := ask([]string{"TELEPORT_TOOLS_VERSION=off"})
	return ClientVersion{Ran: ran, Installed: installed}, nil
}

// Login runs `tsh login` for prism's LoginTTLMinutes, with the same
// stdio as AppLogin, so a quiet launch keeps tsh's output off its stdout.
func Login() error {
	return runStream("login", fmt.Sprintf("--ttl=%d", LoginTTLMinutes))
}

// AppLogin runs `tsh app login <name>`.
func AppLogin(name string) error {
	return runStream("app", "login", name)
}

// appLoginTimeout bounds the daemon's own `tsh app login`.
const appLoginTimeout = 30 * time.Second

// AppLoginQuiet runs `tsh app login <name>` for the daemon: no stdin, its
// output captured, and bounded. Check for a live login first: without
// one tsh starts an SSO login, which from the daemon is a browser window
// nobody asked for.
func AppLoginQuiet(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, appLoginTimeout)
	defer cancel()
	_, err := runCtx(ctx, "app", "login", name)
	return err
}

// appLogoutTimeout bounds `tsh app logout`, which asks the cluster to end
// the session: `prism down` runs two, and has to work offline.
const appLogoutTimeout = 10 * time.Second

// AppLogout drops cached app credentials. Best-effort.
func AppLogout(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), appLogoutTimeout)
	defer cancel()
	_, _ = runCtx(ctx, "app", "logout", name)
}

// Status describes the current tsh session.
type Status struct {
	ProfileURL string    `json:"profile_url"`
	Username   string    `json:"username"`
	Cluster    string    `json:"cluster"`
	ValidUntil time.Time `json:"valid_until"`
}

// LoggedIn reports whether the status describes a profile at all.
//
// StatusJSON answers "not logged in" with a zero Status rather than an
// error, and a zero ValidUntil reads as expired, so without this a
// machine that has never logged in gets told its login "expired at
// 0001-01-01".
func (s *Status) LoggedIn() bool {
	return s != nil && s.Cluster != "" && !s.ValidUntil.IsZero()
}

func (s *Status) IsExpired() bool {
	if s == nil || s.ValidUntil.IsZero() {
		return true
	}
	return time.Now().After(s.ValidUntil)
}

// statusTimeout bounds `tsh status`, which answers from local files.
const statusTimeout = 10 * time.Second

// StatusJSON returns the active tsh profile. It never logs in, and it
// doesn't wait for the cluster: with a live login, `tsh status` prints the
// profile and then connects to the cluster for its alerts, which on a dead
// network takes as long as the dial does. Launches, the identity watcher
// and `prism status --json` all wait on this, so it stops tsh once a live
// login has been printed. Without one tsh exits by itself, before it
// connects, and how it exits says which kind of "no login" it is.
func StatusJSON() (*Status, error) {
	bin, err := tshBin()
	if err != nil {
		return nil, fmt.Errorf("tsh not found: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	cmd := exec.CommandContext(ctx, bin, proxyArgs([]string{"status", "--format=json"})...)
	// On Windows a managed-updates tsh is a child of the one started here,
	// and outlives it with its output still open.
	cmd.WaitDelay = time.Second
	HideWindow(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("tsh status: %w", err)
	}
	defer context.AfterFunc(ctx, func() { _ = stdout.Close() })()

	var raw struct {
		Active *Status `json:"active"`
	}
	parseErr := json.NewDecoder(stdout).Decode(&raw)
	if parseErr == nil && raw.Active.LoggedIn() && !raw.Active.IsExpired() {
		_ = cmd.Process.Kill()
		go func() {
			_ = cmd.Wait()
			cancel()
		}()
		return raw.Active, nil
	}
	defer cancel()
	_, _ = io.Copy(io.Discard, stdout)
	err = cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("tsh status: no answer in %s", statusTimeout)
	case err != nil:
		err = fmt.Errorf("tsh status: %w (stderr: %s)", err, bytes.TrimSpace(stderr.Bytes()))
		if noUsableLogin(err) {
			return &Status{}, nil
		}
		return nil, err
	case parseErr != nil:
		return nil, fmt.Errorf("parse tsh status: %w", parseErr)
	case raw.Active == nil:
		return &Status{}, nil
	}
	return raw.Active, nil
}

// noUsableLogin reports whether `tsh status` failed because there is no
// login to report rather than because something went wrong. An expired
// profile counts: tsh exits non-zero with "Active profile expired", and
// surfacing that verbatim means prism's own messages carry tsh's
// wrapped stderr and ANSI colour codes instead of saying which cluster
// needs a login.
//
// Callers tell the two cases apart with Status.LoggedIn: a zero Status
// is "nothing usable", and IsExpired is true for it either way.
func noUsableLogin(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, sign := range []string{"not logged in", "no profiles", "profile expired", "credentials have expired"} {
		if strings.Contains(msg, sign) {
			return true
		}
	}
	return false
}
