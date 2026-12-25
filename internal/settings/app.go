package settings

import "strings"

// AppID is the variable that has the ID of the app on Magic Containers.
const AppID = "BUNNYNET_MC_APPID"

// App returns the ID of the app from the platform, or nothing if there is not
// exactly one correct value. No other name replaces it.
//
// It is not a proof: the image cannot tell if the platform or a person set the
// variable. It also names only the app, and not one instance or one volume.
func App(environ []string) (id string) {
	for _, line := range environ {
		name, value, _ := strings.Cut(line, "=")
		if name != AppID {
			continue
		}
		if id != "" || !namePattern.MatchString(value) {
			return ""
		}
		id = value
	}
	return id
}
