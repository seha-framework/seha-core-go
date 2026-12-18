package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/seha-framework/seha-core-go/i18n"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/seha-framework/seha-core-go/config"
	"github.com/seha-framework/seha-core-go/kernel"
	"github.com/seha-framework/seha-core-go/project"
	"github.com/seha-framework/seha-core-go/unit"
)

// runUnits starts every unit of the project. Go units share one binary built from ./app: the kernel
// serves only the routes of the unit named by SEHA_UNIT_NAME.
func runUnits(root string, env []string, errw io.Writer) int {
	m, err := project.Load(root)
	if err != nil {
		i18n.Fprintf(errw, "lode run: %v\n", err)
		return 1
	}
	// Ctrl-C reaches the children directly (same process group): they stop cleanly.
	signal.Ignore(os.Interrupt)
	runDir := filepath.Join(root, "var", "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		i18n.Fprintf(errw, "lode run: %v\n", err)
		return 1
	}
	// go build reuses its cache and leaves an up-to-date binary untouched, so
	// restarts after a small change only recompile what changed.
	bin := filepath.Join(runDir, "app.bin")
	if c := start(root, "go", []string{"build", "-o", bin, "./app"}, env, errw); wait(c) != 0 {
		return 1
	}
	if len(m.Units) == 1 {
		p := start(root, bin, nil, env, errw)
		if p == nil {
			return 1
		}
		return supervise([]*exec.Cmd{p})
	}
	for _, u := range m.Units {
		if u.Lang != "go" && ((u.Lang != "php" && u.Lang != "python" && u.Lang != "rust") || u.Gateway) {
			i18n.Fprintf(errw, "lode run: unit %s: the %s core is not available for this role yet\n", u.Name, u.Lang)
			return 1
		}
	}
	env = append(env, unit.TokenEnv+"="+unit.NewToken())
	foreign, err := foreignEnv(root)
	if err != nil {
		i18n.Fprintf(errw, "lode run: %v\n", err)
		return 1
	}
	var procs []*exec.Cmd
	stopAll := func() {
		for _, p := range procs {
			if p.Process != nil {
				p.Process.Signal(os.Interrupt)
			}
		}
	}
	gw := m.Gateway()
	for _, u := range m.Units {
		if u.Gateway {
			continue
		}
		name, args := bin, []string(nil)
		uenv := append(append([]string{}, env...), kernel.UnitEnv+"="+u.Name, "SEHA_UNIT_SOCKET="+kernel.SocketPath(root, u.Name))
		switch u.Lang {
		case "php":
			name, args = "php", []string{filepath.Join("units", u.Name, "main.php")}
			uenv = append(uenv, foreign...)
		case "python":
			name, args = "python3", []string{"-I", filepath.Join("units", u.Name, "main.py")}
			uenv = append(uenv, foreign...)
		case "rust":
			exe, err := cargoBuild(root, filepath.Join("units", u.Name, "Cargo.toml"), env, errw)
			if err != nil {
				i18n.Fprintf(errw, "lode run: unit %s: %v\n", u.Name, err)
				stopAll()
				return 1
			}
			name, args = exe, nil
			uenv = append(uenv, foreign...)
		}
		p := start(root, name, args, uenv, errw)
		if p == nil {
			stopAll()
			return 1
		}
		procs = append(procs, p)
		sock := kernel.SocketPath(root, u.Name)
		ready := false
		for range 100 {
			if _, err := os.Stat(sock); err == nil {
				ready = true
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !ready {
			i18n.Fprintf(errw, "lode run: unit %s does not start\n", u.Name)
			stopAll()
			return 1
		}
	}
	p := start(root, bin, nil, append(env, kernel.UnitEnv+"="+gw.Name), errw)
	if p == nil {
		stopAll()
		return 1
	}
	procs = append(procs, p)

	return supervise(procs)
}

// supervise waits for procs. When one exits, or when lode receives SIGTERM or
// SIGHUP, the others are told to stop, so no server outlives lode.
func supervise(procs []*exec.Cmd) int {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	stopAll := func(sig os.Signal) {
		for _, p := range procs {
			if p.Process != nil {
				p.Process.Signal(sig)
			}
		}
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sigs:
			stopAll(syscall.SIGTERM)
		case <-done:
		}
	}()
	codes := make([]int, len(procs))
	var once sync.Once
	var wg sync.WaitGroup
	for i, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = wait(p)
			once.Do(func() { stopAll(os.Interrupt) })
		}()
	}
	wg.Wait()
	for _, c := range codes {
		if c != 0 {
			return c
		}
	}
	return 0
}

// foreignEnv gives units written in other languages what they cannot read
// from the Go configuration: the database driver, URL and statement timeout.
func foreignEnv(root string) ([]string, error) {
	cfg, err := config.Load(root, envOrLocal())
	if err != nil {
		return nil, err
	}
	d := cfg.Database
	url := d.URL
	if url == "" && d.URLEnv != "" {
		url = os.Getenv(d.URLEnv)
	}
	if p, ok := strings.CutPrefix(url, "sqlite:"); ok && p != ":memory:" && !filepath.IsAbs(p) {
		url = "sqlite:" + filepath.Join(root, p)
	}
	out := []string{"SEHA_DB_DRIVER=" + d.Driver, "SEHA_ENV=" + envOrLocal()}
	if url != "" {
		out = append(out, "SEHA_DB_URL="+url)
	}
	if t := d.StatementTimeout.D(); t > 0 {
		out = append(out, "SEHA_DB_TIMEOUT_MS="+strconv.FormatInt(t.Milliseconds(), 10))
	}
	return out, nil
}

// cargoBuild builds a Rust unit and returns the path of its binary, so the
// unit starts without cargo checking the build again.
func cargoBuild(root, manifest string, env []string, errw io.Writer) (string, error) {
	cmd := exec.Command("cargo", "build", "--quiet", "--message-format=json-render-diagnostics", "--manifest-path", manifest)
	cmd.Dir, cmd.Env, cmd.Stderr = root, env, errw
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	exe := ""
	for _, line := range bytes.Split(out, []byte("\n")) {
		var msg struct {
			Reason     string  `json:"reason"`
			Executable *string `json:"executable"`
		}
		if json.Unmarshal(line, &msg) == nil && msg.Reason == "compiler-artifact" && msg.Executable != nil {
			exe = *msg.Executable
		}
	}
	if exe == "" {
		return "", errors.New("cargo build produced no executable")
	}
	return exe, nil
}

func start(dir, name string, args, env []string, errw io.Writer) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = os.Stdout, errw
	if err := cmd.Start(); err != nil {
		i18n.Fprintf(errw, "lode run: %v\n", err)
		return nil
	}
	return cmd
}

func wait(cmd *exec.Cmd) int {
	if cmd == nil {
		return 1
	}
	if err := cmd.Wait(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ee.ExitCode() < 0 {
				return 0 // stopped by signal
			}
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}
