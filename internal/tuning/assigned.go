package tuning

import (
	"fmt"
	"regexp"
	"strings"
)

var assignment = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_$.]*)(\s|=|$)`)

// Assigned lists the settings in the text of a postgresql.conf. It refuses a
// text that includes other files, because they can have each setting.
func Assigned(text string) (names []string, err error) {
	number := 0
	for line := range strings.Lines(text) {
		number++
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		found := assignment.FindStringSubmatch(line)
		if found == nil {
			return nil, fmt.Errorf("line %d is not a setting", number)
		}
		name := strings.ToLower(found[1])
		switch name {
		case "include", "include_dir", "include_if_exists":
			return nil, fmt.Errorf("line %d includes a different file", number)
		}
		names = append(names, name)
	}
	return names, nil
}

// short are the short options of the postgres program for our settings.
var short = map[string]string{"-B": "shared_buffers", "-N": "max_connections", "-S": "work_mem"}

// AssignedArgs lists the settings in the options of the postgres program. It
// does not know combined short options, such as "-FB". The command still wins,
// because Postgres reads it after all files.
func AssignedArgs(args []string) (names []string) {
	add := func(option string) {
		if name, _, ok := strings.Cut(option, "="); ok {
			names = append(names, name)
		}
	}
	for i, arg := range args {
		if option, ok := strings.CutPrefix(arg, "--"); ok {
			add(option)
		} else if arg == "-c" && i+1 < len(args) {
			add(args[i+1])
		} else if option, ok := strings.CutPrefix(arg, "-c"); ok {
			add(option)
		} else if len(arg) >= 2 && short[arg[:2]] != "" {
			names = append(names, short[arg[:2]])
		}
	}
	return names
}
