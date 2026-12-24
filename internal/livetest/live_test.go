// Package livetest runs the real aicapture next to real agents. They talk to
// a fake API in a network of their own, so nothing leaves the machine, and
// nothing else on it is touched.
//
// AICAPTURE_LIVE_TESTS=1 turns it on. It needs root, eCapture, and the agents
// that it should test on the PATH; others are skipped.
package livetest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	address = "10.99.0.1"
	baseURL = "https://" + address
	marker  = "AICAPTURE_LIVE_TESTS"
)

func TestMain(m *testing.M) {
	switch os.Getenv(marker) {
	case "", "inside":
		os.Exit(m.Run())
	}
	// A new network namespace has no way out, and connections to port 443
	// that --reset-connections closes can only be our own.
	cmd := exec.Command("unshare", append([]string{"--net", "--", "sh", "-c", `ip link set lo up && ip addr add ` + address + `/32 dev lo && exec "$0" "$@"`}, os.Args...)...)
	cmd.Env = append(os.Environ(), marker+"=inside")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "livetest:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// setup is what the tests share.
type setup struct {
	*testing.T
	dir, bin string
	api      *fakeAPI
	ca       string
	agents   map[string]string // name to program
}

func start(t *testing.T, agents ...string) *setup {
	t.Helper()
	return startIn(t, t.TempDir(), agents...)
}

func startIn(t *testing.T, dir string, agents ...string) *setup {
	t.Helper()
	if os.Getenv(marker) == "" {
		t.Skip("set " + marker + "=1 to run real agents")
	}
	s := &setup{T: t, dir: dir, api: newFakeAPI(), agents: map[string]string{}}
	var wg sync.WaitGroup
	for _, name := range agents {
		path, err := exec.LookPath(name)
		if err == nil {
			path, err = filepath.EvalSymlinks(path)
		}
		if err != nil {
			t.Logf("%s isn't installed", name)
			continue
		}
		// Probes attach to a file, so with a copy, other running agents aren't
		// observed.
		s.agents[name] = filepath.Join(s.dir, "test-"+name)
		wg.Go(func() { run(t, "cp", "--reflink=auto", path, s.agents[name]) })
	}
	s.bin = filepath.Join(s.dir, "aicapture")
	wg.Go(func() { run(t, "go", "build", "-o", s.bin, "../../cmd/aicapture") })
	wg.Wait()
	if len(s.agents) == 0 {
		t.Skip("none of the agents is installed")
	}
	listener, err := net.Listen("tcp", address+":443")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(s.api)
	server.Listener.Close()
	server.Listener = listener
	server.EnableHTTP2 = true
	var ca string
	server.TLS, ca = certificate(t)
	server.StartTLS()
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	s.ca = filepath.Join(s.dir, "ca.pem")
	s.write("ca.pem", ca)
	s.write("config.toml", s.config())
	return s
}

func run(t *testing.T, name string, args ...string) {
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Errorf("%s: %v: %s", name, err, out)
	}
}

func (s *setup) write(name, content string) {
	s.Helper()
	path := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		s.Fatal(err)
	}
}

func (s *setup) config() string {
	var b strings.Builder
	b.WriteString("interface = \"lo\"\n[probes]\ntls = false\n")
	for _, name := range []string{"claude", "codex", "crush", "opencode", "aider", "gemini"} {
		fmt.Fprintf(&b, "[profiles.%s]\n", name)
		path := s.agents[name]
		if path == "" {
			b.WriteString("enabled = false\n")
			continue
		}
		fmt.Fprintf(&b, "executables = [%q]\n", path)
		if name == "crush" {
			fmt.Fprintf(&b, "gotls = [%q]\n", path)
		}
	}
	return b.String()
}

// capture is a running aicapture.
type capture struct {
	*setup
	cmd    *exec.Cmd
	stdout bytes.Buffer
	mu     sync.Mutex
	log    strings.Builder
	stop   func() // and wait
}

