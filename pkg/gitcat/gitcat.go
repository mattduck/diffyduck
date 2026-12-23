// Package gitcat reads git objects through one `git cat-file --batch`
// process, so that reading many objects starts one process rather than one
// each. Starting a git process is the dominant cost of a small read (around
// 25-30ms on macOS).
package gitcat

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// Process is a running `git cat-file --batch`. It is not safe for concurrent
// use. After any error the process has been stopped, and only Close may be
// called.
type Process struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.Closer
	out    *bufio.Reader // reads stdout
}

// Object is one response. Missing is set when git could not resolve the name
// to an object it has (missing, ambiguous, or a submodule's commit).
type Object struct {
	SHA     string
	Type    string
	Data    []byte
	Missing bool
}

// ErrTooLarge is returned for an object over GetLimited's limit.
var ErrTooLarge = errors.New("object too large")

// Start starts cmd, which must run `git cat-file --batch`. The caller must
// Close the process.
func Start(cmd *exec.Cmd) (*Process, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("batch read: %w", err)
	}
	return &Process{cmd: cmd, stdin: stdin, stdout: stdout, out: bufio.NewReaderSize(stdout, 64<<10)}, nil
}

// Get requests the named objects and returns one response per name, in order.
// A name must not hold a newline, a NUL or a trailing carriage return: git
// reads one name per line.
func (p *Process) Get(names []string) ([]Object, error) {
	return p.get(names, -1)
}

// GetLimited is Get for one object of at most limit bytes. A larger one is
// ErrTooLarge, and stops the process rather than reading the object through.
func (p *Process) GetLimited(name string, limit int) (Object, error) {
	objs, err := p.get([]string{name}, limit)
	if err != nil {
		return Object{}, err
	}
	return objs[0], nil
}

// get writes the names from a goroutine so a request larger than the pipe
// buffer can't deadlock against git's output.
func (p *Process) get(names []string, limit int) ([]Object, error) {
	werr := make(chan error, 1)
	go func() {
		var buf bytes.Buffer
		for _, n := range names {
			buf.WriteString(n)
			buf.WriteByte('\n')
		}
		_, err := p.stdin.Write(buf.Bytes())
		werr <- err
	}()

	objs := make([]Object, 0, len(names))
	var rerr error
	for range names {
		obj, err := p.readObject(limit)
		if err != nil {
			rerr = err
			break
		}
		objs = append(objs, obj)
	}
	if rerr != nil {
		// Stop git so a blocked writer returns.
		p.Kill()
		<-werr
		return nil, fmt.Errorf("batch read: %w", rerr)
	}
	if err := <-werr; err != nil {
		p.Kill()
		return nil, fmt.Errorf("batch read: %w", err)
	}
	return objs, nil
}

// readObject reads one response: "<sha> <type> <size>\n<content>\n", or
// "<name> missing\n" / "<name> ambiguous\n" / "<sha> submodule\n".
func (p *Process) readObject(limit int) (Object, error) {
	line, err := p.out.ReadString('\n')
	if err != nil {
		return Object{}, err
	}
	header := strings.TrimSuffix(line, "\n")
	for _, s := range []string{" missing", " ambiguous", " submodule"} {
		if strings.HasSuffix(header, s) {
			return Object{Missing: true}, nil
		}
	}
	parts := strings.Fields(header)
	if len(parts) != 3 {
		return Object{}, fmt.Errorf("unexpected header %q", header)
	}
	size, err := strconv.Atoi(parts[2])
	if err != nil || size < 0 {
		return Object{}, fmt.Errorf("unexpected header %q", header)
	}
	if limit >= 0 && size > limit {
		return Object{}, ErrTooLarge
	}
	data := make([]byte, size+1)
	if _, err := io.ReadFull(p.out, data); err != nil {
		return Object{}, err
	}
	if data[size] != '\n' {
		return Object{}, errors.New("object not followed by a newline")
	}
	return Object{SHA: parts[0], Type: parts[1], Data: data[:size:size]}, nil
}

// Kill stops git without waiting for what it is doing. Unlike the other
// methods it may be called during a Get, which then fails. Close must still
// be called.
func (p *Process) Kill() {
	_ = p.cmd.Process.Kill()
	// A process git started, such as a fetch in a partial clone, can outlive
	// it and hold the other end open, so a read wouldn't end by itself.
	_ = p.stdout.Close()
}

// Close ends the process and waits for it: git exits when its stdin closes.
// Closing a nil Process does nothing.
func (p *Process) Close() {
	if p == nil {
		return
	}
	_ = p.stdin.Close()
	_ = p.cmd.Wait()
}
