package settings

import "strings"

// AppID is the variable that has the ID of the app on Magic Containers.
const AppID = "BUNNYNET_MC_APPID"

// App returns the ID of the app from the platform, or nothing if there is not
// exactly one correct value. No other name replaces it.
//
// It is not a proof: the image cannot tell if the platform or a person set the
// variable. It also names only the app, and not one instance or one volume.
func App(environ []string) string {
	id := platform(environ, AppID)
	if !namePattern.MatchString(id) {
		return ""
	}
	return id
}

// platform returns a variable of the platform, or nothing if it is not there
// exactly one time.
func platform(environ []string, name string) (value string) {
	found := false
	for _, line := range environ {
		if n, v, _ := strings.Cut(line, "="); n == name {
			if found {
				return ""
			}
			value, found = v, true
		}
	}
	return value
}