func (s *setup) capture(cmd *exec.Cmd) *capture {
	s.Helper()
	c := &capture{setup: s, cmd: cmd}
	cmd.Stdout = &c.stdout
	cmd.Dir = s.dir
	stderr, err := cmd.StderrPipe()
	if err != nil {
		s.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		s.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for lines := bufio.NewScanner(stderr); lines.Scan(); {
			c.mu.Lock()
			c.log.WriteString(lines.Text() + "\n")
			c.mu.Unlock()
		}
		io.Copy(io.Discard, stderr)
	})
	c.stop = sync.OnceFunc(func() {
		cmd.Process.Signal(syscall.SIGINT)
		wg.Wait()
		if err := cmd.Wait(); err != nil {
			s.Errorf("aicapture: %v\n%s", err, c.logged())
		}
	})
	s.Cleanup(c.stop)
	return c
}

func (c *capture) logged() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.log.String()
}

// waitFor waits until the log has n matches.
func (c *capture) waitFor(pattern string, n int) {
	c.Helper()
	re := regexp.MustCompile(pattern)
	for deadline := time.Now().Add(20 * time.Second); len(re.FindAllString(c.logged(), -1)) < n; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.Fatalf("fewer than %d times %q in the log:\n%s", n, pattern, c.logged())
		}
	}
}

type request struct {
	Schema, Agent, Model, Endpoint, Error string
	Status                                int
	CaptureError                          string `json:"capture_error"`
	SessionID                             string `json:"session_id"`
	SubagentID                            string `json:"subagent_id"`
	SubagentType                          string `json:"subagent_type"`
	InputTokens                           int    `json:"input_tokens"`
	CacheReadTokens                       int    `json:"cache_read_tokens"`
	Destination                           string
	BytesOut                              int `json:"bytes_out"`
}

// lines returns what was exported for each agent.
func (c *capture) lines(schema string) map[string][]request {
	c.Helper()
	out := map[string][]request{}
	for l := range bytes.Lines(c.stdout.Bytes()) {
		var r request
		if err := json.Unmarshal(l, &r); err != nil {
			c.Fatalf("%v: %s", err, l)
		}
		if r.Schema == schema {
			out[r.Agent] = append(out[r.Agent], r)
		}
	}
	return out
}

