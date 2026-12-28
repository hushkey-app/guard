package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/hushkey-app/guard/internal/remote"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

const testMark = "guard-0123"

// said is one container the way the read command prints it.
func said(id, service, state string, exit, restarts int, log string) string {
	return fmt.Sprintf("\n%s %s {\"name\":\"/pack-%s-1\",\"service\":%q,\"restarts\":%d,\"state\":{\"Status\":%q,\"ExitCode\":%d}}\n%s",
		testMark, id, service, service, restarts, state, exit, log)
}

// docker fills a template from its own types or from raw JSON, depending on the
// version. In raw JSON a container with no health check has no Health at all,
// and asking for a key that is not there is an error rather than a blank.
func TestDescribingAContainerWithNoHealthCheck(t *testing.T) {
	shape, err := template.New("").Option("missingkey=error").Funcs(template.FuncMap{"json": func(v any) (string, error) {
		out, err := json.Marshal(v)
		return string(out), err
	}}).Parse(describe)
	if err != nil {
		t.Fatal(err)
	}
	var line strings.Builder
	if err := shape.Execute(&line, map[string]any{
		"Name": "/pack-app-1", "RestartCount": 2,
		"Config": map[string]any{"Labels": map[string]string{"com.docker.compose.service": "app"}},
		"State":  map[string]any{"Status": "restarting", "ExitCode": 3, "OOMKilled": false, "Error": ""},
	}); err != nil {
		t.Fatal(err)
	}
	got := readContainers("\n"+testMark+" abc "+line.String()+"\nhello\n", testMark)
	if len(got) != 1 || got[0].id != "abc" || got[0].Service != "app" || got[0].Restarts != 2 ||
		got[0].State.Status != "restarting" || got[0].State.ExitCode != 3 {
		t.Fatalf("read %+v from %s", got, line.String())
	}
}

func TestAReadingIsTakenApartByContainer(t *testing.T) {
	got := readContainers(said("a", "app", "restarting", 3, 4, "starting\nno DATABASE_URL\n")+
		said("b", "tunnel", "running", 0, 0, ""), testMark)
	if len(got) != 2 {
		t.Fatalf("two containers, read %d: %+v", len(got), got)
	}
	if got[0].Name != "pack-app-1" || got[0].State.Status != "restarting" || got[0].State.ExitCode != 3 {
		t.Fatalf("read %+v", got[0])
	}
	if got[0].log != "starting\nno DATABASE_URL" || got[1].log != "" {
		t.Fatalf("logs %q and %q", got[0].log, got[1].log)
	}
}

// A container writes whatever it likes, so the only thing that may begin a
// container is the word this deploy made up.
func TestAContainerCannotPretendToBeAnother(t *testing.T) {
	forged := strings.ReplaceAll(said("z", "database", "exited", 1, 0, "gone\n"), testMark, "guard-guessed")
	got := readContainers(said("a", "app", "running", 0, 0, "hello"+forged), testMark)
	if len(got) != 1 {
		t.Fatalf("a log line became a container: %+v", got)
	}
}

func TestALogCutToSizeStartsOnAWholeLine(t *testing.T) {
	log := strings.Repeat("x", 100) + "\n" + strings.Repeat("y", logBytes-101)
	got := readContainers(said("a", "app", "running", 0, 0, log), testMark)
	if strings.Contains(got[0].log, "x") {
		t.Fatal("it starts in the middle of a line")
	}
	// And a reading cut off by the runner loses its last container, not all.
	half := said("a", "app", "running", 0, 0, "ok") + "\n" + testMark + ` b {"na`
	if got := readContainers(half, testMark); len(got) != 1 {
		t.Fatalf("read %+v", got)
	}
}

