package quickstart

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// The prompts in the container. A psql prompt has "=" before its last sign.
var (
	shellPrompt = regexp.MustCompile(`(?:^|[^=])[#$] $`)
	psqlPrompt  = regexp.MustCompile(`=[#>] $`)
	askPassword = regexp.MustCompile(`(?i)password[^\n]*: $`)
	askAgain    = regexp.MustCompile(`(?i)again: $`)
	escape      = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]|\x1b[()][A-Z0-9]|\x1b[=>]`)
)

// terminal is one interactive command. The console of the CLI refuses to start without one.
type terminal struct {
	cmd  *exec.Cmd
	file *os.File
	in   chan []byte
	text string // Since the last answer.
	all  strings.Builder
	wait time.Duration
}

// open starts a command in a new terminal. It works only on Linux.
func open(cmd *exec.Cmd, wait time.Duration) (*terminal, error) {
	file, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	const unlock, number = 0x40045431, 0x80045430 // TIOCSPTLCK and TIOCGPTN
	var zero, n int32
	for call, value := range map[uintptr]*int32{unlock: &zero, number: &n} {
		if _, _, code := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), call, uintptr(unsafe.Pointer(value))); code != 0 {
			file.Close()
			return nil, code
		}
	}
	// Without a size, the progress line of the CLI never ends.
	size := [4]uint16{40, 120} // Rows and columns.
	if _, _, code := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&size))); code != 0 {
		file.Close()
		return nil, code
	}
	other, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		file.Close()
		return nil, err
	}
	defer other.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = other, other, other
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		file.Close()
		return nil, err
	}
	t := &terminal{cmd: cmd, file: file, in: make(chan []byte, 1024), wait: wait}
	go func() {
		defer close(t.in)
		for {
			part := make([]byte, 4096)
			n, err := file.Read(part)
			if n > 0 {
				t.in <- part[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return t, nil
}

// send types a text. A person uses the Enter key, and this is \r.
func (t *terminal) send(text string) error {
	_, err := t.file.WriteString(text)
	return err
}

// expect waits until the output ends with one of the prompts. It returns the output and the
// number of the prompt.
func (t *terminal) expect(prompts ...*regexp.Regexp) (string, int, error) {
	limit := time.After(t.wait)
	for {
		text := strings.ReplaceAll(escape.ReplaceAllString(t.text, ""), "\r", "")
		for i, p := range prompts {
			if p.MatchString(text) {
				t.text = ""
				return text, i, nil
			}
		}
		select {
		case part, ok := <-t.in:
			if !ok {
				return text, -1, errors.New("the console ended too early")
			}
			t.text += string(part)
			t.all.Write(part)
		case <-limit:
			return text, -1, errors.New("the console does not show the expected prompt")
		}
	}
}

// close leaves psql and the shell with Ctrl-D, and returns all output.
func (t *terminal) close() string {
	for range 2 {
		t.send("\x04")
		time.Sleep(min(t.wait/50, 500*time.Millisecond))
	}
	for limit, open := time.After(min(t.wait, 5*time.Second)), true; open; {
		var part []byte
		select {
		case part, open = <-t.in:
			t.all.Write(part)
		case <-limit:
			open = false
		}
	}
	syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	t.file.Close()
	for range t.in {
	}
	t.cmd.Wait()
	return strings.ReplaceAll(escape.ReplaceAllString(t.all.String(), ""), "\r", "")
}

// typed does the lines after the first one as a person: the shell of the container, psql, SQL,
// and \password with the new password.
func (t *terminal) typed(lines []string, password string) error {
	if _, _, err := t.expect(shellPrompt); err != nil {
		return err
	}
	for _, line := range lines {
		if err := t.send(line + "\r"); err != nil {
			return err
		}
		if strings.HasPrefix(line, `\password`) {
			for _, ask := range []*regexp.Regexp{askPassword, askAgain} {
				if _, _, err := t.expect(ask); err != nil {
					return fmt.Errorf("%q: %w", line, err)
				}
				if err := t.send(password + "\r"); err != nil {
					return err
				}
			}
		}
		text, _, err := t.expect(psqlPrompt)
		if err != nil {
			return fmt.Errorf("%q: %w", line, err)
		}
		done := true
		if words := strings.Fields(line); strings.HasSuffix(line, ";") && len(words) > 1 {
			done = strings.Contains(text, strings.ToUpper(words[0]+" "+words[1])) // For example CREATE ROLE.
		}
		if !done || strings.Contains(strings.ToLower(text), "error:") {
			return fmt.Errorf("%q did not work", line)
		}
	}
	return nil
}

// login tries a password over TCP, because the socket in the container needs none.
func (t *terminal) login(user, password string) (bool, error) {
	if _, _, err := t.expect(shellPrompt); err != nil {
		return false, err
	}
	if err := t.send("psql -h localhost -U " + user + " -d " + user + "\r"); err != nil {
		return false, err
	}
	return t.answer(password)
}

// answer gives psql the password, and tells if psql is then ready for a query.
func (t *terminal) answer(password string) (bool, error) {
	if _, _, err := t.expect(askPassword); err != nil {
		return false, err
	}
	if err := t.send(password + "\r"); err != nil {
		return false, err
	}
	text, which, err := t.expect(psqlPrompt, shellPrompt)
	if err != nil || which == 0 {
		return err == nil, err
	}
	if !strings.Contains(text, "password authentication failed") {
		return false, errors.New("the login failed, but not because of the password")
	}
	return false, nil
}

// Check the server view of this session. The client can echo the SQL before the answer.
var tlsSession = regexp.MustCompile(`(?m)^ *t *\| *TLSv[0-9]+\.[0-9]+ *$`)

// writeOverTLS writes the row that the console reads after the change of backup settings.
// Never repeat a write after an uncertain result.
func (t *terminal) writeOverTLS(row string) error {
	query := func(sql string, want *regexp.Regexp, problem string) error {
		if err := t.send(sql + "\r"); err != nil {
			return base.Fatal{Err: err}
		}
		text, _, err := t.expect(psqlPrompt)
		if err != nil || !want.MatchString(text) {
			return base.Stop(problem)
		}
		return nil
	}
	if err := query("select ssl, version from pg_stat_ssl where pid=pg_backend_pid();", tlsSession, "the public session does not show TLS"); err != nil {
		return err
	}
	if err := query("create table before_backups (run bigint);", regexp.MustCompile(`(?m)^CREATE TABLE$`), "the public session cannot create a table"); err != nil {
		return err
	}
	return query("insert into before_backups values ("+row+") returning run;", regexp.MustCompile(`(?m)^ *`+row+` *$\n\(1 row\)\n\nINSERT 0 1$`), "the public session did not return the inserted row")
}