// agent prepares a command that runs an agent with one prompt.
func (s *setup) agent(ctx context.Context, name string) *exec.Cmd {
	home := filepath.Join(s.dir, "home-"+name)
	env := []string{"PATH=" + os.Getenv("PATH"), "TERM=dumb", "HOME=" + home, "SSL_CERT_FILE=" + s.ca, "NODE_EXTRA_CA_CERTS=" + s.ca, "TEST_KEY=dummy",
		"XDG_CONFIG_HOME=" + home + "/config", "XDG_DATA_HOME=" + home + "/data", "XDG_STATE_HOME=" + home + "/state", "XDG_CACHE_HOME=" + home + "/cache"}
	s.write("home-"+name+"/work/README", "nothing\n")
	var args []string
	switch name {
	case "claude":
		env = append(env, "ANTHROPIC_BASE_URL="+baseURL, "ANTHROPIC_API_KEY=dummy", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
		args = []string{"-p", mainPrompt, "--model", "claude-haiku-5-5", "--strict-mcp-config"}
	case "codex":
		s.write("home-codex/codex/config.toml", `model = "m"
model_provider = "test"
[analytics]
enabled = false
[model_providers.test]
name = "test"
base_url = "`+baseURL+`/v1"
wire_api = "responses"
env_key = "TEST_KEY"
supports_websockets = true
`)
		env = append(env, "CODEX_HOME="+home+"/codex", "CODEX_CA_CERTIFICATE="+s.ca)
		args = []string{"exec", "--skip-git-repo-check", "-s", "read-only", mainPrompt}
	case "opencode":
		s.write("home-opencode/work/opencode.json", `{"autoupdate":false,"share":"disabled","model":"test/m","small_model":"test/m","provider":{"test":{"npm":"@ai-sdk/openai-compatible","name":"test",
			"options":{"baseURL":"`+baseURL+`/v1","apiKey":"dummy"},"models":{"m":{"name":"m"}}}}}`)
		args = []string{"run", "--standalone", "--auto", "--model", "test/m", mainPrompt}
	case "crush":
		s.write("home-crush/config/crush/crush.json", `{"options":{"disable_provider_auto_update":true,"disable_metrics":true},
			"models":{"large":{"provider":"test","model":"m"},"small":{"provider":"test","model":"m"}},
			"providers":{"test":{"type":"openai-compat","base_url":"`+baseURL+`/v1","api_key":"dummy","discover_models":false,
				"models":[{"id":"m","name":"m","context_window":100000,"default_max_tokens":1000}]}}}`)
		args = []string{"run", "--quiet", mainPrompt}
	}
	cmd := exec.CommandContext(ctx, s.agents[name], args...)
	cmd.Env, cmd.Dir = env, home+"/work"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd
}

func (s *setup) runAgents() {
	ctx, cancel := context.WithTimeout(s.Context(), 40*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for name := range s.agents {
		cmd := s.agent(ctx, name)
		wg.Go(func() {
			if out, err := cmd.CombinedOutput(); err != nil {
				s.Errorf("%s: %v: %s", name, err, out[max(0, len(out)-1500):])
			}
		})
	}
	wg.Wait()
	time.Sleep(time.Second) // the last events are on their way
}

func (c *capture) checkAll() {
	c.Helper()
	requests, traffic := c.lines("aicapture.request.v1"), c.lines("aicapture.traffic.v1")
	for name := range c.agents {
		main, sub := map[string]bool{}, map[string]bool{}
		for _, r := range requests[name] {
			if r.Status != 200 || r.CaptureError != "" || r.Error != "" || r.InputTokens != 50 || r.CacheReadTokens != 40 {
				if r.InputTokens != 0 || r.CaptureError != "" { // Codex prepares its connection with an empty request
					c.Errorf("%s: %+v", name, r)
				}
			}
			if r.SessionID == "" {
				c.Errorf("%s: no session: %+v", name, r)
			} else if r.SubagentID != "" {
				sub[r.SessionID] = true
				c.Logf("%s: subagent %s %s of %s", name, r.SubagentType, r.SubagentID, r.SessionID)
			} else {
				main[r.SessionID] = true
			}
		}
		c.Logf("%s: %d requests, %d sessions, %d of them with subagents", name, len(requests[name]), len(main), len(sub))
		switch {
		case len(main) == 0:
			c.Errorf("%s: no request was read\n%s", name, c.logged())
		case name == "crush":
			if len(main) != 2 { // it doesn't say which session is a subagent
				c.Errorf("crush: %d sessions, want 2", len(main))
			}
		case len(sub) == 0:
			c.Errorf("%s: no subagent", name)
		}
		for session := range sub {
			if !main[session] {
				c.Errorf("%s: a subagent belongs to the unknown session %s", name, session)
			}
		}
		sent := 0
		for _, f := range traffic[name] {
			if f.Destination == "inference" {
				sent = max(sent, f.BytesOut)
			}
		}
		if sent == 0 {
			c.Errorf("%s: no traffic", name)
		}
	}
}

// waitForProbes returns when every agent can be read.
func (c *capture) waitForProbes() {
	c.waitFor(`probe_started`, len(c.agents))
	if c.agents["crush"] != "" {
		time.Sleep(2 * time.Second) // eCapture doesn't say when it is ready
	}
}

func TestReadsAgentsAndTheirSubagents(t *testing.T) {
	s := start(t, "claude", "codex", "crush", "opencode")
	c := s.capture(exec.Command(s.bin, "capture", "--mode", "all", "--verbose", "--config", s.dir+"/config.toml"))
	c.waitForProbes()
	s.runAgents()
	c.stop()
	c.checkAll()
}

// These agents keep one connection that can only be read from its start.
func TestResetConnections(t *testing.T) {
	for _, agent := range []string{"crush", "codex"} {
		for _, reset := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, reset %t", agent, reset), func(t *testing.T) {
				s := start(t, agent)
				hold := make(chan struct{})
				release := sync.OnceFunc(func() { close(hold) })
				t.Cleanup(release)
				s.api.hold = hold
				ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
				defer cancel()
				cmd := s.agent(ctx, agent)
				var out bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &out
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-s.api.held: // it is connected, and waits for an answer
				case <-time.After(20 * time.Second):
					t.Fatal("the agent asked nothing")
				}
				args := []string{"capture", "--verbose", "--config", s.dir + "/config.toml"}
				if reset {
					args = append(args, "--reset-connections")
				}
				c := s.capture(exec.Command(s.bin, args...))
				c.waitForProbes()
				if reset {
					c.waitFor(`connections_reset .*matched=[1-9]`, 1)
				}
				release()
				if err := cmd.Wait(); err != nil {
					t.Errorf("%s didn't recover: %v: %s", agent, err, out.String())
				}
				time.Sleep(time.Second)
				c.stop()
				read := 0
				if n := len(c.lines("aicapture.request.v1")[""]); n > 0 {
					t.Errorf("%d requests don't name their agent", n)
				}
				for _, r := range c.lines("aicapture.request.v1")[agent] {
					// A subagent of Codex has a connection of its own.
					if r.Status == 200 && r.InputTokens == 50 && r.CaptureError == "" && r.SubagentID == "" {
						read++
					}
				}
				t.Logf("%d requests answered, %d read", s.api.answered.Load(), read)
				if (read > 0) != reset {
					t.Errorf("%d requests were read\n%s", read, c.logged())
				}
			})
		}
	}
}

