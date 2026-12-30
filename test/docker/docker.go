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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// label marks everything that the tests create, so that it is easy to delete.
const label = "magic-postgres-test"

const postgresPort = "5432"

// Need skips a test that needs Docker, when only the fast tests run.
func Need(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("needs Docker")
	}
}

func run(stdin io.Reader, args ...string) (string, error) {
	if i, id := slices.Index(args, "--label"), os.Getenv(RunVariable); i > 0 && id != "" && args[0] != "build" {
		args = slices.Insert(slices.Clone(args), i, "--label", RunVariable+"="+id)
	}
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

// BuildOn builds an image from another one, with more commands.
func BuildOn(t *testing.T, image, commands string) string {
	t.Helper()
	// The tag stays. The removal of the last tag deletes the image, and other tests need it.
	base := label + ":" + strings.TrimPrefix(must(t, nil, "image", "inspect", "-f", "{{.Id}}", image), "sha256:")
	must(t, nil, "tag", image, base)
	return buildImage(t, strings.NewReader("FROM "+base+"\n"+commands+"\n"), "-")
}

// buildImage runs one build and returns the ID of the image. A failure has the output of each step:
// "docker build -q" leaves it out, also the name of a test that fails inside the build.
func buildImage(t *testing.T, stdin io.Reader, args ...string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "image")
	must(t, stdin, append([]string{"build", "--iidfile", file, "--label", label}, args...)...)
	id, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(id))
}

// Volume creates an empty volume on disk for the duration of the test.
// Use it also for tests that reject unexpected warnings.
// The image gives MP316 if the disk is almost full.
func Volume(t *testing.T) string {
	t.Helper()
	name := "magic-test-" + strings.ToLower(rand.Text()[:12])
	must(t, nil, "volume", "create", "--label", label, name)
	t.Cleanup(func() { run(nil, "volume", "rm", "-f", name) })
	return name
}

// SmallVolume creates a volume in memory with a fixed size.
// Use it only for tests that check capacity.
// It keeps its files until the test ends, even when no other container uses it.
func SmallVolume(t *testing.T, image string, megabytes int) string {
	t.Helper()
	name := "magic-test-" + strings.ToLower(rand.Text()[:12])
	must(t, nil, "volume", "create", "--label", label, "--opt", "type=tmpfs", "--opt", "device=tmpfs",
		"--opt", fmt.Sprintf("o=size=%dm", megabytes), name)
	t.Cleanup(func() { run(nil, "volume", "rm", "-f", name) })
	// Docker deletes the memory when the last container stops.
	holder := must(t, nil, "run", "-d", "--label", label, "-v", name+":/volume", "--entrypoint", "sleep", image, "infinity")
	t.Cleanup(func() { run(nil, "rm", "-f", holder) })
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
	// User replaces the Linux user of the image.
	User string
	// Hosts are names that lead to this computer.
	Hosts []string
	// Ports are the ports that this computer can reach. The default is the
	// Postgres port.
	Ports []string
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
	args := []string{"create", "--label", label, "--add-host", "host.docker.internal:host-gateway"}
	// The image needs no setting to ask Let's Encrypt. No test can reach it.
	for _, name := range []string{"acme-v02.api.letsencrypt.org", "acme-staging-v02.api.letsencrypt.org"} {
		args = append(args, "--add-host", name+":127.0.0.1")
	}
	if o.Ports == nil {
		o.Ports = []string{postgresPort}
	}
	for _, name := range o.Hosts {
		args = append(args, "--add-host", name+":host-gateway")
	}
	for _, port := range o.Ports {
		args = append(args, "-p", "127.0.0.1::"+port)
	}
	for name, value := range o.Env {
		args = append(args, "-e", name+"="+value)
	}
	for volume, folder := range o.Volumes {
		args = append(args, "-v", volume+":"+folder)
	}
	if o.User != "" {
		args = append(args, "--user", o.User)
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

// StartInPod starts a second container in the pod of a container. It returns
// nil if the first container stopped in the meantime.
func StartInPod(t *testing.T, image string, first *Container) *Container {
	t.Helper()
	id := must(t, nil, "create", "--label", label, "--network", "container:"+first.ID, image)
	t.Cleanup(func() { run(nil, "rm", "-f", id) })
	if _, err := run(nil, "start", id); err != nil {
		if _, running := first.Address(); running != nil {
			return nil
		}
		t.Fatal(err)
	}
	return &Container{t: t, ID: id}
}

// Address returns the address of the Postgres port on this computer. It can
// change when the container starts again. A stopped container has none.
func (c *Container) Address() (string, error) { return c.AddressOf(postgresPort) }

// AddressOf returns the address of a different port on this computer.
func (c *Container) AddressOf(port string) (string, error) {
	out, err := run(nil, "port", c.ID, port)
	line, _, _ := strings.Cut(out, "\n")
	return line, err
}

// Exec runs a command in the container as the user postgres.
func (c *Container) Exec(args ...string) (string, error) {
	return run(nil, append([]string{"exec", "-u", "postgres", c.ID}, args...)...)
}

// ExecRoot runs a command in the container as root.
func (c *Container) ExecRoot(args ...string) (string, error) {
	return run(nil, append([]string{"exec", c.ID}, args...)...)
}

// Stop stops the container cleanly, with the 30-second limit of the platform.
func (c *Container) Stop() {
	c.t.Helper()
	must(c.t, nil, "stop", "-t", "30", c.ID)
}

// Signal sends one signal to the first process, and does not wait. Stop sends
// the stop signal of the image, and the official image selects SIGINT.
func (c *Container) Signal(name string) {
	c.t.Helper()
	must(c.t, nil, "kill", "-s", name, c.ID)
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

// Stopped tells if the container ended.
func (c *Container) Stopped() bool {
	state, err := run(nil, "inspect", "-f", "{{.State.Status}}", c.ID)
	return err == nil && state == "exited"
}

// Wait returns the exit code when the container stops.
func (c *Container) Wait(limit time.Duration) int {
	c.t.Helper()
	for deadline := time.Now().Add(limit); ; time.Sleep(50 * time.Millisecond) {
		var code int
		state := must(c.t, nil, "inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", c.ID)
		if _, err := fmt.Sscanf(state, "exited %d", &code); err == nil {
			return code
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the container does not stop: %s", state)
		}
	}
}

// Logs returns everything that the container wrote.
func (c *Container) Logs() string {
	out, _ := exec.Command("docker", "logs", c.ID).CombinedOutput()
	return string(out)
}

// Shell runs a script in a new container, inside the folder of a volume, and
// returns the output. Docker copies the rights of this folder from the image
// into a new volume. So use the folder that the image uses.
func Shell(t *testing.T, image, volume, folder, script string) string {
	t.Helper()
	return must(t, nil, "run", "--rm", "--label", label, "-v", volume+":"+folder, "-w", folder, "--entrypoint", "bash", image, "-ec", script)
}
