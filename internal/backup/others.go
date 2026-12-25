package backup

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"time"
)

// othersLimit is how long the image looks for other places. The answer is only a
// help, so a slow S3 must not delay a new database for long.
const othersLimit = 30 * time.Second

// Others lists the backup IDs of the other places in the zone. It looks one
// time, and changes nothing. It does not know if a place has a good backup. Call
// Look first.
func (s *Service) Others(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, othersLimit)
	defer cancel()
	all := path.Dir(path.Dir(s.config.Root()))
	return others(s.tool.Run(ctx, "repo-ls", "--output=json", answerTimeout, "--repo1-path="+all), s.config.Name)
}

// others reads the list of one folder. A name that cannot be a backup ID is not
// from the image, and must not go to the log.
func others(o Output, own string) (ids []string, err error) {
	if o.failed() {
		return nil, errAnswer
	}
	var entries map[string]*struct{ Type string }
	if err := json.Unmarshal(o.Stdout, &entries); err != nil || entries == nil {
		return nil, errAnswer
	}
	for name, e := range entries {
		if e == nil {
			return nil, errAnswer
		}
		if e.Type == "path" && name != own && namePattern.MatchString(name) {
			ids = append(ids, name)
		}
	}
	slices.Sort(ids)
	return ids, nil
}
