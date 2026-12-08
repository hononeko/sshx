package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/hononeko/sshx/internal/completion"
	"github.com/hononeko/sshx/internal/sshconfig"
	"github.com/hononeko/sshx/internal/wizard"
)

func TestWriteHostTableAlignment(t *testing.T) {
	hosts := []sshconfig.HostItem{
		{Alias: "a-really-long-alias-name", HostName: "h.lan", User: "root", Port: 22, PubkeyAuth: true},
		{Alias: "b", Port: 2222, PubkeyAuth: true, IdentityFile: "~/.ssh/id_ed25519"},
	}
	var buf bytes.Buffer
	writeHostTable(&buf, hosts)
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected header, rule and 2 rows, got:\n%s", buf.String())
	}
	for _, col := range []struct {
		header string
		values []string
	}{
		{"TARGET", []string{"root@h.lan", "b"}},
		{"PORT", []string{"22", "2222"}},
		{"AUTH", []string{"Default", "id_ed25519"}},
	} {
		at := strings.Index(lines[0], col.header)
		for i, v := range col.values {
			if !strings.HasPrefix(lines[2+i][at:], v) {
				t.Errorf("expected %q under %s at column %d, got:\n%s", v, col.header, at, buf.String())
			}
		}
	}
}

func TestRunRejectsUnknownCommand(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".ssh"), 0700); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"lst"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for an unknown command, got %d", code)
	}
	if code := run([]string{"--bogus"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for an unknown option, got %d", code)
	}
	if code := run([]string{"rm"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for missing arguments, got %d", code)
	}
}

func TestApplyBuildInfo(t *testing.T) {
	saved := [3]string{Version, Commit, BuildDate}
	t.Cleanup(func() { Version, Commit, BuildDate = saved[0], saved[1], saved[2] })

	Version, Commit, BuildDate = "dev", "none", "unknown"
	applyBuildInfo(&debug.BuildInfo{
		Main: debug.Module{Version: "v1.2.3"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123456789abcdef"},
			{Key: "vcs.time", Value: "2026-10-02T09:00:00Z"},
		},
	})
	if Version != "v1.2.3" || Commit != "0123456" || BuildDate != "2026-10-02T09:00:00Z" {
		t.Errorf("unexpected build info: %s %s %s", Version, Commit, BuildDate)
	}

	Version = "v9.9.9"
	applyBuildInfo(&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}})
	if Version != "v9.9.9" {
		t.Errorf("expected -ldflags versions to take precedence, got %s", Version)
	}
}

