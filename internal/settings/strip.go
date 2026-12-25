package settings

import (
	"slices"
	"strings"
)

// Strip removes all our settings from an environment, because each database
// administrator can read the environment of Postgres. A misspelled name can have
// a secret too. It also removes the names of the official image and of the
// Postgres clients.
func Strip(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(line string) bool {
		name, _, _ := strings.Cut(line, "=")
		_, wrong := misspelled(name)
		return known(name) || wrong || strings.HasPrefix(name, "POSTGRES_") || strings.HasPrefix(name, "PG")
	})
}

// notReady are settings that this version checks, but does not use. TLSDomain
// works only with ACMEDirectory.
var notReady = []string{
	BackupDays, AutoRestore, RestoreFrom, RestoreTo, RestoreApproval,
	TLSDomain,
}

// NotReady lists the settings of the customer that have no effect yet.
func (v Values) NotReady() (names []string) {
	for _, name := range notReady {
		if name == TLSDomain && v.IsSet(ACMEDirectory) {
			continue
		}
		if v.IsSet(name) {
			names = append(names, name)
		}
	}
	return names
}

// official are options of the official image that this image does not follow.
// Some of them open the database without a password.
var official = []string{"POSTGRES_HOST_AUTH_METHOD", "POSTGRES_INITDB_ARGS", "POSTGRES_INITDB_WALDIR"}

// Ignored lists the options of the official image that have no effect.
func Ignored(environ []string) (names []string) {
	for _, line := range environ {
		name, value, _ := strings.Cut(line, "=")
		if value != "" && slices.Contains(official, name) {
			names = append(names, name)
		}
	}
	return names
}
