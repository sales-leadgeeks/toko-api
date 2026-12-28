package deploy_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// host is a stand-in for the production host. Its "binaries" are text files
// naming a version and how that version behaves; its systemctl notes which
// version was started. Health and is-active are answered from the version that
// runs, not from the file in bin/, so a missing restart is noticed.
type host struct {
	t      *testing.T
	dir    string
	health *httptest.Server
	env    []string
}

// Behaviours of a stub release.
const (
	works        = "works"
	apiNotReady  = "api-not-ready"
	workerDies   = "worker-dies"
	workerLoops  = "worker-loops"
	apiWontStart = "api-wont-start"
	migrateFails = "migrate-fails"
)

const stubSystemctl = `#!/usr/bin/env bash
# usage: systemctl restart|is-active [--quiet] SERVICE | show -p NRestarts --value SERVICE...
echo "systemctl $*" >> state/calls
case "$1" in
  restart)
    name=${2#toko-}
    if [ "$name" = worker ] && [ -f state/limited ]; then rm state/limited; echo "start request repeated too quickly" >&2; exit 1; fi
    cp "bin/$name" "state/$2"
    if [ "$name" = api ] && grep -q api-wont-start "bin/$name"; then exit 1; fi ;;
  is-active)
    if [ "${!#}" = toko-worker ] && grep -q worker-dies state/toko-worker; then touch state/limited; exit 3; fi ;;
  show)
    if grep -q worker-loops state/toko-worker; then echo x >> state/restarts; fi
    echo 0; wc -l < state/restarts ;;
esac
`

func newHost(t *testing.T) *host {
	t.Helper()
	h := &host{t: t, dir: t.TempDir()}
	for _, dir := range []string{"bin", "state"} {
		require.NoError(t, os.Mkdir(filepath.Join(h.dir, dir), 0o755))
	}
	h.write("state/restarts", "")
	h.write("systemctl", stubSystemctl)
	require.NoError(t, os.Chmod(filepath.Join(h.dir, "systemctl"), 0o755))
	h.health = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health/ready" || strings.Contains(h.read("state/toko-api"), apiNotReady) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		redis := "ok"
		if h.read("state/redis-away") != "" {
			redis = "unavailable"
		}
		_, _ = fmt.Fprintf(w, `{"redis":%q,"db":"secret-body"}`, redis)
	}))
	t.Cleanup(h.health.Close)
	h.write(".env", "DATABASE_URL=postgres://user:secret-password@db/toko\nSUPPORT=1\nexport PORT=\"8081\"\nPORT = '"+h.port()+"' # the API\n")
	return h
}

func (h *host) port() string { return h.health.URL[strings.LastIndex(h.health.URL, ":")+1:] }

func (h *host) write(name, content string) {
	h.t.Helper()
	require.NoError(h.t, os.WriteFile(filepath.Join(h.dir, name), []byte(content), 0o644))
}

