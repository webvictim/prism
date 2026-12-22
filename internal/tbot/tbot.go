// Package tbot integrates Teleport Machine ID (`tbot`) as an
// alternative identity backend for prism's data-port subprocess.
// Replaces `tsh proxy app` with `tbot start` running
// application-tunnel services against the cluster-wide anthropic and
// openai apps.
//
// Bootstrap happens once via `prism tbot bootstrap` (writes the
// role / bot / token / tbot.yaml files) plus a few `tctl create -f`
// invocations by the user. From then on the daemon owns tbot.yaml,
// rewriting `services[].app_name` and listen ports on each spawn so
// they match the current state.json. Role / bot / token resources
// are owner-scoped and never change after bootstrap.
package tbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/webvictim/prism/internal/tshwrap"
	"github.com/webvictim/prism/internal/tunnel"
)

// SidecarFilename is the name of the prism-managed JSON file inside
// the tbot working directory. It carries the values that prism needs
// to rewrite tbot.yaml at daemon startup (token name, registration
// secret, proxy server, role/bot names for diagnostics).
const SidecarFilename = ".prism-tbot.json"

// SidecarConfig is what `prism tbot configure` writes and what the
// daemon reads at startup to construct a Runtime. Kept separate from
// state.json on purpose: this is per-tbot-install, persistent across
// `prism down --rm` cycles, and contains a secret we'd rather not
// duplicate in state files.
type SidecarConfig struct {
	ProxyServer        string `json:"proxy_server"`
	TokenName          string `json:"token_name"`
	RegistrationSecret string `json:"registration_secret"`
	RoleName           string `json:"role_name,omitempty"`
	BotName            string `json:"bot_name,omitempty"`
	// MachineID ties this identity to the machine it was issued to, so
	// a copy of the directory on another computer can be recognised
	// rather than silently renewing the same bot from two places. See
	// machine.go; empty means "not recorded yet", not "any machine".
	MachineID string `json:"machine_id,omitempty"`
	// BotLabel is the MachineLabel value prism put on the bot in the
	// cluster (MachineHash of MachineID): written by a fresh bootstrap,
	// whose bot.yaml carries it, by reset, and by `prism tbot label`. It
	// lets doctor, which never asks the cluster, tell whether this
	// machine's bot has been labelled. Empty means not yet, as for every
	// bot made before prism labelled them.
	BotLabel string `json:"bot_label,omitempty"`
}

// SidecarPath returns the absolute path to .prism-tbot.json inside the
// given tbot directory.
func SidecarPath(dir string) string { return filepath.Join(dir, SidecarFilename) }

// TbotYAMLPath returns the absolute path to tbot.yaml inside the given
// tbot directory.
func TbotYAMLPath(dir string) string { return filepath.Join(dir, "tbot.yaml") }

// StorageDirPath returns the absolute path to the storage subdirectory
// tbot uses to persist its bound-keypair state.
func StorageDirPath(dir string) string { return filepath.Join(dir, "storage") }

// IdentityDirName is the subdirectory tbot writes the short-lived tsh
// identity into; see RenderTbotYAML.
const IdentityDirName = "tsh-identity"

// IdentityDirPath is where tbot writes the short-lived tsh identity that
// lets prism list the cluster's apps, and the models they serve, without
// a tsh login.
func IdentityDirPath(dir string) string { return filepath.Join(dir, IdentityDirName) }

// IdentityFilePath is the identity file inside IdentityDirPath, the one
// `tsh -i` takes.
func IdentityFilePath(dir string) string { return filepath.Join(IdentityDirPath(dir), "identity") }

// LoadSidecar reads the sidecar JSON. Returns a wrapped error pointing
// users at `prism tbot bootstrap` when the file is missing.
func LoadSidecar(dir string) (*SidecarConfig, error) {
	p := SidecarPath(dir)
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("tbot sidecar %s not found — run `prism tbot bootstrap` and `prism tbot configure` first", p)
		}
		return nil, fmt.Errorf("read %s: %w", p, err)
	}
	var c SidecarConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	return &c, nil
}

