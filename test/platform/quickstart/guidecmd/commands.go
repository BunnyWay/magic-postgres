// Package guidecmd checks the commands in the setup guides.
package guidecmd

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// SecretCheck shows each secret of bunny.jsonc that has no usable value in .env.
const SecretCheck = `for n in $(grep -oE '"SECRET_[A-Z0-9_]+' bunny.jsonc | tr -d '"'); do grep -qE "^$n=[A-Za-z0-9:/@._+=-]+$" .env || echo "WRONG: $n"; done`

var (
	// All lines of a command up to the start of its file.
	beforeFile  = regexp.MustCompile(`^(?:.*\n)*?.*<<'?END'?\n`)
	fence       = regexp.MustCompile("^\\s*```\\s*([a-z]*)")
	ConfigBlock = regexp.MustCompile("(?ms)^```jsonc\n(.*?)^```$")
	heading     = regexp.MustCompile(`^#+ (.+?)\s*$`)
)

// Find returns the text from a heading to the next one.
func Find(text, file, section string) (string, error) {
	var body []string
	found, inside, code := 0, false, false
	for line := range strings.Lines(text) {
		if fence.MatchString(line) {
			code = !code
		}
		if m := heading.FindStringSubmatch(line); m != nil && !code {
			if inside = m[1] == section; inside {
				found++
			}
			continue
		}
		if inside {
			body = append(body, line)
		}
	}
	if found != 1 {
		return "", fmt.Errorf("%s: the section %q is there %d times, and not one time", file, section, found)
	}
	return strings.Join(body, ""), nil
}

// Commands checks each command in order. The caller checks the contents of any JSON configuration.
func Commands(body, name, section string, shapes []string, allowConfig bool) (commands []string, err error) {
	code, config, file, more := false, false, false, false
	for line := range strings.Lines(body) {
		if file { // The lines for a file belong to the command.
			line = strings.TrimSuffix(line, "\n")
			commands[len(commands)-1] += "\n" + line
			file = line != "END"
			continue
		}
		if m := fence.FindStringSubmatch(line); m != nil {
			code = !code
			if config = code && m[1] == "jsonc" && allowConfig; code && !config && !slices.Contains([]string{"sh", "sql"}, m[1]) {
				return nil, fmt.Errorf("%s, %q: the script does not know a code block of the type %q", name, section, m[1])
			}
			continue
		}
		if line = strings.TrimSpace(line); !code || config || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasSuffix(line, `\`) {
			return nil, fmt.Errorf("%s, %q: a command must be on one line, and not end with a backslash: %q", name, section, line)
		}
		if more {
			commands[len(commands)-1] += "\n" + line
		} else {
			commands = append(commands, line)
		}
		more = strings.HasSuffix(line, "&&")
		file = strings.HasSuffix(line, "<<END") || strings.HasSuffix(line, "<<'END'")
	}
	if file || more {
		return nil, fmt.Errorf("%s, %q: the line END is missing", name, section)
	}
	if code {
		return nil, fmt.Errorf("%s, %q: a code block has no end", name, section)
	}
	folder := ""
	for i, shape := range shapes {
		if i == len(commands) {
			return nil, fmt.Errorf("%s, %q: the command %q is missing", name, section, shape)
		}
		folderName, ok := Fits(shape, commands[i])
		if !ok {
			return nil, fmt.Errorf("%s, %q: the script expects the command %q, and does not understand %q", name, section, shape, commands[i])
		}
		if folder == "" {
			folder = folderName
		}
		if folderName != "" && folderName != folder {
			return nil, fmt.Errorf("%s, %q: %q needs the folder %s of the commands before it", name, section, commands[i], folder)
		}
	}
	if len(commands) > len(shapes) {
		return nil, fmt.Errorf("%s, %q: the script does not understand %q", name, section, commands[len(shapes)])
	}
	return commands, nil
}

// Fits compares the complete command, and returns its folder ~/NAME, if it has one. A value is
// no option, and has no character of the shell. The lines for a file count only if the shape has them.
func Fits(shape, command string) (folder string, ok bool) {
	if before := beforeFile.FindString(command); !strings.Contains(shape, "\nEND") && before != "" {
		command = strings.TrimSuffix(before, "\n")
	}
	pattern := strings.NewReplacer(`\*`, `[A-Za-z0-9~/.][A-Za-z0-9~/._-]*`, `~/NAME`, `(~/[A-Za-z0-9_-]+)`).Replace(regexp.QuoteMeta(shape))
	m := regexp.MustCompile(`^` + pattern + `\z`).FindStringSubmatch(command)
	if len(m) > 1 {
		folder = m[1]
	}
	// One command can name the folder more than one time.
	return folder, m != nil && !slices.ContainsFunc(m[1:], func(name string) bool { return name != folder })
}