func (h *host) read(name string) string {
	raw, err := os.ReadFile(filepath.Join(h.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	require.NoError(h.t, err)
	return string(raw)
}

// upload puts a release next to the running one, as the workflow does.
func (h *host) upload(version, behaviour string) {
	for _, name := range []string{"api", "worker"} {
		h.write("bin/"+name+".new", fmt.Sprintf("%s %s %s\n", name, version, behaviour))
	}
	exit := 0
	if behaviour == migrateFails {
		exit = 1
	}
	h.write("bin/migrate.new", fmt.Sprintf("#!/bin/sh\n# %s\necho \"migrate $1 %s\" >> state/calls\necho 'migrations applied: %s secret-password'\nexit %d\n", version, version, version, exit))
}

// release runs the script the way the workflow does: piped into bash.
func (h *host) release(env ...string) (int, string) {
	h.t.Helper()
	script, err := os.Open("release.sh")
	require.NoError(h.t, err)
	defer func() { _ = script.Close() }()
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = script
	cmd.Dir = h.t.TempDir()
	cmd.Env = append(append(os.Environ(),
		"APP_DIR="+h.dir, "SYSTEMCTL=./systemctl", "SYSTEMCTL_SHOW=./systemctl",
		"HEALTH_TIMEOUT=1", "STABLE_SECONDS=1", "POLL_INTERVAL=0.1", "RESTART_RETRY_SECONDS=0.1"), append(h.env, env...)...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		h.t.Fatal(err)
	}
	h.t.Logf("release output:\n%s", out)
	require.NotContains(h.t, string(out), "secret-body", "response bodies stay on the host")
	return cmd.ProcessState.ExitCode(), string(out)
}

// running returns the versions of the two running services.
func (h *host) running() string {
	return strings.Fields(h.read("state/toko-api"))[1] + " " + strings.Fields(h.read("state/toko-worker"))[1]
}

func (h *host) installed(suffix string) string {
	var out []string
	for _, name := range []string{"api", "worker"} {
		if f := strings.Fields(h.read("bin/" + name + suffix)); len(f) > 1 {
			out = append(out, f[1])
		}
	}
	if lines := strings.Split(h.read("bin/migrate"+suffix), "\n"); len(lines) > 1 {
		out = append(out, strings.TrimPrefix(lines[1], "# "))
	}
	return strings.Join(out, " ")
}

// withV1 is a host where release v1 runs.
func withV1(t *testing.T) *host {
	t.Helper()
	h := newHost(t)
	h.upload("v1", works)
	code, out := h.release()
	require.Zero(t, code, out)
	require.Equal(t, "v1 v1", h.running())
	h.write("state/calls", "")
	return h
}

func TestReleaseSucceeds(t *testing.T) {
	t.Parallel()
	h := withV1(t)
	h.upload("v2", works)
	code, out := h.release()
	require.Zero(t, code)
	require.Contains(t, out, "Released")
	require.Equal(t, "v2 v2", h.running())
	require.Equal(t, "v2 v2 v2", h.installed(""))
	require.Equal(t, "v1 v1 v1", h.installed(".prev"))
	require.Empty(t, h.installed(".new"))
	calls := h.read("state/calls")
	require.Less(t, strings.Index(calls, "migrate up v2"), strings.Index(calls, "restart toko-api"), "the schema is ready before the new binaries start")
	require.Equal(t, 1, strings.Count(calls, "restart toko-api"))
}

// The script was stopped after the new programs were in place and before both services were
// started again.
func TestReleaseAfterAnInterruptedOne(t *testing.T) {
	for behaviour, want := range map[string]string{works: "v2 v2", apiNotReady: "v1 v1"} {
		h := withV1(t)
		for _, name := range []string{"api", "worker", "migrate"} {
			h.write("bin/"+name+".prev", h.read("bin/"+name))
		}
		h.upload("v2", behaviour)
		for _, name := range []string{"api", "worker", "migrate"} {
			require.NoError(t, os.Rename(filepath.Join(h.dir, "bin", name+".new"), filepath.Join(h.dir, "bin", name)))
		}
		require.NoError(t, os.Remove(filepath.Join(h.dir, "bin", "released")))
		require.Equal(t, "v1 v1", h.running())

		h.upload("v2", behaviour)
		code, out := h.release()
		require.Equal(t, behaviour == works, code == 0, out)
		require.Equal(t, want, h.running())
	}
}

// The host lost its power while programs were moved that nobody has seen working. The next
// release is broken, too: the one that worked must still be there.
func TestABrokenReleaseAfterAnInterruptedOne(t *testing.T) {
	for _, moved := range [][]string{{"api"}, {"api", "worker", "migrate"}} {
		h := withV1(t)
		h.upload("v2", works)
		// The first command after the moves fails, so the script ends there.
		h.write("systemctl.off", h.read("systemctl"))
		h.write("systemctl", "#!/bin/sh\nkill -9 $PPID\n")
		require.NoError(t, os.Chmod(filepath.Join(h.dir, "systemctl"), 0o755))
		code, out := h.release()
		require.NotZero(t, code, out)
		require.Equal(t, "v2 v2 v2", h.installed(""))
		for _, name := range []string{"api", "worker", "migrate"} {
			if !slices.Contains(moved, name) {
				h.write("bin/"+name, h.read("bin/"+name+".prev"))
			}
		}
		h.write("systemctl", h.read("systemctl.off"))

		h.upload("v3", apiNotReady)
		code, out = h.release()
		require.Equal(t, 1, code, out)
		require.Equal(t, "v1 v1", h.running())
		require.Equal(t, "v1 v1 v1", h.installed(""))
		require.Equal(t, "v1 v1 v1", h.installed(".prev"))

		h.upload("v4", works)
		code, out = h.release()
		require.Zero(t, code, out)
		h.upload("v5", works)
		code, out = h.release()
		require.Zero(t, code, out)
		require.Equal(t, "v4 v4 v4", h.installed(".prev"), "as usual again")
	}
}

// Each run has a directory for its programs. The next push can upload while the script of a
// cancelled run still works.
func TestEachRunHasItsOwnUpload(t *testing.T) {
	h := withV1(t)
	put := func(run, version string) {
		h.upload(version, works)
		dir := filepath.Join(h.dir, "bin", "upload."+run)
		require.NoError(t, os.Mkdir(dir, 0o755))
		for _, name := range []string{"api", "worker", "migrate"} {
			require.NoError(t, os.Rename(filepath.Join(h.dir, "bin", name+".new"), filepath.Join(dir, name)))
		}
	}
	put("8.1", "v3")
	put("7.1", "v2")
	require.NoError(t, os.Remove(filepath.Join(h.dir, "bin", "upload.8.1", "migrate"))) // not there yet
	code, out := h.release("UPLOAD=upload.7.1")
	require.Zero(t, code, out)
	require.Equal(t, "v2 v2 v2", h.installed(""))
	require.NoDirExists(t, filepath.Join(h.dir, "bin", "upload.7.1"))

	code, out = h.release("UPLOAD=upload.8.1")
	require.Equal(t, 1, code, out)
	require.Contains(t, out, "bin/upload.8.1/migrate was not uploaded")
	require.Equal(t, "v2 v2", h.running())
	code, _ = h.release("UPLOAD=../../etc")
	require.Equal(t, 1, code)
}

// The steps of the workflow that reach the host, with ssh and scp that work on this machine.
func TestTheWorkflowReleases(t *testing.T) {
	raw, err := os.ReadFile("../.github/workflows/deploy.yml")
	require.NoError(t, err)
	var workflow struct {
		Jobs map[string]struct {
			Env   map[string]string
			Steps []struct{ Name, Run string }
		}
	}
	require.NoError(t, yaml.Unmarshal(raw, &workflow))
	h := withV1(t)
	h.upload("v2", works)
	tools, checkout := t.TempDir(), t.TempDir()
	stub := func(name, script string) {
		require.NoError(t, os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/bash\n"+script), 0o755))
	}
	// Without the options and the host, the last argument is the command or the target.
	stub("ssh", `exec bash -c "${@: -1}"`)
	stub("scp", `files=(); while [ $# -gt 1 ]; do case $1 in -i|-P) shift 2 ;; *) files+=("$1"); shift ;; esac; done; exec cp "${files[@]}" "${1#*:}"`)
	require.NoError(t, os.MkdirAll(filepath.Join(checkout, "dist"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(checkout, "deploy"), 0o755))
	for _, name := range []string{"api", "worker", "migrate"} {
		require.NoError(t, os.Rename(filepath.Join(h.dir, "bin", name+".new"), filepath.Join(checkout, "dist", name)))
	}
	script, err := os.ReadFile("release.sh")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(checkout, "deploy", "release.sh"), script, 0o644))

	ran := 0
	for _, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Name != "Upload release binaries" && step.Name != "Release" {
				continue
			}
			ran++
			require.Equal(t, "upload.${{ github.run_id }}.${{ github.run_attempt }}", job.Env["UPLOAD"])
			cmd := exec.Command("bash", "-c", strings.ReplaceAll(step.Run, "/opt/toko-api", h.dir))
			cmd.Dir = checkout
			cmd.Env = append(append(os.Environ(), h.env...), "PATH="+tools+":"+os.Getenv("PATH"), "UPLOAD=upload.77.1", "HEALTH_PORT=",
				"DEPLOY_USER=deploy", "DEPLOY_HOST=host", "DEPLOY_PORT=22", "APP_DIR="+h.dir, "SYSTEMCTL=./systemctl", "SYSTEMCTL_SHOW=./systemctl",
				"HEALTH_TIMEOUT=1", "STABLE_SECONDS=1", "POLL_INTERVAL=0.1")
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s: %s", step.Name, out)
		}
	}
	require.Equal(t, 2, ran)
	require.Equal(t, "v2 v2", h.running())
	require.Equal(t, "v1 v1 v1", h.installed(".prev"))
}

