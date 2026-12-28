// Package remote runs one command on one machine over SSH.
//
// It is the second thing guard does that reaches outwards, and much the
// sharper of the two: the prober fetches a URL, this opens a shell. So the
// package is deliberately small and has no idea what it is running — no
// allow-list of safe commands, no parsing, no shell built in. A command is a
// string somebody stored against a machine, and the only questions asked here
// are the ones a person cannot answer from the dashboard: did it connect, was
// it the same machine as last time, what came back, and did it end well.
//
// Separate from internal/telemetry for the same reason internal/cluster is:
// dialing somebody's server is not a storage package's job, and a runner that
// needed a database would be untestable against a fake server.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Login is everything needed to open one session. Fingerprint is the host key
// guard pinned the first time; empty means it has never connected.
type Login struct {
	User        string
	Address     string
	Password    string
	Fingerprint string
}

// Result is what came back. It is not an error type: a command that exited 1 is
// a result — usually the interesting one — and a caller that had to tell "the
// command failed" from "the connection failed" by reading an error string would
// get it wrong.
type Result struct {
	Output     string
	ExitCode   int
	DurationMS float64
	Truncated  bool
	// Fingerprint is the host key seen on this connection. The caller pins it
	// the first time; every later run is refused unless it matches.
	Fingerprint string
}

type Runner struct {
	// Timeout bounds the whole thing: connect, authenticate, run, read. A
	// command that hangs must not hold a request open forever, and `apt-get
	// upgrade` on a slow box is a legitimate two minutes.
	Timeout time.Duration
	// TerminalTimeout bounds an interactive PTY. Unlike a pressed command it
	// stays open while somebody edits or inspects several things, but it must
	// still end if a forgotten browser tab survives indefinitely.
	TerminalTimeout time.Duration
	// DialTimeout is separate and short. A machine that is not answering at all
	// should say so in seconds, not at the end of the command budget.
	DialTimeout time.Duration
	// MaxOutput caps what is read back. The output goes into a JSON response
	// and then into a browser; a command that prints a gigabyte should truncate
	// rather than take the process down with it.
	MaxOutput int
	Log       *slog.Logger
}

const (
	DefaultTimeout         = 2 * time.Minute
	DefaultTerminalTimeout = 30 * time.Minute
	DefaultDialTimeout     = 10 * time.Second
	DefaultMaxOutput       = 256 << 10
)

// ErrHostKeyChanged is the one failure worth its own type. Everything else is
// "it did not work"; this one means the machine answering is not the machine
// that answered last time, which is either a rebuild or an interception and is
// never something to shrug at.
var ErrHostKeyChanged = errors.New("the host key changed")

func (r *Runner) prepare() {
	if r.Timeout <= 0 {
		r.Timeout = DefaultTimeout
	}
	if r.DialTimeout <= 0 {
		r.DialTimeout = DefaultDialTimeout
	}
	if r.TerminalTimeout <= 0 {
		r.TerminalTimeout = DefaultTerminalTimeout
	}
	if r.MaxOutput <= 0 {
		r.MaxOutput = DefaultMaxOutput
	}
	if r.Log == nil {
		r.Log = slog.Default()
	}
}

// ProbeCommand is what a connection test runs: enough to prove a shell answered
// and to say which machine it was, and nothing that changes anything.
const ProbeCommand = "uname -sr; uptime"

// Probe opens a session and asks the machine to identify itself. It is the
// answer to "can guard get in", asked before anybody wires up a command that
// reboots something.
func (r *Runner) Probe(ctx context.Context, login Login) (Result, error) {
	return r.Run(ctx, login, ProbeCommand)
}

// Run executes one command and returns what it printed.
//
// Combined stdout and stderr, in the order the machine produced them: a command
// that failed explains itself on one of the two, and which one it chose is not
// a thing the reader should have to think about at 3am.
func (r *Runner) Run(ctx context.Context, login Login, command string) (Result, error) {
	return r.stream(ctx, login, command, nil)
}

// Stream is Run with a running commentary: onChunk is called with each piece of
// output as it arrives, and the whole of it still comes back in Result.
//
// It exists because the two long things guard does over SSH — pulling an image
// and installing docker — say nothing for a minute and then say a lot. A caller
// that only gets the end of that is showing somebody a spinner and hoping. The
// callback runs on the reading goroutine, so it should be cheap; the deploy
// runner throttles its writes rather than touching the database per line.
func (r *Runner) Stream(ctx context.Context, login Login, command string, onChunk func(string)) (Result, error) {
	return r.stream(ctx, login, command, onChunk)
}