func TestTroubleIsSaidOnlyWhereThereIsSome(t *testing.T) {
	container := func(status string, exit int) reading {
		var one reading
		one.State.Status, one.State.ExitCode = status, exit
		return one
	}
	killed := container("exited", 137)
	killed.State.OOMKilled = true
	unhealthy := container("running", 0)
	unhealthy.State.Health.Status = "unhealthy"
	unstartable := container("created", 127)
	unstartable.State.Error = `exec: "serve": not found`
	for _, test := range []struct {
		name     string
		one      reading
		restarts int
		exit     int
		want     string
	}{
		{"running", container("running", 0), 0, 0, ""},
		{"finished its one job", container("exited", 0), 0, 0, ""},
		{"stopped", container("exited", 1), 0, 1, "stopped with exit code 1"},
		{"first restart", container("restarting", 3), 1, 3, "restarting after exit code 3"},
		{"crash loop", container("restarting", 3), 4, 3, "restarting after exit code 3, 4 times so far"},
		{"up between crashes", container("running", 0), 4, 3, "restarted 4 times, last after exit code 3"},
		{"killed", killed, 0, 137, "stopped with exit code 137, out of memory"},
		{"unhealthy", unhealthy, 0, 0, "failing its own docker health check"},
		{"no such program", unstartable, 0, 127, `could not be started: exec: "serve": not found`},
	} {
		if got := trouble(test.one, test.restarts, test.exit); got != test.want {
			t.Errorf("%s: said %q, want %q", test.name, got, test.want)
		}
	}
}

// crashingSSH deploys happily and answers every reading with an application that
// has been restarted once more than last time, beside a proxy that has been up
// for a month and was restarted twice long ago.
type crashingSSH struct {
	mu    sync.Mutex
	exit  int
	marks map[string]bool
	reads int
}

func (e *crashingSSH) Run(_ context.Context, _ remote.Login, command string) (remote.Result, error) {
	if !strings.Contains(command, "docker logs") {
		return remote.Result{Output: recreating + "app only\n Container pack-app-1 Started", ExitCode: e.exit}, nil
	}
	mark := command[strings.Index(command, "'guard-")+1:]
	mark = mark[:strings.Index(mark, "'")]
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.marks == nil {
		e.marks = map[string]bool{}
	}
	e.marks[mark] = true
	e.reads++
	return remote.Result{Output: strings.ReplaceAll(
		said("p", "caddy", "running", 0, 2, "serving\n")+
			said("a", "app", "restarting", 1, e.reads-1, fmt.Sprintf("boot %d\nno DATABASE_URL\n", e.reads)), testMark, mark)}, nil
}

