package plan

import (
	"errors"
	"fmt"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// quote makes one word for a shell.
func quote(s string) string {
	if platform.IsWord(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Handoff returns the steps of the scale test. Its folder already has the run,
// the names, and the IDs, so preflight, plan, and own are not necessary.
func (s *Session) Handoff() ([]string, error) {
	r, err := s.Read()
	if err != nil {
		return nil, err
	}
	if r.Spec.Template != Scale {
		return nil, errors.New("this is not a scale run")
	}
	step := func(command, rest string) string {
		return strings.TrimSpace(fmt.Sprintf("go run ./test/scale/cmd/scale %s -dir %s %s", command, quote(s.ScaleDir()), rest))
	}
	return []string{
		"# From the repository, on one computer. SCALE_DSN has the connection text.",
		step("load", ""),
		step("archived", ""),
		step("verify", "-as source"),
		"# In a second terminal, until the volume loss:",
		step("write", "-for 30m -rate 50"),
		"# In the container: magic-postgres backup now. Take its start and end from the log:",
		step("phase", "-name backup -start START -end END -source 'log of the image'"),
		"# Continue to write for more than 1 minute after the backup. Stop the app, then directly:",
		step("lost", ""),
		"# Stop write. Delete the volume. Start the app with an empty volume.",
		step("ready", ""),
		step("log", "< postgres.log"),
		step("verify", "-as restored"),
		step("report", ""),
	}, nil
}
