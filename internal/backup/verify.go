package backup

import (
	"regexp"
	"strings"
)

// Verified is the answer of "verify --output=text --verbose".
//
// The exit code of this command is 0 also for damaged files. And it does not
// report a change file that is missing. So the answer needs a careful look, and
// the list of files in S3 needs its own check.
type Verified struct {
	// understood is false if one line is not known.
	understood bool
	status     string
	// changes tells if all change files are correct.
	changes bool
	// backups maps each label to true if all its files are correct.
	backups map[string]bool
	// unlisted are folders that the tool does not count as backups.
	unlisted map[string]bool
}

var (
	verifyChanges  = regexp.MustCompile(`^  archiveId: [0-9]+-[0-9]+, total WAL checked: ([0-9]+), total valid WAL: ([0-9]+)$`)
	verifyBackup   = regexp.MustCompile(`^  backup: ([0-9A-Z_-]+), status: ([a-z -]+), total files checked: ([0-9]+), total valid files: ([0-9]+)$`)
	verifyGone     = regexp.MustCompile(`^  backup: [0-9A-Z_-]+, status: manifest missing, total files checked: 0, total valid files: 0$`)
	verifyUnlisted = regexp.MustCompile(`^WARN: backup '([0-9A-Z_-]+)' found in the repository but not in backup\.info$`)
	verifyCounts   = regexp.MustCompile(`^    missing: ([0-9]+), checksum invalid: ([0-9]+), size invalid: ([0-9]+), other: ([0-9]+)$`)
)

// ParseVerify reads the answer. A part that it does not know proves nothing.
func ParseVerify(o Output) Verified {
	v := Verified{backups: map[string]bool{}, unlisted: map[string]bool{}}
	lines := strings.Split(strings.TrimRight(string(o.Stdout), "\n"), "\n")
	for _, line := range strings.Split(strings.TrimSpace(string(o.Stderr)), "\n") {
		m := verifyUnlisted.FindStringSubmatch(line)
		if m == nil && line != "" {
			return v
		}
		if m != nil {
			v.unlisted[m[1]] = true
		}
	}
	if o.failed() || len(lines) < 4 || lines[0] != "stanza: "+Stanza {
		return v
	}
	status, ok := strings.CutPrefix(lines[1], "status: ")
	if !ok {
		return v
	}
	v.status, v.changes = status, true
	archives := 0
	for i := 2; i < len(lines); i += 2 {
		// Bunny S3 keeps the empty folder of a deleted backup. This line has no
		// counts after it. It proves nothing, and it is not an error.
		if verifyGone.MatchString(lines[i]) {
			i--
			continue
		}
		if i+1 == len(lines) {
			return v
		}
		counts := verifyCounts.FindStringSubmatch(lines[i+1])
		if counts == nil {
			return v
		}
		clean := strings.Join(counts[1:], "") == "0000"
		if m := verifyChanges.FindStringSubmatch(lines[i]); m != nil {
			archives++
			v.changes = v.changes && clean && m[1] == m[2] && m[1] != "0"
			continue
		}
		m := verifyBackup.FindStringSubmatch(lines[i])
		if m == nil {
			return v
		}
		if _, twice := v.backups[m[1]]; twice {
			return v
		}
		v.backups[m[1]] = clean && m[2] == "valid" && m[3] == m[4] && m[3] != "0"
	}
	v.changes = v.changes && archives == 1
	v.understood = status == "ok" || status == "error"
	return v
}

// proves tells if these backups are correct, and all change files too. A
// different backup can be damaged, but it must explain a bad status.
func (v Verified) proves(labels ...string) bool {
	if !v.understood || !v.changes || len(labels) == 0 {
		return false
	}
	damaged := len(v.backups)
	for _, good := range v.backups {
		if good {
			damaged--
		}
	}
	if (v.status == "ok") != (damaged == 0) {
		return false
	}
	for _, label := range labels {
		if !v.backups[label] || v.unlisted[label] {
			return false
		}
	}
	return true
}

// Damaged tells if the tool found an error in a backup.
func (v Verified) Damaged(label string) bool {
	good, known := v.backups[label]
	return v.understood && known && (!good || !v.changes)
}
