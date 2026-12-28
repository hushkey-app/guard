package deploy

// What the containers say, from the moment they are started until the health
// check settles.
//
// `compose up -d` returns as soon as docker has started a process, which is
// exactly when an application that cannot start begins to say why. A deploy
// that showed only docker's own output went quiet there and came back two
// minutes later with "connection refused". So guard goes on reading: every
// container of the project, not only the one it deployed, because the one that
// is broken is as often the tunnel or the database beside it.
//
//   - **It reads, and never decides.** Healthy still means the health check
//     passed and nothing else. A container that has restarted twice and then
//     answers is a deploy that worked.
//   - **It is read again, not followed.** `logs -f` says what was printed and
//     not that the thing printing it has died and been started again, which is
//     the half worth knowing. A reading is both, and carries the last lines
//     whole, so one that is missed costs nothing.
//   - **What is wrong is said once, here** (`trouble`), and the page, the failed
//     row and the alert all repeat it. The alert never carries a log line: a log
//     is where an application prints the password it could not log in with.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hushkey-app/guard/internal/remote"
	"github.com/hushkey-app/guard/internal/telemetry/model"
)

// Holder is the half of the runner that keeps one login open for several
// commands. Optional like Streamer: without it every reading logs in afresh.
type Holder interface {
	Hold(ctx context.Context, login remote.Login) (*remote.Held, error)
}

const (
	// followEvery is the pause between two readings. Docker waits longer each
	// time it restarts a container, so past the first second or two a crash
	// loop cannot slip between them.
	followEvery = 2 * time.Second
	// readTimeout bounds one reading, the login included.
	readTimeout = 15 * time.Second
	// How much of each container is kept, and of how many. Together they stay
	// under what the ssh runner reads back from one command.
	logLines      = 200
	logBytes      = 16 << 10
	maxContainers = 12
)

// describe is one container as one line of JSON. The state is taken whole and
// read here: docker fills a template from its own types or from raw JSON
// depending on the version, and naming `.State.Health` is an error in the
// second for every container that has no health check.
const describe = `{"name":{{json .Name}},"service":{{json (index .Config.Labels "com.docker.compose.service")}},` +
	`"restarts":{{json .RestartCount}},"state":{{json .State}}}`

// ReadCommand describes every container of the project in dir, stopped ones
// included, each followed by the last it printed. It changes nothing.
//
// mark starts the line that begins a container. It is a random word this deploy
// made up, because everything between two of them was written by a program that
// could otherwise print the next one itself.
func ReadCommand(dir, mark string) (string, error) {
	if err := model.ValidateDeployPath(dir); err != nil {
		return "", err
	}
	return "cd " + quote(dir) + " || exit 1; " + whichCompose +
		`n=0; read=0; why=; for id in $($dc ps -a -q); do ` +
		fmt.Sprintf(`n=$((n+1)); [ "$n" -gt %d ] && break; `, maxContainers) +
		`about=$(docker container inspect --format ` + quote(describe) + ` "$id" 2>&1) || { why=$about; continue; }; ` +
		`read=$((read+1)); printf '\n%s %s %s\n' ` + quote(mark) + ` "$id" "$about"; ` +
		fmt.Sprintf(`docker logs --tail %d "$id" 2>&1 | tail -c %d; `, logLines, logBytes) +
		`done; ` +
		// One that went away between being listed and being asked about is a
		// container being replaced. All of them is something to be told.
		`if [ "$read" = 0 ] && [ -n "$why" ]; then echo "$why"; exit 1; fi`, nil
}

// reading is one container as docker described it just now.
type reading struct {
	id       string
	log      string
	Name     string `json:"name"`
	Service  string `json:"service"`
	Restarts int    `json:"restarts"`
	State    struct {
		Status    string
		ExitCode  int
		OOMKilled bool
		Error     string
		Health    struct{ Status string }
	} `json:"state"`
}