// SaveSidecar writes the sidecar JSON atomically (mode 0600 — it
// contains the bound-keypair registration secret).
func SaveSidecar(dir string, c *SidecarConfig) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p := SidecarPath(dir)
	tmp := p + ".tmp"
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Validate checks that the tbot working directory is in a state where
// the daemon can spawn tbot against it: sidecar + tbot.yaml + storage
// dir all present. Returns a list of human-readable problems (empty
// when all good) so the caller can present them all at once.
func Validate(dir string) []string {
	var problems []string
	if _, err := os.Stat(SidecarPath(dir)); err != nil {
		problems = append(problems, fmt.Sprintf("%s missing — run `prism tbot configure`", SidecarPath(dir)))
	}
	if _, err := os.Stat(TbotYAMLPath(dir)); err != nil {
		problems = append(problems, fmt.Sprintf("%s missing — run `prism tbot configure`", TbotYAMLPath(dir)))
	}
	if fi, err := os.Stat(StorageDirPath(dir)); err != nil || !fi.IsDir() {
		problems = append(problems, fmt.Sprintf("%s missing — run `prism tbot bootstrap` to create it", StorageDirPath(dir)))
	}
	return problems
}

// Runtime is the tunnel.Runtime implementation that drives `tbot`.
// Constructed by the daemon from state.TbotDir + the on-disk sidecar.
type Runtime struct {
	Dir       string
	LocalPort int
	// DiagPort is the address `tbot start --diag-addr` binds to. When
	// non-zero we pass --diag-addr to the subprocess; prism (and the
	// user) can then GET /livez or /readyz to introspect tbot's
	// internal state without going through the data tunnel. 0 means
	// no diag endpoint is wired up.
	DiagPort int
	// OpenAIPort, when non-zero, adds a second application-tunnel
	// service to tbot.yaml targeting the cluster-wide "openai" app.
	OpenAIPort int
	Sidecar    *SidecarConfig
	Logger     *log.Logger
}

// Prepare rewrites <Dir>/tbot.yaml with the current app names and
// local ports. Called by the tunnel supervisor before each spawn so
// every restart re-renders the config first.
func (r *Runtime) Prepare(_ context.Context, info tunnel.AppInfo) error {
	if r.Sidecar == nil {
		return fmt.Errorf("tbot.Runtime: Sidecar is nil")
	}
	services := []AppTunnelService{
		{Name: AppTunnelServiceName, AppName: info.AppName, Port: info.LocalPort},
	}
	if r.OpenAIPort > 0 {
		services = append(services, AppTunnelService{
			Name:    OpenAITunnelServiceName,
			AppName: "openai",
			Port:    r.OpenAIPort,
		})
	}
	if err := os.MkdirAll(IdentityDirPath(r.Dir), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", IdentityDirPath(r.Dir), err)
	}
	body := RenderTbotYAML(TbotYAMLOpts{
		TokenName:          r.Sidecar.TokenName,
		RegistrationSecret: r.Sidecar.RegistrationSecret,
		StoragePath:        StorageDirPath(r.Dir),
		Services:           services,
		IdentityOutput:     IdentityDirPath(r.Dir),
		ProxyServer:        withPort(r.Sidecar.ProxyServer),
	})
	if err := os.WriteFile(TbotYAMLPath(r.Dir), body, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", TbotYAMLPath(r.Dir), err)
	}
	if r.Logger != nil {
		r.Logger.Printf("tbot: rewrote %s (app=%s port=%d, openai_port=%d)", TbotYAMLPath(r.Dir), info.AppName, info.LocalPort, r.OpenAIPort)
	}
	return nil
}