func (r *Runner) stream(ctx context.Context, login Login, command string, onChunk func(string)) (Result, error) {
	r.prepare()
	if strings.TrimSpace(command) == "" {
		return Result{}, errors.New("there is no command to run")
	}
	if login.User == "" || login.Address == "" {
		return Result{}, errors.New("this machine has no ssh address")
	}
	if login.Password == "" {
		return Result{}, errors.New("this machine has no stored password")
	}

	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()

	started := time.Now()
	result := Result{}

	client, conn, err := r.connect(ctx, login, &result)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	defer client.Close()
	return r.session(ctx, client, conn, command, onChunk, result, started)
}

// Held is one connection kept open for several commands, one after another.
type Held struct {
	runner      *Runner
	client      *ssh.Client
	conn        net.Conn
	fingerprint string
}

// Hold logs in once and stays in, for a caller that asks a machine the same
// thing every couple of seconds.
//
// Not Run in a loop, because that is a login each time: `ufw limit ssh` refuses
// an address after six of those in thirty seconds, and the next thing refused
// would be the deploy. The caller closes it.
func (r *Runner) Hold(ctx context.Context, login Login) (*Held, error) {
	r.prepare()
	if login.User == "" || login.Address == "" {
		return nil, errors.New("this machine has no ssh address")
	}
	if login.Password == "" {
		return nil, errors.New("this machine has no stored password")
	}
	result := Result{}
	client, conn, err := r.connect(ctx, login, &result)
	if err != nil {
		return nil, err
	}
	// connect bounds the handshake by putting the context's deadline on the
	// socket. Each command brings its own from here on.
	_ = conn.SetDeadline(time.Time{})
	return &Held{runner: r, client: client, conn: conn, fingerprint: result.Fingerprint}, nil
}

// Run is Runner.Run over the connection already open. A command cut short takes
// the connection with it, since that is the only way to interrupt one: every
// Run after that fails, and the caller holds a new connection.
func (h *Held) Run(ctx context.Context, command string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, h.runner.Timeout)
	defer cancel()
	return h.runner.session(ctx, h.client, h.conn, command, nil, Result{Fingerprint: h.fingerprint}, time.Now())
}

func (h *Held) Close() {
	h.client.Close()
	h.conn.Close()
}

// session is one command over a connection somebody else opened and will close.
func (r *Runner) session(ctx context.Context, client *ssh.Client, conn net.Conn, command string,
	onChunk func(string), result Result, started time.Time) (Result, error) {
	shell, err := client.NewSession()
	if err != nil {
		return result, fmt.Errorf("could not open a session: %w", err)
	}
	defer shell.Close()

	// Cancellation has to close the connection: an ssh session has no way to be
	// interrupted from this side, and a request that gave up should not leave a
	// goroutine reading from a dead box.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()

	// Streamed rather than collected, so a caller that wants to show progress
	// can. `docker compose pull` on a fat image says nothing for a minute and
	// then says a lot; a watcher that only sees the end of it is watching a
	// spinner. Callers that do not care pass nil and read Output as before.
	sink := &stream{max: r.MaxOutput, onChunk: onChunk}
	shell.Stdout = sink
	shell.Stderr = sink
	runErr := shell.Run(command)
	result.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	result.Output, result.Truncated = sink.text()

	var exit *ssh.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exit):
		// A non-zero exit is an answer, not a failure of this package.
		result.ExitCode = exit.ExitStatus()
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return result, fmt.Errorf("the command did not finish within %s", r.Timeout)
	case errors.Is(runErr, io.EOF):
		return result, errors.New("the connection closed while the command was running")
	default:
		return result, runErr
	}
	return result, nil
}

// TerminalSize is a browser terminal's character grid, not its pixel size.
// SSH names the fields height and width; rows and columns are harder to swap by
// accident at the websocket boundary.
type TerminalSize struct {
	Rows int
	Cols int
}

