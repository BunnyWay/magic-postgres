package docker

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// RunVariable has the ID of one run of a live tool. The test processes of the run have it in their
// environment, and put it on each container, volume, and network. A killed process does no
// cleanup, so RemoveRun then finds everything with it.
const RunVariable = "MAGIC_POSTGRES_TEST_RUN"

// RemoveRun kills the test processes of one run, and removes what they left in Docker. Docker can
// still end a creation after the death of its command, so three looks must find nothing.
func RemoveRun(id string) error {
	if id == "" {
		return errors.New("the run has no ID")
	}
	for quiet, end := 0, time.Now().Add(time.Minute); quiet < 3; time.Sleep(500 * time.Millisecond) {
		if time.Now().After(end) {
			return errors.New("containers, volumes, or networks of the run " + id + " are still there")
		}
		quiet++
		if killRun(id) {
			quiet = 0
		}
		for _, x := range []struct{ list, remove []string }{
			{[]string{"ps", "-aq"}, []string{"rm", "-f", "-v"}},
			{[]string{"volume", "ls", "-q"}, []string{"volume", "rm", "-f"}},
			{[]string{"network", "ls", "-q"}, []string{"network", "rm", "-f"}},
		} {
			found, err := run(nil, append(x.list, "--filter", "label="+RunVariable+"="+id)...)
			if err != nil {
				return err
			}
			if found != "" {
				quiet = 0
				run(nil, append(x.remove, strings.Fields(found)...)...) // The next look shows an error.
			}
		}
	}
	// The temporary folders of the test processes.
	folders, _ := filepath.Glob(filepath.Join(os.TempDir(), id+"-*"))
	for _, folder := range folders {
		if err := os.RemoveAll(folder); err != nil {
			return err
		}
	}
	return nil
}

// killRun tells if it found a process of the run. Such a process can create a new container.
func killRun(id string) (found bool) {
	files, _ := filepath.Glob("/proc/[0-9]*/environ")
	for _, file := range files {
		env, err := os.ReadFile(file)
		pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(file)))
		if err == nil && pid != os.Getpid() && bytes.Contains(append([]byte{0}, env...), []byte("\x00"+RunVariable+"="+id+"\x00")) {
			found = syscall.Kill(pid, syscall.SIGKILL) == nil || found
		}
	}
	return found
}
