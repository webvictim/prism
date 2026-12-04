// Command faketsh stands in for tsh in prism's integration tests.
//
// It holds no behaviour of its own. `tsh proxy app <name> --port N`
// becomes a plain HTTP reverse proxy from 127.0.0.1:N to the fake gateway
// the test runs, marking each request with the app it came through, the
// way a real app tunnel fronts the cluster's LLM proxy. Every other
// command is sent to the gateway's /_fake/tsh endpoint, which decides
// what tsh prints and how it exits, and records that it was run.
//
// The gateway's address comes from PRISM_FAKE_GATEWAY. With it unset the
// command fails, so the binary can never be mistaken for a working tsh.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// AppHeader names the app a request came through. The fake gateway
// routes on it, since both apps' requests arrive at one server.
const AppHeader = "X-Fake-App"

func main() {
	gw := os.Getenv("PRISM_FAKE_GATEWAY")
	if gw == "" {
		fmt.Fprintln(os.Stderr, "faketsh: PRISM_FAKE_GATEWAY is not set")
		os.Exit(2)
	}
	args := os.Args[1:]
	if app, port, ok := proxyApp(args); ok {
		if err := serveTunnel(gw, app, port); err != nil {
			fmt.Fprintln(os.Stderr, "faketsh:", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(relay(gw, args))
}

// proxyApp recognises `[globals] proxy app <name> --port <n>`.
func proxyApp(args []string) (app string, port int, ok bool) {
	i := slices.Index(args, "proxy")
	if i < 0 || i+2 >= len(args) || args[i+1] != "app" {
		return "", 0, false
	}
	app = args[i+2]
	for j := i + 3; j < len(args); j++ {
		var v string
		switch {
		case args[j] == "--port" && j+1 < len(args):
			v = args[j+1]
		case len(args[j]) > 7 && args[j][:7] == "--port=":
			v = args[j][7:]
		default:
			continue
		}
		p, err := strconv.Atoi(v)
		if err != nil {
			return "", 0, false
		}
		return app, p, true
	}
	return "", 0, false
}

func serveTunnel(gw, app string, port int) error {
	target, err := url.Parse(gw)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	base := rp.Director
	rp.Director = func(r *http.Request) {
		base(r)
		r.Header.Set(AppHeader, app)
	}
	// Streamed replies have to reach prism as they are written.
	rp.FlushInterval = -1

	// Tests that kill a tunnel find it here.
	if dir := os.Getenv("PRISM_FAKE_TSH_PIDS"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, app+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
	}

	// A daemon killed with SIGKILL can't stop its tunnels, and one left
	// behind would hold its port for the next test. Real tsh outlives its
	// parent too, which is prism's problem to solve and not this fake's.
	parent := os.Getppid()
	go func() {
		for range time.Tick(200 * time.Millisecond) {
			if os.Getppid() != parent {
				os.Exit(0)
			}
		}
	}()
	return http.Serve(ln, rp)
}

// reply is what the gateway wants tsh to have done.
type reply struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Exit   int    `json:"exit"`
}

func relay(gw string, args []string) int {
	body, _ := json.Marshal(map[string]any{"args": args})
	resp, err := http.Post(gw+"/_fake/tsh", "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, "faketsh: gateway unreachable:", err)
		return 1
	}
	defer resp.Body.Close()
	var r reply
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		fmt.Fprintln(os.Stderr, "faketsh: bad gateway reply:", err)
		return 1
	}
	fmt.Fprint(os.Stdout, r.Stdout)
	fmt.Fprint(os.Stderr, r.Stderr)
	return r.Exit
}