// Command returns the `tbot start -c <tbot.yaml>` exec.Cmd that the
// tunnel supervisor will Start() and Wait() on. Includes
// `--diag-addr 127.0.0.1:<DiagPort>` when DiagPort is non-zero so
// the resulting subprocess exposes /livez and /readyz for
// introspection.
func (r *Runtime) Command(ctx context.Context, _ tunnel.AppInfo) *exec.Cmd {
	args := []string{"start", "-c", TbotYAMLPath(r.Dir)}
	if r.DiagPort > 0 {
		args = append(args, "--diag-addr", fmt.Sprintf("127.0.0.1:%d", r.DiagPort))
	}
	bin, err := tshwrap.LookPathStrict("tbot")
	if err != nil {
		bin = "tbot"
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = commandEnv(os.Environ())
	return cmd
}

// commandEnv is environ without the variables tbot puts ahead of its
// config file: the cluster to join, the token to join with, or a whole
// config. A shell's TELEPORT_PROXY for another cluster, which a daemon
// inherits, had tbot take this cluster's token there.
func commandEnv(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "TELEPORT_PROXY", "TELEPORT_AUTH_SERVER", "TELEPORT_BOT_TOKEN", "TBOT_CONFIG", "TBOT_CONFIG_PATH":
			return true
		}
		return false
	})
}

// withPort is addr with the default port when it names none, as tbot
// needs it. A sidecar keeps the address as it was typed.
func withPort(addr string) string {
	if addr == "" || strings.Contains(addr, ":") {
		return addr
	}
	return addr + ":443"
}

// DiagHealth is the result of probing tbot's --diag-addr endpoints.
type DiagHealth struct {
	// Reachable is true if the diag listener accepted a connection.
	// False means tbot isn't running, hasn't bound the port yet, or
	// was started without --diag-addr.
	Reachable bool
	// Live mirrors /livez: 2xx means tbot's process loop is healthy.
	// Always true when Reachable since tbot binds livez before any
	// service starts.
	Live bool
	// Ready mirrors /readyz/<service>: 2xx means the application-tunnel
	// service is up. False can mean "still joining" or "credential
	// issuance failed".
	Ready bool
	// Degraded is true when the tunnel itself is ready but other tbot
	// infrastructure services (heartbeat, ca-rotation) are unhealthy.
	// This predicts imminent tunnel failure once cached credentials expire.
	Degraded bool
	// DegradedReason is the body of the rolled-up /readyz when Degraded.
	DegradedReason string
	// Err is the most recent connection / non-2xx error, or nil.
	Err error
	// ReadyBody is the body of /readyz/<service> if non-2xx — usually
	// carries a JSON snippet from tbot describing what's wrong.
	ReadyBody string
}

// ProbeDiag fetches /livez and /readyz from a tbot --diag-addr endpoint
// on 127.0.0.1:port. Returns a structured snapshot suitable for
// surfacing in `prism status` / `prism tbot status`.
func ProbeDiag(ctx context.Context, port int) DiagHealth {
	out := DiagHealth{}
	if port <= 0 {
		out.Err = fmt.Errorf("no diag port configured")
		return out
	}
	client := &http.Client{Timeout: 3 * time.Second}
	get := func(path string) (int, string, error) {
		url := fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, string(body), nil
	}
	if code, _, err := get("/livez"); err != nil {
		out.Err = err
		return out
	} else {
		out.Reachable = true
		out.Live = code/100 == 2
	}
	// Check the per-service /readyz/<name> to determine whether the
	// application-tunnel specifically is serving traffic.
	code, body, err := get("/readyz/" + AppTunnelServiceName)
	if err != nil {
		out.Err = err
		return out
	}
	out.Ready = code/100 == 2
	if !out.Ready {
		out.ReadyBody = body
		return out
	}

	// Also check the rolled-up /readyz. If the tunnel is ready but the
	// overall tbot health is unhealthy (heartbeat, ca-rotation failures),
	// flag as degraded — credentials will eventually expire.
	rollupCode, rollupBody, err := get("/readyz")
	if err != nil {
		return out
	}
	if rollupCode/100 != 2 {
		out.Degraded = true
		out.DegradedReason = rollupBody
	}
	return out
}

// Name identifies the runtime in log prefixes.
func (*Runtime) Name() string { return "tbot" }

// WatchTshIdentity is false for tbot: tbot refreshes its own identity
// continuously and we have no tsh login to poll.
func (*Runtime) WatchTshIdentity() bool { return false }

// Compile-time check that *Runtime implements tunnel.Runtime.
var _ tunnel.Runtime = (*Runtime)(nil)