func TestOneReleaseAtATime(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock is not installed")
	}
	h := withV1(t)
	other := exec.Command("flock", filepath.Join(h.dir, "bin", "release.lock"), "sleep", "30")
	require.NoError(t, other.Start())
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	require.Eventually(t, func() bool {
		return exec.Command("flock", "-n", filepath.Join(h.dir, "bin", "release.lock"), "true").Run() != nil
	}, 5*time.Second, 10*time.Millisecond)
	h.upload("v2", works)
	code, out := h.release("LOCK_SECONDS=1")
	require.Equal(t, 1, code, out)
	require.Contains(t, out, "another release is still running")
	require.Equal(t, "v1 v1 v1", h.installed(""))
}

// A push that changes documents only must not replace the release to go back to.
func TestReleaseOfTheSamePrograms(t *testing.T) {
	h := withV1(t)
	h.upload("v2", works)
	code, out := h.release()
	require.Zero(t, code, out)
	h.write("state/calls", "")

	h.upload("v2", works)
	code, out = h.release()
	require.Zero(t, code, out)
	require.Contains(t, out, "Released")
	require.Equal(t, "v2 v2", h.running())
	require.Equal(t, "v2 v2 v2", h.installed(""))
	require.Equal(t, "v1 v1 v1", h.installed(".prev"))
	require.Empty(t, h.installed(".new"))
	require.NotContains(t, h.read("state/calls"), "restart")

	// One that stopped working is started again.
	h.write("state/toko-api", "api v2 "+apiNotReady)
	h.upload("v2", works)
	code, out = h.release()
	require.Zero(t, code, out)
	require.Contains(t, h.read("state/calls"), "restart toko-api")
	require.Equal(t, "v1 v1 v1", h.installed(".prev"))

	// While something outside is broken, an older release does not help.
	h.health.Close()
	h.upload("v2", works)
	code, out = h.release()
	require.Equal(t, 2, code, out)
	require.Equal(t, "v2 v2 v2", h.installed(""))
	require.Equal(t, "v2 v2", h.running())
}