// TestSystemdUnit runs the example unit's command with the rights that the
// unit gives it, as a service that doesn't outlive the test.
func TestSystemdUnit(t *testing.T) {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		t.Skip("no systemd")
	}
	// The service's user can't look into the usual directory for tests.
	dir, err := os.MkdirTemp("/var/tmp", "aicapture-livetest-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := startIn(t, dir, "claude", "codex", "crush", "opencode")
	unit, err := os.ReadFile("../../examples/aicapture.service")
	if err != nil {
		t.Fatal(err)
	}
	paranoid, _ := os.ReadFile("/proc/sys/kernel/perf_event_paranoid")
	name := fmt.Sprintf("aicapture-livetest-%d", os.Getpid())
	args := []string{"--quiet", "--pipe", "--wait", "--collect", "--unit=" + name, fmt.Sprintf("--property=NetworkNamespacePath=/proc/%d/ns/net", os.Getpid())}
	var check, command string
	var capabilities []string
	_, service, _ := strings.Cut(string(unit), "[Service]\n")
	service, _, _ = strings.Cut(service, "\n[")
	for line := range strings.Lines(service) {
		line = strings.TrimSpace(line)
		if line == "# AmbientCapabilities=CAP_SYS_ADMIN" && strings.TrimSpace(string(paranoid)) > "2" {
			line = strings.TrimPrefix(line, "# ")
		}
		line = strings.NewReplacer("/usr/local/bin", dir, "/etc/aicapture", dir, "User=aicapture", "User=nobody", "Group=aicapture", "Group=nogroup").Replace(line)
		switch key, value, _ := strings.Cut(line, "="); {
		case line == "" || strings.HasPrefix(line, "#"):
		case key == "ExecStartPre":
			check = value
		case key == "ExecStart":
			command = value
		case key == "AmbientCapabilities": // systemd-run only uses the last one
			capabilities = append(capabilities, value)
		case strings.HasPrefix(key, "ConfigurationDirectory"), strings.HasPrefix(key, "Restart"): // would stay behind
		default:
			args = append(args, "--property="+line)
		}
	}
	args = append(args, "--property=AmbientCapabilities="+strings.Join(capabilities, " "), "--")
	if out, err := exec.Command("systemd-run", append(slices.Clip(args), strings.Fields(check)...)...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", check, err, out)
	}
	c := s.capture(exec.Command("systemd-run", append(args, strings.Fields(command+" --mode all --verbose")...)...))
	stop := c.stop
	c.stop = func() { run(t, "systemctl", "stop", name); stop() }
	t.Cleanup(func() { exec.Command("systemctl", "stop", name).Run() })
	c.waitForProbes()
	pid, err := exec.Command("systemctl", "show", "--property=MainPID", "--value", name).Output()
	if err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/status")
	if err != nil {
		t.Fatal(err)
	}
	t.Log(regexp.MustCompile(`(?m)^(Uid|CapEff|NoNewPrivs):.*`).FindAllString(string(status), -1))
	s.runAgents()
	c.stop()
	c.checkAll()
}