// readContainers takes the command's output apart.
func readContainers(output, mark string) []reading {
	var found []reading
	for _, part := range strings.Split("\n"+output, "\n"+mark+" ")[1:] {
		about, log, _ := strings.Cut(part, "\n")
		id, about, _ := strings.Cut(about, " ")
		one := reading{id: id}
		if err := json.Unmarshal([]byte(about), &one); err != nil {
			// The runner stops reading somewhere, and this is where it did.
			continue
		}
		if len(log) >= logBytes {
			// Cut to size on the machine, so it starts in the middle of a line.
			if _, whole, more := strings.Cut(log, "\n"); more {
				log = whole
			}
		}
		one.Name = strings.TrimPrefix(one.Name, "/")
		one.log = strings.ToValidUTF8(strings.TrimRight(log, "\n"), "\uFFFD")
		found = append(found, one)
	}
	return found
}

// trouble is what is wrong with a container, or nothing. restarts is how many
// times it has been restarted while guard watched, and exit is how it last
// ended: a container that is running again has forgotten both.
func trouble(one reading, restarts, exit int) string {
	said := ""
	switch one.State.Status {
	case "restarting":
		said = fmt.Sprintf("restarting after exit code %d", one.State.ExitCode)
		if restarts > 1 {
			said += ", " + times(restarts) + " so far"
		}
	case "exited", "dead":
		// Ending with a zero is what a migration does when it has worked.
		if one.State.ExitCode != 0 || one.State.OOMKilled {
			said = fmt.Sprintf("stopped with exit code %d", one.State.ExitCode)
		}
	case "created":
		if one.State.Error != "" {
			said = "could not be started"
		}
	default:
		if restarts > 0 {
			said = "restarted " + times(restarts)
			if exit != 0 {
				said += fmt.Sprintf(", last after exit code %d", exit)
			}
		} else if one.State.Health.Status == "unhealthy" {
			said = "failing its own docker health check"
		}
	}
	if said != "" && one.State.OOMKilled {
		said += ", out of memory"
	}
	if said != "" && one.State.Error != "" {
		said += ": " + one.State.Error
	}
	return said
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

// troubles is every container something is wrong with, as one line.
func troubles(containers []model.DeployContainer) string {
	var said []string
	for _, one := range containers {
		if one.Trouble != "" {
			said = append(said, one.Service+" "+one.Trouble)
		}
	}
	return strings.Join(said, "; ")
}

// follower reads one machine's containers until it is told to stop.
type follower struct {
	runner  *Runner
	login   remote.Login
	service string
	command string
	mark    string
	onRead  func([]model.DeployContainer)

	mu      sync.Mutex
	begun   bool
	stopped bool
	cancel  context.CancelFunc
	read    bool
	last    []model.DeployContainer
	// By container id: the restarts it had when it was first seen, and the last
	// exit code that was not a zero.
	base map[string]int
	exit map[string]int
}

// follow prepares to read the containers of one deploy. Nothing is asked of the
// machine until begin.
func (r *Runner) follow(login remote.Login, template model.DeployTemplate, onRead func([]model.DeployContainer)) (*follower, error) {
	service, _, err := deployedService(template)
	if err != nil {
		return nil, err
	}
	word := make([]byte, 16)
	if _, err := rand.Read(word); err != nil {
		return nil, err
	}
	mark := "guard-" + hex.EncodeToString(word)
	command, err := ReadCommand(template.Path, mark)
	if err != nil {
		return nil, err
	}
	return &follower{
		runner: r, login: login, service: service, command: command, mark: mark, onRead: onRead,
		base: map[string]int{}, exit: map[string]int{},
	}, nil
}

// begin starts reading, once, however often it is asked to.
func (f *follower) begin(ctx context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.begun || f.stopped {
		return
	}
	f.begun = true
	ctx, f.cancel = context.WithCancel(ctx)
	go f.loop(ctx)
}

// stop ends it. Nothing is reported after this returns, so whoever asked may
// write the row without looking over their shoulder.
func (f *follower) stop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = true
	if f.cancel != nil {
		f.cancel()
	}
}

