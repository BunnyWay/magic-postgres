package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"path/filepath"
	"syscall"
	"time"
)

// askTimeout is longer than all limits of the server together.
const askTimeout = 45 * time.Second

var (
	// ErrNotRunning means that nobody listens.
	ErrNotRunning = errors.New("control: the image does not run, or it is not ready for commands")
	// ErrNotAllowed means that the user of this process is not the administrator.
	ErrNotAllowed = errors.New("control: only the user of the image can use commands")
	// ErrNoAnswer does not tell if the command had an effect.
	ErrNoAnswer = errors.New("control: the image gave no correct answer")
)

// Ask sends one command to the image that runs in this container. The folder is
// the one of Listen. An answer without a result is an error of type Problem.
func Ask(ctx context.Context, folder string, c Command) (Answer, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(folder, socketFile))
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return Answer{}, ErrNotRunning
	case errors.Is(err, fs.ErrPermission):
		return Answer{}, ErrNotAllowed
	case errors.Is(err, syscall.EAGAIN):
		// Too many clients wait.
		return Answer{}, ProblemBusy
	case err != nil:
		return Answer{}, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })()

	// The type has no value that JSON refuses.
	content, _ := json.Marshal(request{c})
	// A busy server answers before it reads, so an error here decides nothing.
	conn.Write(append(content, '\n'))
	var a Answer
	err = receive(bufio.NewReaderSize(conn, maxAnswer), &a)
	switch {
	case ctx.Err() != nil:
		return Answer{}, ctx.Err()
	case err != nil:
		return Answer{}, ErrNoAnswer
	case a.Problem != "":
		return Answer{}, a.Problem
	case a.check(c) != nil:
		return Answer{}, ErrNoAnswer
	}
	return a, nil
}
