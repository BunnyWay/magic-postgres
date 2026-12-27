// Package crash ends Postgres in a container like a crash, and shows how it ended. A tool runs
// the scripts.
package crash

import (
	"errors"
	"regexp"
)

// SystemID is the form of the ID of a database.
var SystemID = regexp.MustCompile(`^[1-9][0-9]{0,19}\z`)

// Head finds the main program. PID 1 is tini, and has exactly one child of
// root with this name. An extra start from a console has a different parent.
const Head = `set -euo pipefail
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

// Script ends the database with this system ID. Send it one time only. After a
// lost answer, only EndScript tells what happened. A second one fails, although the
// frozen main program keeps the ended Postgres in the list of the processes.
func Script(id string) (string, error) {
	if !SystemID.MatchString(id) {
		return "", errors.New("the system ID of the disposable database is necessary")
	}
	return Head + `[[ $(control 'Database system identifier') == ` + id + ` ]]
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

// EndLines come last in a look, because the list of the processes must be the newest fact.
const EndLines = `echo "cluster=$(control 'Database cluster state' | tr ' ' _)"
echo "supervisor=$(state "$keeper")"
echo "alive=$(alive)"
`

// EndScript changes nothing, and needs no S3. Problems judges its three values.
const EndScript = Head + EndLines

// RestartScript ends the frozen main program after Script, so the container ends, and
// the platform starts it again on the same volume. It never ends a program that works, so
// it can repeat.
const RestartScript = Head + `[[ $(state "$keeper") == T ]]
kill -KILL "$keeper"
`

// Problems returns all reasons why the values of EndScript show no crash that still lasts.
func Problems(cluster, supervisor string, alive int) (problems []string) {
	if cluster != "in_production" {
		problems = append(problems, "the files of the database do not show an abrupt end, but the state "+cluster)
	}
	if supervisor != "T" {
		problems = append(problems, "the main program is not frozen, so it can upload changes or start Postgres again")
	}
	if alive != 0 {
		problems = append(problems, "processes of Postgres still run")
	}
	return problems
}