// settle ends it with one more reading, for a deploy that has just failed: what
// was printed in the last two seconds is the likeliest to say why.
func (f *follower) settle(ctx context.Context) {
	f.mu.Lock()
	begun := f.begun && !f.stopped
	if f.cancel != nil {
		f.cancel()
	}
	f.mu.Unlock()
	if begun && ctx.Err() == nil {
		if output, err := f.ask(ctx, f.afresh); err == nil {
			f.report(output)
		}
	}
	f.stop()
}

func (f *follower) loop(ctx context.Context) {
	var held *remote.Held
	defer func() {
		if held != nil {
			held.Close()
		}
		// Its own goroutine, so its own recover: see execute. Losing the logs of
		// one deploy is not worth losing guard over.
		if problem := recover(); problem != nil {
			f.runner.Log.Error("reading a deploy's containers crashed", slog.Any("panic", problem),
				slog.String("stack", string(debug.Stack())))
		}
	}()
	complained := false
	for {
		var output string
		var err error
		if holder, ok := f.runner.SSH.(Holder); ok {
			if held == nil {
				held, err = f.hold(ctx, holder)
			}
			if err == nil {
				if output, err = f.ask(ctx, held.Run); err != nil {
					held.Close()
					held = nil
				}
			}
		} else {
			output, err = f.ask(ctx, f.afresh)
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			f.report(output)
		} else if !complained {
			complained = true
			f.runner.Log.Warn("could not read what a deploy's containers are saying",
				slog.String("machine", f.login.Address), slog.Any("err", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(f.runner.pace):
		}
	}
}

func (f *follower) hold(ctx context.Context, holder Holder) (*remote.Held, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return holder.Hold(ctx, f.login)
}

// afresh is one command on a login of its own.
func (f *follower) afresh(ctx context.Context, command string) (remote.Result, error) {
	return f.runner.SSH.Run(ctx, f.login, command)
}

func (f *follower) ask(ctx context.Context, run func(context.Context, string) (remote.Result, error)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	result, err := run(ctx, f.command)
	if err != nil {
		return "", err
	}
	if result.ExitCode != 0 && !strings.Contains(result.Output, f.mark) {
		return "", fmt.Errorf("the machine answered %d: %s", result.ExitCode, lastLine(result.Output))
	}
	return result.Output, nil
}

// report judges one reading and hands it on when it says something new.
func (f *follower) report(output string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopped {
		return
	}
	readings := readContainers(output, f.mark)
	containers := make([]model.DeployContainer, 0, len(readings))
	for _, one := range readings {
		if _, known := f.base[one.id]; !known || one.Restarts < f.base[one.id] {
			f.base[one.id] = 0
			if !f.read {
				// It was here before guard looked, and so were its restarts.
				f.base[one.id] = one.Restarts
			}
		}
		if one.State.ExitCode != 0 {
			f.exit[one.id] = one.State.ExitCode
		}
		name := one.Service
		if name == "" {
			name = one.Name
		}
		containers = append(containers, model.DeployContainer{
			Name: one.Name, Service: name, State: one.State.Status, Log: one.log,
			Trouble: trouble(one, one.Restarts-f.base[one.id], f.exit[one.id]),
		})
	}
	f.read = true
	// The one that was deployed, then the rest by name, so a tab does not move
	// under somebody about to press it.
	sort.SliceStable(containers, func(i, j int) bool {
		a, b := containers[i], containers[j]
		if (a.Service == f.service) != (b.Service == f.service) {
			return a.Service == f.service
		}
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		return a.Name < b.Name
	})
	if reflect.DeepEqual(containers, f.last) {
		return
	}
	f.last = containers
	f.onRead(containers)
}