// Terminal opens a persistent interactive shell with a PTY. It is deliberately
// separate from Run: a PTY changes buffering, signal handling and stderr, and
// interactive keystrokes cannot truthfully be logged as discrete commands.
func (r *Runner) Terminal(ctx context.Context, login Login, input io.Reader, output io.Writer, sizes <-chan TerminalSize) (Result, error) {
	r.prepare()
	if login.User == "" || login.Address == "" {
		return Result{}, errors.New("this machine has no ssh address")
	}
	if login.Password == "" {
		return Result{}, errors.New("this machine has no stored password")
	}

	ctx, cancel := context.WithTimeout(ctx, r.TerminalTimeout)
	defer cancel()
	started := time.Now()
	result := Result{}
	client, conn, err := r.connect(ctx, login, &result)
	if err != nil {
		return result, err
	}
	defer conn.Close()
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return result, fmt.Errorf("could not open a terminal session: %w", err)
	}
	defer session.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()

	// ECHO and the ordinary control characters are what make nano, less, top
	// and a normal shell behave like they do in ssh(1). The browser emulator
	// understands xterm-256color's cursor and colour sequences.
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := session.RequestPty("xterm-256color", 24, 80, modes); err != nil {
		return result, fmt.Errorf("the machine refused an interactive terminal: %w", err)
	}
	session.Stdin = input
	session.Stdout = output
	// A PTY normally merges stderr into its single terminal stream. Keeping the
	// writer here also covers servers that still expose the extended channel.
	session.Stderr = output
	if err := session.Shell(); err != nil {
		return result, fmt.Errorf("could not start the interactive shell: %w", err)
	}

	resizeDone := make(chan struct{})
	defer close(resizeDone)
	if sizes != nil {
		go func() {
			for {
				select {
				case <-resizeDone:
					return
				case size, ok := <-sizes:
					if !ok {
						return
					}
					if size.Rows < 2 || size.Rows > 500 || size.Cols < 2 || size.Cols > 500 {
						continue
					}
					_ = session.WindowChange(size.Rows, size.Cols)
				}
			}
		}()
	}

	waitErr := session.Wait()
	result.DurationMS = float64(time.Since(started)) / float64(time.Millisecond)
	var exit *ssh.ExitError
	switch {
	case waitErr == nil:
	case errors.As(waitErr, &exit):
		result.ExitCode = exit.ExitStatus()
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return result, fmt.Errorf("the interactive terminal reached its %s limit", r.TerminalTimeout)
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(waitErr, io.EOF):
		// Closing the browser is a normal end to an interactive terminal.
		return result, nil
	default:
		return result, waitErr
	}
	return result, nil
}

// connect is the shared SSH handshake for one-shot commands and interactive
// terminals. The returned raw connection remains owned by the caller because
// closing it is how a canceled context interrupts the SSH session immediately.
func (r *Runner) connect(ctx context.Context, login Login, result *Result) (*ssh.Client, net.Conn, error) {
	dialer := net.Dialer{Timeout: r.DialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", login.Address)
	if err != nil {
		return nil, nil, fmt.Errorf("could not reach %s: %w", login.Address, reason(err))
	}
	config := &ssh.ClientConfig{
		User: login.User,
		Auth: []ssh.AuthMethod{
			ssh.Password(login.Password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = login.Password
				}
				return answers, nil
			}),
		},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			result.Fingerprint = ssh.FingerprintSHA256(key)
			if login.Fingerprint == "" {
				return nil
			}
			if result.Fingerprint != login.Fingerprint {
				return fmt.Errorf("%w: expected %s, got %s", ErrHostKeyChanged, login.Fingerprint, result.Fingerprint)
			}
			return nil
		},
		Timeout:       r.DialTimeout,
		ClientVersion: "SSH-2.0-guard",
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, login.Address, config)
	if err != nil {
		conn.Close()
		if errors.Is(err, ErrHostKeyChanged) {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("ssh to %s@%s failed: %w", login.User, login.Address, reason(err))
	}
	return ssh.NewClient(sshConn, chans, reqs), conn, nil
}

// reason turns the transport's errors into something a person reading a
// dashboard can act on. "dial tcp 10.0.0.4:22: connect: connection refused"
// names the dialer, the address and the syscall, which is two facts more than
// the answer needs.
func reason(err error) error {
	text := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(text, "i/o timeout"):
		return errors.New("timed out")
	case strings.Contains(text, "connection refused"):
		return errors.New("connection refused — nothing is listening on that port")
	case strings.Contains(text, "no such host"):
		return errors.New("host not found")
	case strings.Contains(text, "unable to authenticate"):
		return errors.New("the password was refused")
	case strings.Contains(text, "network is unreachable"):
		return errors.New("network unreachable")
	}
	return err
}

// stream collects what a command printed and hands each piece on as it lands.
//
// One writer for stdout and stderr both, which is what keeps them interleaved
// in the order the machine produced them. The cap is the same one Run always
// had: output goes into a JSON response and then into a browser, so a command
// that prints a gigabyte truncates rather than taking the process down.
type stream struct {
	mu        sync.Mutex
	buf       []byte
	max       int
	truncated bool
	onChunk   func(string)
}

func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	room := s.max - len(s.buf)
	keep := p
	if room <= 0 {
		s.truncated = true
		keep = nil
	} else if len(keep) > room {
		keep = keep[:room]
		s.truncated = true
	}
	if len(keep) > 0 {
		s.buf = append(s.buf, keep...)
	}
	// The whole buffer, not the chunk: a caller showing a pane wants what has
	// been said so far, and reassembling that from fragments is the caller
	// writing this loop again.
	var far string
	if s.onChunk != nil && len(keep) > 0 {
		far = string(s.buf)
	}
	s.mu.Unlock()
	if far != "" {
		s.onChunk(far)
	}
	// Always the full length: a short write is an error to the ssh package, and
	// truncation here is a decision rather than a failure.
	return len(p), nil
}

func (s *stream) text() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.buf), s.truncated
}
