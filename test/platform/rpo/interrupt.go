package rpo

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Freeze is the only accepted end of the source. It first stops the main program
// of the image with SIGSTOP, and then ends all processes of Postgres with SIGKILL.
// The main program cannot see the end, so the container does not end, and nothing
// starts Postgres again or uploads the last changes.
const Freeze = "freeze-and-kill"

// refused has the reason for each end that measures no crash.
var refused = map[string]string{
	"undeploy":   "it can be a clean stop, and the image then uploads all changes",
	"delete":     "it can be a clean stop, and the image then uploads all changes",
	"sigterm":    "it is a clean stop, and the image then uploads all changes",
	"kill-only":  "the container ends and starts again on the same volume, so no write is lost",
	"app-status": "the status of an app does not say how Postgres ended",
}

// Blockers is the missing work before a run on the platform. While one is left, no
// evidence from the platform can pass. Remove a line only with its proof.
var Blockers = []string{
	"The abrupt end: no command in the recorded help of the CLI ends one process, or promises an end without a clean stop. No record says that the platform supports SIGSTOP and SIGKILL through apps exec.",
	"The frozen container: nobody knows if the platform keeps it, or starts it again. A new start repairs the database and uploads the lost changes.",
	"The help of apps exec: nobody recorded it.",
	"The writer: nobody measured the time of one order through apps exec. A pause above 5 seconds makes the measurement invalid.",
	"The driver: no program creates and removes the two apps and the zone of this run.",
}

// scriptHead finds the main program. PID 1 is tini, and has exactly one child of
// root with this name. An extra start from a console has a different parent.
const scriptHead = `set -euo pipefail
one() { [[ $1 =~ ^[1-9][0-9]*$ ]]; }
owner=$(id -u postgres)
[[ $(cat /proc/1/comm) == tini ]]
keeper=$(pgrep -P 1 -u 0 -x magic-postgres)
one "$keeper"
control() { pg_controldata -D "$PGDATA" | sed -n "s/^$1: *//p"; }
state() { local t; t=$(<"/proc/$1/stat"); t=${t##*) }; echo "${t%% *}"; }
started() { local t; t=$(<"/proc/$1/stat"); read -ra t <<<"${t##*) }"; echo "${t[19]}"; }
alive() { local all; all=$(ps -eo uid=,state=); awk -v u="$owner" '$1 == u && $2 !~ /^Z/ { n++ } END { print n + 0 }' <<<"$all"; }
`

// CrashScript ends the database with this system ID. Send it one time only. After a
// lost answer, only LookScript tells what happened. A second one fails, although the
// frozen main program keeps the ended Postgres in the list of the processes.
func CrashScript(id string) (string, error) {
	if !systemID.MatchString(id) {
		return "", errors.New("the system ID of the disposable database is necessary")
	}
	return scriptHead + `[[ $(control 'Database system identifier') == ` + id + ` ]]
main=$(pgrep -P "$keeper" -u "$owner" -x postgres)
one "$main"
[[ $(state "$main") != Z && $(state "$keeper") != T ]]
kill -STOP "$keeper"
for ((i = 0; i < 100; i++)); do [[ $(state "$keeper") != T ]] || break; sleep 0.02; done
[[ $(state "$keeper") == T ]]
for ((i = 0; i < 100; i++)); do
  pkill -KILL -u "$owner" || true
  [[ $(alive) != 0 ]] || break
  sleep 0.02
done
[[ $(alive) == 0 ]]
echo killed=yes
`, nil
}

// LookScript changes nothing. It reads the end of the database from its files, and
// the newest change file from S3. The list of the processes comes last.
const LookScript = scriptHead + `s3=$(cd / && gosu postgres env -i "PATH=$PATH" ${SSL_CERT_FILE:+"SSL_CERT_FILE=$SSL_CERT_FILE"} pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main info --output=json |
  grep -oE '"max":"[0-9A-F]{24}"' | tail -n 1 | cut -d '"' -f 4)
echo "cluster=$(control 'Database cluster state' | tr ' ' _)"
echo "system_id=$(control 'Database system identifier')"
echo "checkpoint=$(control 'Latest checkpoint location')"
echo "s3_last=$s3"
echo "boot=$(started 1).$(started "$keeper")"
echo "supervisor=$(state "$keeper")"
echo "alive=$(alive)"
echo complete=yes
`

// Look is the output of LookScript. At is the time on the clock of the runner after
// the answer.
type Look struct {
	At         time.Time `json:"at"`
	Cluster    string    `json:"cluster"`
	SystemID   string    `json:"system_id"`
	Checkpoint string    `json:"checkpoint"`
	// S3Last is the newest change file in S3.
	S3Last string `json:"s3_last"`
	// Boot changes with each new start of the container or of the main program.
	Boot       string `json:"boot"`
	Supervisor string `json:"supervisor"`
	// Alive is how many processes the user postgres has.
	Alive int `json:"alive"`
}

var lookForms = map[string]*regexp.Regexp{
	"cluster":    regexp.MustCompile(`^[a-z_]{1,40}\z`),
	"system_id":  systemID,
	"checkpoint": regexp.MustCompile(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}\z`),
	"s3_last":    regexp.MustCompile(`^[0-9A-F]{24}\z`),
	"boot":       regexp.MustCompile(`^[0-9]{1,20}\.[0-9]{1,20}\z`),
	"supervisor": regexp.MustCompile(`^[A-Za-z]\z`),
	"alive":      regexp.MustCompile(`^[0-9]{1,5}\z`),
	"complete":   regexp.MustCompile(`^yes\z`),
}

// ParseLook reads a complete output. The error never shows the output.
func ParseLook(text string, at time.Time) (Look, error) {
	values, err := fields(text, func(name, value string) bool {
		form := lookForms[name]
		return form != nil && form.MatchString(value)
	})
	if err == nil && len(values) != len(lookForms) {
		err = errors.New("the look is not complete")
	}
	if err != nil {
		return Look{}, err
	}
	alive, _ := strconv.Atoi(values["alive"])
	return Look{At: at, Cluster: values["cluster"], SystemID: values["system_id"], Checkpoint: values["checkpoint"], S3Last: values["s3_last"],
		Boot: values["boot"], Supervisor: values["supervisor"], Alive: alive}, nil
}

// fields reads lines NAME=VALUE. Each name appears one time.
func fields(text string, known func(name, value string) bool) (map[string]string, error) {
	values := map[string]string{}
	for line := range strings.Lines(strings.ReplaceAll(text, "\r", "")) {
		name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if _, twice := values[name]; !ok || twice || !known(name, value) {
			return nil, errors.New("the output has an unknown line")
		}
		values[name] = value
	}
	return values, nil
}

// crashed returns all reasons why this look shows no crash that still lasts.
func (l Look) crashed() (problems []string) {
	if l.Cluster != "in_production" {
		problems = append(problems, "the files of the database do not show an abrupt end, but the state "+l.Cluster)
	}
	if l.Supervisor != "T" {
		problems = append(problems, "the main program is not frozen, so it can upload changes or start Postgres again")
	}
	if l.Alive != 0 {
		problems = append(problems, "processes of Postgres still run")
	}
	return problems
}

// same tells if nothing started and nothing arrived in S3 between two looks.
func (l Look) same(later Look) bool {
	later.At = l.At
	return l == later
}