func TestReleaseRollsBack(t *testing.T) {
	t.Parallel()
	for behaviour, reason := range map[string]string{
		apiNotReady:  "was not ready within 1s",
		workerDies:   "toko-worker does not stay active",
		workerLoops:  "crashed and was restarted",
		apiWontStart: "Restarting toko-api failed",
	} {
		t.Run(behaviour, func(t *testing.T) {
			t.Parallel()
			h := withV1(t)
			h.upload("v2", behaviour)
			code, out := h.release()
			require.Equal(t, 1, code)
			require.Contains(t, out, reason)
			require.Contains(t, out, "The previous release runs again. Migrations stay applied")
			require.Equal(t, "v1 v1", h.running())
			require.Equal(t, "v1 v1 v1", h.installed(""))
			require.Equal(t, "v2 v2 v2", h.installed(".failed"))
			require.Equal(t, 1, strings.Count(h.read("state/calls"), "migrate"), "the schema is not touched again")

			// The next release starts from the version that works.
			h.upload("v3", works)
			code, _ = h.release()
			require.Zero(t, code)
			require.Equal(t, "v3 v3", h.running())
			require.Equal(t, "v1 v1 v1", h.installed(".prev"))
			require.Empty(t, h.installed(".failed"))

			// And can itself be rolled back to v3.
			h.upload("v4", behaviour)
			code, _ = h.release()
			require.Equal(t, 1, code)
			require.Equal(t, "v3 v3", h.running())
		})
	}
}

