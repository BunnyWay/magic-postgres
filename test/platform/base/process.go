// Package base has the parts that the live test tools share: the runner, the record
// of a run, its resources, and its cleanup. README.md says what each part offers, and what it refuses.
package base

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Reply is the normal end of a command. Out can have secrets.
type Reply struct {
	Out  []byte
	Code int
}

// CLI starts the Bunny CLI in a folder. An error means that nobody knows what the
// command did. It never has text of the CLI.
type CLI interface {
	Run(ctx context.Context, dir string, args []string) (Reply, error)
}

// Process starts a real program, without a shell and without input.
type Process struct {
	// Program and Home are absolute paths. Home has the login of the CLI.
	Program, Home string
	// Out gets the output when it arrives. The reply is then empty.
	Out io.Writer
}

const maxOutput = 8 << 20

// Run starts one command. If the CLI refuses its script as too long, the script goes to
// the container in parts first. The script starts only if all parts arrived.
func (p Process) Run(ctx context.Context, dir string, args []string) (Reply, error) {
	parts, last := split(args)
	quiet := p
	quiet.Out = nil
	for _, part := range parts {
		// A session can close too early. A part can arrive two times without harm.
		for try := 1; ; try++ {
			reply, err := quiet.start(ctx, dir, part)
			if err == nil && reply.Code == 0 {
				break
			}
			if ctx.Err() != nil {
				return Reply{}, ctx.Err()
			}
			if try == 3 {
				return Reply{}, errors.New("the script did not arrive in the container, so it did not start")
			}
		}
	}
	return p.start(ctx, dir, last)
}

const (
	// maxLine is the limit of the CLI 0.25.1 for a command in a container, in bytes.
	maxLine = 1024
	partLen = 750
)

// split returns the commands for a script that the CLI refuses: one above maxLine, or one
// with a control character. The last command starts exactly this script, or nothing.
func split(args []string) (parts [][]string, last []string) {
	i := slices.Index(args, "--") + 1
	if i == 0 || !slices.Equal(args[:2], []string{"apps", "console"}) || len(args) != i+3 || !slices.Equal(args[i:i+2], []string{"bash", "-c"}) {
		return nil, args
	}
	control := func(r rune) bool { return r < 32 || r == 127 }
	if Typed(args[i:]) <= maxLine && !strings.ContainsFunc(args[i+2], control) {
		return nil, args
	}
	command := func(script string) []string { return append(slices.Clone(args[:i+2]), script) }
	script := strings.TrimRight(args[i+2], "\n") // Like $(...) in the last command.
	folder := "/tmp/.console-" + RandomHex(8)
	for part := range slices.Chunk([]byte(Packed([]byte(script))), partLen) {
		parts = append(parts, command(fmt.Sprintf("umask 077; mkdir -p %[1]s; printf %%s %[2]s >%[1]s/%03[3]d", folder, part, len(parts))))
	}
	return parts, command(fmt.Sprintf(`s=$(cat %[1]s/* | base64 -d | gzip -d); rm -r %[1]s; [ "$(printf %%s "$s" | sha256sum)" = "%[2]x  -" ] || exit 97; exec bash -c "$s"`,
		folder, sha256.Sum256([]byte(script))))
}

// Typed is the length of the command that the CLI types in a container: it quotes each
// argument, and adds its own marks and an exit.
func Typed(args []string) int {
	n := 150
	for _, a := range args {
		n += len(a) + 3 + 3*strings.Count(a, "'")
	}
	return n
}

// Packed is for "base64 -d | gzip -d".
func Packed(content []byte) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(content) // A buffer has no errors.
	z.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// start gives only three variables to the program, so it sees no API key of the
// caller. It drops stderr.
func (p Process) start(ctx context.Context, dir string, args []string) (Reply, error) {
	if !filepath.IsAbs(p.Program) || !filepath.IsAbs(p.Home) || !filepath.IsAbs(dir) {
		return Reply{}, errors.New("the program and its folders need absolute paths")
	}
	var out capped
	cmd := exec.CommandContext(ctx, p.Program, args...)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + p.Home, "NO_COLOR=1", "PATH=/usr/bin:/bin"}
	cmd.Stdout, cmd.WaitDelay = &out, 5*time.Second
	if p.Out != nil {
		cmd.Stdout = p.Out
	}
	// Ctrl-C reaches only the driver, so it cannot cut a creation. A time limit
	// stops the whole group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	err := cmd.Run()
	if ctx.Err() != nil {
		return Reply{}, ctx.Err()
	}
	if e, ok := errors.AsType[*exec.ExitError](err); ok && e.Exited() && !out.full {
		return Reply{out.text.Bytes(), e.ExitCode()}, nil
	}
	if err != nil || out.full {
		return Reply{}, errors.New("the CLI did not start, or did not end normally")
	}
	return Reply{Out: out.text.Bytes()}, nil
}

// capped has no embedded buffer: io.Copy would use its ReadFrom, without the limit.
type capped struct {
	text bytes.Buffer
	full bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.text.Len()+len(p) > maxOutput {
		c.full = true
		return 0, errors.New("too long")
	}
	return c.text.Write(p)
}
