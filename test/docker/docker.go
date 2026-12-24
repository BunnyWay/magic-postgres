// Package docker runs containers for tests, with the docker command.
//
// A container reaches the test process under the name "host.docker.internal".
package docker

import (
	"archive/tar"
	"bytes"
	"crypto/rand"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"
)

// label marks everything that the tests create, so that it is easy to delete.
const label = "magic-postgres-test"

// Need skips a test that needs Docker, when only the fast tests run.
func Need(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
}

func run(stdin io.Reader, args ...string) (string, error) {
	cmd := exec.Command("docker", args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("docker %s: %w\n%s%s", args[0], err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

func must(t *testing.T, stdin io.Reader, args ...string) string {
	t.Helper()
	out, err := run(stdin, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Build builds an image from a folder and returns its ID.
func Build(t *testing.T, folder string) string {
	t.Helper()
	return must(t, nil, "build", "-q", "--label", label, folder)
}

// Volume creates an empty volume. It lives as long as the test.
func Volume(t *testing.T) string {
	t.Helper()
	name := "magic-test-" + strings.ToLower(rand.Text()[:12])
	must(t, nil, "volume", "create", "--label", label, name)
	t.Cleanup(func() { run(nil, "volume", "rm", "-f", name) })
	return name
}

// Options describe a container.
type Options struct {
	Image string
	Env   map[string]string
	// Volumes maps a volume name to a folder in the container.
	Volumes map[string]string
	// Files maps a path in the container to its content.
	Files map[string][]byte
	// Entrypoint replaces the entrypoint of the image.
	Entrypoint string
	Args       []string
}

// Container is a container of one test. The test removes it at the end, and
// prints its log if the test failed.
type Container struct {
	t  *testing.T
	ID string
}

// Start creates and starts a container.
func Start(t *testing.T, o Options) *Container {
	t.Helper()
	args := []string{"create", "--label", label, "--add-host", "host.docker.internal:host-gateway", "-p", "127.0.0.1::5432"}
	for name, value := range o.Env {
		args = append(args, "-e", name+"="+value)
	}
	for volume, folder := range o.Volumes {
		args = append(args, "-v", volume+":"+folder)
	}
	if o.Entrypoint != "" {
		args = append(args, "--entrypoint", o.Entrypoint)
	}
	c := &Container{t: t, ID: must(t, nil, append(append(args, o.Image), o.Args...)...)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log of container %.12s:\n%s", c.ID, c.Logs())
		}
		run(nil, "rm", "-f", "-v", c.ID)
	})
	if len(o.Files) > 0 {
		var archive bytes.Buffer
		w := tar.NewWriter(&archive)
		for path, content := range o.Files {
			w.WriteHeader(&tar.Header{Name: strings.TrimPrefix(path, "/"), Mode: 0o644, Size: int64(len(content))})
			w.Write(content)
		}
		w.Close()
		must(t, &archive, "cp", "-", c.ID+":/")
	}
	must(t, nil, "start", c.ID)
	return c
}

// Address returns the address of the Postgres port on this computer. It can
// change when the container starts again. A stopped container has none.
func (c *Container) Address() (string, error) {
	out, err := run(nil, "port", c.ID, "5432")
	line, _, _ := strings.Cut(out, "\n")
	return line, err
}

// Exec runs a command in the container as the user postgres.
func (c *Container) Exec(args ...string) (string, error) {
	return run(nil, append([]string{"exec", "-u", "postgres", c.ID}, args...)...)
}

// Stop stops the container cleanly, with the 30-second limit of the platform.
func (c *Container) Stop() {
	c.t.Helper()
	must(c.t, nil, "stop", "-t", "30", c.ID)
}

// Kill stops the container without a warning.
func (c *Container) Kill() {
	c.t.Helper()
	must(c.t, nil, "kill", c.ID)
}

// Restart starts a stopped container again.
func (c *Container) Restart() {
	c.t.Helper()
	must(c.t, nil, "start", c.ID)
}

// Logs returns everything that the container wrote.
func (c *Container) Logs() string {
	out, _ := exec.Command("docker", "logs", c.ID).CombinedOutput()
	return string(out)
}