func TestReleaseWithAFailedMigrationChangesNothing(t *testing.T) {
	t.Parallel()
	h := withV1(t)
	h.upload("v2", migrateFails)
	code, out := h.release()
	require.Equal(t, 1, code)
	require.Contains(t, out, "the migration failed; the running release was not touched")
	require.NotContains(t, out, "secret-password", "the reason stays on the host")
	require.Contains(t, h.read("bin/migrate.log"), "secret-password")
	require.Equal(t, "v1 v1", h.running())
	require.Equal(t, "v1 v1 v1", h.installed(""))
	require.NotContains(t, h.read("state/calls"), "restart")

	h.upload("v3", works)
	code, _ = h.release()
	require.Zero(t, code)
	require.Equal(t, "v3 v3", h.running())
}

// The shop goes on without Redis, but a release started then would close it.
func TestNoReleaseWhileRedisIsAway(t *testing.T) {
	t.Parallel()
	h := withV1(t)
	h.write("state/redis-away", "yes")
	h.upload("v2", works)
	code, out := h.release()
	require.Equal(t, 1, code)
	require.Contains(t, out, "Redis does not answer")
	require.Equal(t, "v1 v1", h.running())
	require.Equal(t, "v1 v1 v1", h.installed(""))

	h.write("state/redis-away", "")
	h.upload("v2", works)
	code, _ = h.release()
	require.Zero(t, code)
	require.Equal(t, "v2 v2", h.running())
}

func TestReleaseReportsWhenNothingWorks(t *testing.T) {
	t.Parallel()
	t.Run("the previous release is not healthy either", func(t *testing.T) {
		h := withV1(t)
		h.upload("v2", apiNotReady)
		require.NoError(t, os.WriteFile(filepath.Join(h.dir, "bin/api"), []byte("api v1 "+apiNotReady), 0o644))
		code, out := h.release()
		require.Equal(t, 2, code)
		require.Contains(t, out, "Act now")
	})
	t.Run("first release", func(t *testing.T) {
		h := newHost(t)
		h.upload("v1", apiNotReady)
		code, out := h.release()
		require.Equal(t, 2, code)
		require.Contains(t, out, "There is no previous api binary")
	})
}

func TestReleaseChecksBeforeItStarts(t *testing.T) {
	t.Parallel()
	h := withV1(t)
	code, out := h.release()
	require.Equal(t, 1, code)
	require.Contains(t, out, "bin/api.new was not uploaded")
	h.upload("v2", works)
	code, out = h.release("HEALTH_PORT=80a")
	require.Equal(t, 1, code)
	require.Contains(t, out, "set HEALTH_PORT")
	require.Empty(t, h.read("state/calls"))
	require.Equal(t, "v1 v1", h.running())
}

func TestReleasePort(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		dotenv string
		env    []string
	}{
		"override wins":   {"PORT=1\n", []string{"HEALTH_PORT=%s"}},
		"url wins":        {"PORT=1\n", []string{"HEALTH_PORT=2", "HEALTH_URL=http://127.0.0.1:%s/health/ready"}},
		"address in .env": {"PORT=:%s\r\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			h.write(".env", strings.ReplaceAll(tc.dotenv, "%s", h.port()))
			for _, e := range tc.env {
				h.env = append(h.env, strings.ReplaceAll(e, "%s", h.port()))
			}
			h.upload("v1", works)
			code, _ := h.release()
			require.Zero(t, code)
		})
	}
}

// A truncated script must not do anything.
func TestReleaseScriptCutOffByTheConnection(t *testing.T) {
	t.Parallel()
	h := withV1(t)
	h.upload("v2", works)
	script, err := os.ReadFile("release.sh")
	require.NoError(t, err)
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(string(script[:strings.LastIndex(string(script), "\nmain ")]))
	cmd.Env = append(os.Environ(), "APP_DIR="+h.dir, "SYSTEMCTL=./systemctl")
	cmd.WaitDelay = time.Second
	require.NoError(t, cmd.Run())
	require.Empty(t, h.read("state/calls"))
	require.Equal(t, "v1 v1 v1", h.installed(""))
}
