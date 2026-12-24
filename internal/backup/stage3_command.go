package backup

import "strings"

// Args returns the arguments of the backup tool. No secret goes here, because
// every process can read the arguments of the others.
//
// The environment must come from settings.Strip: a PGBACKREST_ variable is
// stronger than the file.
func Args(config string, command ...string) []string {
	return append([]string{"--config=" + config, "--stanza=" + Stanza}, command...)
}

// Region reads the region from an address of Bunny S3. It is empty for an
// unknown address, because a guess gives a wrong signature.
func Region(endpoint string) string {
	host, _, _ := strings.Cut(strings.ToLower(endpoint), ":")
	region, ok := strings.CutSuffix(host, "-s3.storage.bunnycdn.com")
	if !ok {
		return ""
	}
	return region
}
