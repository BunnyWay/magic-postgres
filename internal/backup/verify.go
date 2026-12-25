package backup

import (
	"fmt"
	"regexp"
	"slices"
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
	// unread is true if the tool could not read its own lists in S3.
	unread bool
	status string
	// changes is the problem of the change files. It is empty if all are correct.
	changes string
	// backups maps each label to its problem. It is empty if all files are correct.
	backups map[string]string
	// unlisted are folders that the tool does not count as backups.
	unlisted map[string]bool
}

var (
	verifyChanges  = regexp.MustCompile(`^  archiveId: [0-9]+-[0-9]+, total WAL checked: ([0-9]+), total valid WAL: ([0-9]+)$`)
	verifyBackup   = regexp.MustCompile(`^  backup: ([0-9A-Z_-]+), status: ([a-z -]+), total files checked: ([0-9]+), total valid files: ([0-9]+)$`)
	verifyGone     = regexp.MustCompile(`^  backup: [0-9A-Z_-]+, status: manifest missing, total files checked: 0, total valid files: 0$`)
	verifyUnlisted = regexp.MustCompile(`^WARN: backup '([0-9A-Z_-]+)' found in the repository but not in backup\.info$`)
	verifyUnread   = regexp.MustCompile(`^  No usable (backup|archive)\.info file$`)
	verifyCounts   = regexp.MustCompile(`^    missing: ([0-9]+), checksum invalid: ([0-9]+), size invalid: ([0-9]+), other: ([0-9]+)$`)
)

// verifyStatus are the known states of a backup. A different text of the tool must
// not go to the log.
var verifyStatus = []string{"valid", "invalid", "manifest missing", "manifest invalid", "in-progress"}

// errorsOf describes the four counts of files with an error.
func errorsOf(counts []string) string {
	return fmt.Sprintf("missing %s, wrong checksum %s, wrong size %s, other %s", counts[1], counts[2], counts[3], counts[4])
}

// ParseVerify reads the answer. A part that it does not know proves nothing.
func ParseVerify(o Output) Verified {
	v := Verified{backups: map[string]string{}, unlisted: map[string]bool{}}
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
	// With only one unread list, the answer has 3 lines.
	if o.failed() || len(lines) < 3 || lines[0] != "stanza: "+Stanza {
		return v
	}
	status, ok := strings.CutPrefix(lines[1], "status: ")
	if !ok {
		return v
	}
	v.status = status
	archives := 0
	for i := 2; i < len(lines); i += 2 {
		// Bunny S3 keeps the empty folder of a deleted backup. This line has no
		// counts after it. It proves nothing, and it is not an error.
		if verifyGone.MatchString(lines[i]) {
			i--
			continue
		}
		if verifyUnread.MatchString(lines[i]) {
			v.unread = true
			return v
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
			if !clean || m[1] != m[2] || m[1] == "0" {
				v.changes = fmt.Sprintf("the change files have an error: %s of %s are correct, %s", m[2], m[1], errorsOf(counts))
			}
			continue
		}
		m := verifyBackup.FindStringSubmatch(lines[i])
		if m == nil {
			return v
		}
		if _, twice := v.backups[m[1]]; twice {
			return v
		}
		v.backups[m[1]] = ""
		if !clean || m[2] != "valid" || m[3] != m[4] || m[3] == "0" {
			state := "not known"
			if slices.Contains(verifyStatus, m[2]) {
				state = m[2]
			}
			v.backups[m[1]] = fmt.Sprintf("the backup %s has an error: status %s, %s of %s files are correct, %s", m[1], state, m[4], m[3], errorsOf(counts))
		}
	}
	if archives != 1 && v.changes == "" {
		v.changes = fmt.Sprintf("the change files have an error: the check found %d folders for them, and not 1", archives)
	}
	v.understood = status == "ok" || status == "error"
	return v
}

// proves tells if these backups are correct, and all change files too. A
// different backup can be damaged, but it must explain a bad status.
func (v Verified) proves(labels ...string) bool { return v.problem(labels...) == "" }

// problem is the reason why there is no proof for these backups, and empty for a
// proof. It never has a text of the tool.
func (v Verified) problem(labels ...string) string {
	switch {
	case v.unread:
		return "the tool could not read the list of backups or of change files"
	case !v.understood || len(labels) == 0:
		return notUnderstood
	case v.changes != "":
		return v.changes
	}
	for _, label := range labels {
		problem, known := v.backups[label]
		switch {
		case !known:
			return "the check did not include the backup " + label
		case v.unlisted[label]:
			return "the backup " + label + " is not in the list of the tool"
		case problem != "":
			return problem
		}
	}
	damaged := 0
	for _, problem := range v.backups {
		if problem != "" {
			damaged++
		}
	}
	if (v.status == "ok") != (damaged == 0) {
		return notUnderstood
	}
	return ""
}

const notUnderstood = "the image does not understand the answer"

// Damaged tells if the tool found an error in a backup.
func (v Verified) Damaged(label string) bool {
	problem, known := v.backups[label]
	return v.understood && known && (problem != "" || v.changes != "")
}