func TestAFailedDeploySaysWhichContainerIsInTrouble(t *testing.T) {
	runner, store, _, _ := harness(t, 1)
	runner.pace = time.Millisecond
	runner.deadline = 50 * time.Millisecond
	runner.Probe = &fakeProbe{answers: []bool{false}}
	ssh := &crashingSSH{}
	runner.SSH = ssh

	run, err := runner.Start(Request{GroupID: 1, TemplateID: 1, Tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	failed := settle(t, store, run.ID, model.RunAwaiting).Instances[0]
	if !strings.Contains(failed.Error, "app restarting after exit code 1") {
		t.Fatalf("it says %q", failed.Error)
	}
	// Two restarts last month are not this deploy's news.
	if strings.Contains(failed.Error, "caddy") {
		t.Fatalf("it blames the proxy: %q", failed.Error)
	}
	// A log line can hold a password, and this sentence goes to a webhook.
	if strings.Contains(failed.Error, "DATABASE_URL") {
		t.Fatalf("a log line is in the reason: %q", failed.Error)
	}
	if len(failed.Containers) != 2 || failed.Containers[0].Service != "app" {
		t.Fatalf("the deployed one is not first: %+v", failed.Containers)
	}
	if !strings.Contains(failed.Containers[0].Log, "no DATABASE_URL") {
		t.Fatalf("its log is %q", failed.Containers[0].Log)
	}

	// And it stops asking once the machine has been given up on.
	ssh.mu.Lock()
	before := ssh.reads
	ssh.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	ssh.mu.Lock()
	defer ssh.mu.Unlock()
	if ssh.reads > before+1 {
		t.Fatalf("still reading: %d and then %d", before, ssh.reads)
	}
}

// The gate is the health check. A container that fell over twice and then
// answers is a deploy that worked.
func TestARestartingContainerDoesNotFailADeployThatAnswers(t *testing.T) {
	runner, store, _, _ := harness(t, 1)
	runner.pace = time.Millisecond
	runner.interval = 5 * time.Millisecond
	runner.SSH = &crashingSSH{}

	run, err := runner.Start(Request{GroupID: 1, TemplateID: 1, Tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	done := settle(t, store, run.ID, model.RunHealthy, model.RunFailed, model.RunAwaiting)
	if done.Status != model.RunHealthy {
		t.Fatalf("run is %q: %+v", done.Status, done.Instances)
	}
	if len(done.Instances[0].Containers) == 0 {
		t.Fatal("a healthy deploy kept nothing of what its containers said")
	}
}

// `compose up` can be what fails, waiting for a container that never becomes
// healthy — and then what that container printed is the whole answer.
func TestADeployThatFailsWhileStartingStillReadsTheContainers(t *testing.T) {
	runner, store, _, _ := harness(t, 1)
	runner.SSH = &crashingSSH{exit: 1}
	run, err := runner.Start(Request{GroupID: 1, TemplateID: 1, Tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	failed := settle(t, store, run.ID, model.RunAwaiting).Instances[0]
	if !strings.Contains(failed.Error, "docker exited 1") || !strings.Contains(failed.Error, "app restarting") {
		t.Fatalf("it says %q", failed.Error)
	}
}

// brokenReadings panics on the goroutine that reads the containers, and nowhere
// else.
type brokenReadings struct{ crashingSSH }

func (e *brokenReadings) Run(ctx context.Context, login remote.Login, command string) (remote.Result, error) {
	if strings.Contains(command, "docker logs") {
		panic("a reading nobody expected")
	}
	return e.crashingSSH.Run(ctx, login, command)
}

func TestACrashWhileReadingContainersLeavesTheDeployAlone(t *testing.T) {
	runner, store, _, _ := harness(t, 1)
	runner.SSH = &brokenReadings{}
	run, err := runner.Start(Request{GroupID: 1, TemplateID: 1, Tag: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	settle(t, store, run.ID, model.RunHealthy)
}

func TestTheGateSaysWhatEachCheckAnswered(t *testing.T) {
	runner, _, _, _ := harness(t, 1)
	runner.Probe = &fakeProbe{answers: []bool{false, true, true, true}}
	var heard []string
	if ok, _ := runner.gate(context.Background(), "http://box/health", func(answer string) { heard = append(heard, answer) }); !ok {
		t.Fatal("should have passed")
	}
	want := "not healthy yet, answered 200|1 of 3 checks passed|2 of 3 checks passed"
	if strings.Join(heard, "|") != want {
		t.Fatalf("heard %q", heard)
	}
}

// The command itself, run by a real shell against a docker that is a script: it
// is shell, and reading it is not the same as knowing it works.
func TestTheReadCommandRuns(t *testing.T) {
	bin, project := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$*" in
  "compose version") exit 0 ;;
  "compose ps -a -q") printf 'one\ntwo\nthree\n' ;;
  "container inspect"*one) echo '{"name":"/pack-app-1","service":"app","restarts":2,"state":{"Status":"restarting","ExitCode":3}}' ;;
  "container inspect"*two) echo "no such container"; exit 1 ;;
  "container inspect"*three) echo '{"name":"/pack-db-1","service":"db","restarts":0,"state":{"Status":"running"}}' ;;
  "logs --tail 200 one") echo starting; echo "no DATABASE_URL" >&2 ;;
  "logs --tail 200 three") printf 'ready, no newline' ;;
  *) echo "unexpected: $*" >&2; exit 9 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	command, err := ReadCommand(project, testMark)
	if err != nil {
		t.Fatal(err)
	}
	shell := exec.Command("sh", "-c", command)
	shell.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	output, err := shell.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	// The second went away between being listed and being asked about, which is
	// what a container being replaced does. The others are still read.
	got := readContainers(string(output), testMark)
	if len(got) != 2 || got[0].Service != "app" || got[1].Service != "db" {
		t.Fatalf("read %+v from %s", got, output)
	}
	if got[0].log != "starting\nno DATABASE_URL" || got[1].log != "ready, no newline" {
		t.Fatalf("logs %q and %q", got[0].log, got[1].log)
	}
}

// Nothing read, for a reason, is a failure with the reason in it.
func TestTheReadCommandSaysWhyItReadNothing(t *testing.T) {
	bin, project := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$*" in
  "compose version") exit 0 ;;
  "compose ps -a -q") echo one ;;
  *) echo "template parsing error" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	command, err := ReadCommand(project, testMark)
	if err != nil {
		t.Fatal(err)
	}
	shell := exec.Command("sh", "-c", command)
	shell.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	output, err := shell.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "template parsing error") {
		t.Fatalf("it answered %v: %s", err, output)
	}
}

func TestTheReadCommandRefusesADirectoryGuardWouldNotWriteTo(t *testing.T) {
	if _, err := ReadCommand("/srv/$(reboot)", testMark); err == nil {
		t.Fatal("a path a shell would read was accepted")
	}
}