func TestRunUpdateUsage(t *testing.T) {
	tmpDir := t.TempDir()
	if code := run([]string{"update", "extra"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for update with extra arguments, got %d", code)
	}
	if code := run([]string{"check-update", "extra"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for check-update with extra arguments, got %d", code)
	}
}

func TestAccessibleNeverOpensBrowser(t *testing.T) {
	tmpDir := t.TempDir()
	sshDir := filepath.Join(tmpDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(sshDir, "config")
	if err := os.WriteFile(cfg, []byte("Host test\n    HostName test.lan\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACCESSIBLE", "1")

	// run(nil) with ACCESSIBLE set should run cmdLs and never enter runTUILoop.
	code := run(nil, tmpDir)
	if code != 0 {
		t.Fatalf("run(nil) under ACCESSIBLE exit status = %d, want 0", code)
	}
}

func TestLsJSONOutput(t *testing.T) {
	tmpDir := t.TempDir()
	sshDir := filepath.Join(tmpDir, ".ssh")
	configDir := filepath.Join(sshDir, "config.d")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}

	mainConfig := `Include config.d/*

Host keyhost
    HostName key.lan
    User deploy
    Port 22
    IdentityFile ~/.ssh/id_ed25519

Host pwhost
    HostName pw.lan
    User admin
    Port 2222
    PubkeyAuthentication no

Host defaulthost
    HostName def.lan
`
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(mainConfig), 0600); err != nil {
		t.Fatal(err)
	}

	extraPath := filepath.Join(configDir, "extra.conf")
	extraConfig := `Host inchost
    HostName inc.lan
    User worker
    Port 2200
`
	if err := os.WriteFile(extraPath, []byte(extraConfig), 0600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	code := cmdLs([]string{"--json"}, &buf, tmpDir)
	if code != 0 {
		t.Fatalf("cmdLs --json exited with %d, want 0", code)
	}

	var hosts []hostJSON
	if err := json.Unmarshal(buf.Bytes(), &hosts); err != nil {
		t.Fatalf("failed to parse JSON output: %v\nOutput:\n%s", err, buf.String())
	}

	if len(hosts) != 4 {
		t.Fatalf("expected 4 hosts, got %d: %+v", len(hosts), hosts)
	}

	byAlias := make(map[string]hostJSON)
	for _, h := range hosts {
		byAlias[h.Alias] = h
	}

	// 1. keyhost
	kh, ok := byAlias["keyhost"]
	if !ok || kh.HostName != "key.lan" || kh.User != "deploy" || kh.Port != 22 ||
		kh.IdentityFile != "~/.ssh/id_ed25519" || kh.Auth != "key" || kh.ConfigFile != filepath.Join(sshDir, "config") {
		t.Errorf("keyhost JSON = %+v", kh)
	}

	// 2. pwhost
	ph, ok := byAlias["pwhost"]
	if !ok || ph.HostName != "pw.lan" || ph.User != "admin" || ph.Port != 2222 ||
		ph.Auth != "password" || ph.ConfigFile != filepath.Join(sshDir, "config") {
		t.Errorf("pwhost JSON = %+v", ph)
	}

	// 3. defaulthost
	dh, ok := byAlias["defaulthost"]
	if !ok || dh.HostName != "def.lan" || dh.Auth != "default" || dh.ConfigFile != filepath.Join(sshDir, "config") {
		t.Errorf("defaulthost JSON = %+v", dh)
	}

	// 4. inchost from included file
	ih, ok := byAlias["inchost"]
	if !ok || ih.HostName != "inc.lan" || ih.User != "worker" || ih.Port != 2200 ||
		ih.ConfigFile != extraPath {
		t.Errorf("inchost JSON = %+v", ih)
	}
}

func TestLsJSONEmpty(t *testing.T) {
	tmpDir := t.TempDir()
	var buf bytes.Buffer
	code := cmdLs([]string{"--json"}, &buf, tmpDir)
	if code != 0 {
		t.Fatalf("cmdLs --json exited with %d, want 0", code)
	}
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Errorf("expected empty array '[]', got %q", buf.String())
	}
}

func TestLsUsage(t *testing.T) {
	tmpDir := t.TempDir()
	if code := run([]string{"ls", "--bogus"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for ls --bogus, got %d", code)
	}
	if code := run([]string{"ls", "extra"}, tmpDir); code != 2 {
		t.Errorf("expected exit code 2 for ls extra, got %d", code)
	}
}

func TestAddCLIWithMultipleAliases(t *testing.T) {
	tmpDir := t.TempDir()
	sshDir := filepath.Join(tmpDir, ".ssh")
	if err := os.MkdirAll(sshDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACCESSIBLE", "1")

	// Answers in ACCESSIBLE mode:
	// HostName: keep default (192.168.1.50)
	// Aliases: keep default (srv1 srv2 192.168.1.50)
	// User: ubuntu
	// Port: 22
	// ProxyJump: (blank)
	// Auth: 2 (Password only)
	// Save: y
	in := strings.Join([]string{"", "", "ubuntu", "22", "", "2", "y"}, "\n") + "\n"
	wizard.SetIO(strings.NewReader(in), io.Discard)
	defer wizard.ResetIO()

	// Run `sshx add 192.168.1.50 srv1 srv2`
	code := run([]string{"add", "192.168.1.50", "srv1", "srv2"}, tmpDir)
	if code != 0 {
		t.Fatalf("run add exited with %d, want 0", code)
	}

	hosts, err := sshconfig.LoadAllHosts(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 {
		t.Fatalf("expected 1 host, got %d", len(hosts))
	}
	h := hosts[0]
	for _, expected := range []string{"srv1", "srv2", "192.168.1.50"} {
		if !slices.Contains(h.AllAliases, expected) {
			t.Errorf("expected %q in AllAliases %v", expected, h.AllAliases)
		}
	}
}

func TestCompletionKnowsEverySubcommand(t *testing.T) {
	names := completion.Commands()
	for _, n := range names {
		if !subcommands[n] {
			t.Errorf("completion offers %q, which isn't in subcommands", n)
		}
	}
	for n := range subcommands {
		if !slices.Contains(names, n) {
			t.Errorf("subcommand %q isn't offered by completion", n)
		}
	}
}

func TestCompletionUsage(t *testing.T) {
	if code := run([]string{"completion"}, t.TempDir()); code != 2 {
		t.Errorf("completion without a shell: exit %d, want 2", code)
	}
	if code := run([]string{"completion", "tcsh"}, t.TempDir()); code != 2 {
		t.Errorf("completion for an unknown shell: exit %d, want 2", code)
	}
}

func makeFakeGhostty(t *testing.T) (binDir, binPath string) {
	t.Helper()
	binDir = t.TempDir()
	name := "ghostty"
	if runtime.GOOS == "windows" {
		name = "ghostty.exe"
	}
	binPath = filepath.Join(binDir, name)
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	return binDir, binPath
}

func TestBuildSSHCommand(t *testing.T) {
	binDir, binPath := makeFakeGhostty(t)

	mapEnv := func(m map[string]string) (func(string) string, func() []string) {
		getenv := func(k string) string { return m[k] }
		environ := func() []string {
			out := make([]string, 0, len(m))
			for k, v := range m {
				out = append(out, k+"="+v)
			}
			return out
		}
		return getenv, environ
	}

	t.Run("plain ssh outside Ghostty", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{"TERM": "xterm-256color"})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost", "ls", "-la")
		wantArgs := []string{"ssh", "myhost", "ls", "-la"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
		if cmd.Env != nil {
			t.Errorf("Env = %v, want nil", cmd.Env)
		}
	})

	t.Run("plain ssh when Ghostty ssh features are disabled", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{
			"TERM":                   "xterm-ghostty",
			"GHOSTTY_BIN_DIR":        binDir,
			"GHOSTTY_SHELL_FEATURES": "cursor,sudo,title,no-ssh-env,no-ssh-terminfo",
		})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost")
		wantArgs := []string{"ssh", "myhost"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
		if cmd.Env != nil {
			t.Errorf("Env = %v, want nil", cmd.Env)
		}
	})

	t.Run("Ghostty +ssh with both ssh-env and ssh-terminfo", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{
			"TERM":                   "xterm-ghostty",
			"GHOSTTY_BIN_DIR":        binDir,
			"GHOSTTY_SHELL_FEATURES": "cursor,sudo,title,ssh-env,ssh-terminfo",
		})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost", "uptime")
		wantArgs := []string{binPath, "+ssh", "--", "myhost", "uptime"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
	})

	t.Run("Ghostty +ssh with only ssh-env", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{
			"TERM":                   "xterm-ghostty",
			"GHOSTTY_BIN_DIR":        binDir,
			"GHOSTTY_SHELL_FEATURES": "cursor,ssh-env",
		})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost")
		wantArgs := []string{binPath, "+ssh", "--terminfo=false", "--", "myhost"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
	})

	t.Run("Ghostty +ssh with only ssh-terminfo", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{
			"TERM":                   "xterm-ghostty",
			"GHOSTTY_BIN_DIR":        binDir,
			"GHOSTTY_SHELL_FEATURES": "ssh-terminfo",
		})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost")
		wantArgs := []string{binPath, "+ssh", "--forward-env=false", "--", "myhost"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
	})

	t.Run("fallback to TERM=xterm-256color when Ghostty lacks +ssh", func(t *testing.T) {
		getenv, environ := mapEnv(map[string]string{
			"TERM":                   "xterm-ghostty",
			"GHOSTTY_BIN_DIR":        binDir,
			"GHOSTTY_SHELL_FEATURES": "cursor,ssh-env,ssh-terminfo",
		})
		cmd := buildSSHCommand(getenv, environ, func(string) bool { return false }, "myhost")
		wantArgs := []string{"ssh", "myhost"}
		if !slices.Equal(cmd.Args, wantArgs) {
			t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
		}
		if !slices.Contains(cmd.Env, "TERM=xterm-256color") {
			t.Errorf("Env = %v, want TERM=xterm-256color", cmd.Env)
		}
		if slices.Contains(cmd.Env, "TERM=xterm-ghostty") {
			t.Errorf("Env = %v, still contains TERM=xterm-ghostty", cmd.Env)
		}
	})

	for _, mux := range []struct {
		name string
		env  map[string]string
	}{
		{"tmux", map[string]string{"TMUX": "/tmp/tmux-1000/default,123,0", "TERM": "tmux-256color"}},
		{"screen", map[string]string{"STY": "1234.pts-0.host", "TERM": "screen-256color"}},
		{"zellij", map[string]string{"ZELLIJ": "0", "TERM": "xterm-256color"}},
		{"dumb", map[string]string{"TERM": "dumb"}},
	} {
		t.Run("skips Ghostty wrapper under "+mux.name, func(t *testing.T) {
			env := map[string]string{
				"GHOSTTY_BIN_DIR":        binDir,
				"GHOSTTY_SHELL_FEATURES": "ssh-env,ssh-terminfo",
			}
			for k, v := range mux.env {
				env[k] = v
			}
			getenv, environ := mapEnv(env)
			cmd := buildSSHCommand(getenv, environ, func(string) bool { return true }, "myhost")
			wantArgs := []string{"ssh", "myhost"}
			if !slices.Equal(cmd.Args, wantArgs) {
				t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
			}
			if cmd.Env != nil {
				t.Errorf("Env = %v, want nil", cmd.Env)
			}
		})
	}
}

func TestGhosttySupportsSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test is Unix-only")
	}
	dir := t.TempDir()
	okBin := filepath.Join(dir, "ghostty-ok")
	if err := os.WriteFile(okBin, []byte("#!/bin/sh\n[ \"$1\" = \"+ssh\" ] && [ \"$2\" = \"--help\" ]\n"), 0755); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	oldBin := filepath.Join(dir, "ghostty-old")
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}

	if !ghosttySupportsSSH(okBin) {
		t.Error("expected ghosttySupportsSSH to return true for binary accepting +ssh --help")
	}
	if ghosttySupportsSSH(oldBin) {
		t.Error("expected ghosttySupportsSSH to return false for binary rejecting +ssh --help")
	}
}

func TestWithEnvVar(t *testing.T) {
	orig := []string{"PATH=/usr/bin", "TERM=xterm-ghostty", "HOME=/tmp", "TERM=duplicate"}
	got := withEnvVar(orig, "TERM", "xterm-256color")
	want := []string{"PATH=/usr/bin", "TERM=xterm-256color", "HOME=/tmp"}
	if !slices.Equal(got, want) {
		t.Errorf("withEnvVar replace = %v, want %v", got, want)
	}
	if orig[1] != "TERM=xterm-ghostty" {
		t.Errorf("withEnvVar mutated input slice: %v", orig)
	}

	appended := withEnvVar([]string{"PATH=/usr/bin"}, "TERM", "xterm-256color")
	wantAppended := []string{"PATH=/usr/bin", "TERM=xterm-256color"}
	if !slices.Equal(appended, wantAppended) {
		t.Errorf("withEnvVar append = %v, want %v", appended, wantAppended)
	}
}
