package retention

// Live is what TestLive writes for the command "retention run". It has no secret.
type Live struct {
	Fixture string `json:"fixture"`
	// Image is the ID of the image with the backup tool and Postgres.
	Image string `json:"image"`
	// GateRefuses is true after the gate refused to delete a kept file, and the file was
	// still in the zone.
	GateRefuses bool    `json:"gate_refuses_kept_file"`
	Lists       Lists   `json:"lists_after_deletion"`
	Points      []Point `json:"points"`
	// Trouble is from Zone.Trouble, which tells what it cannot see.
	Trouble []string `json:"trouble"`
}

// Lists has the lists directly after a deletion of many files. Stale ones still had a
// deleted file. Markers is how many had the marker of the empty folder.
type Lists struct {
	Total   int `json:"total"`
	Stale   int `json:"stale"`
	Markers int `json:"markers"`
}

// Point is one interrupted deletion, from the upload to the empty zone.
type Point struct {
	Name string `json:"name"`
	// Kept is the number of files that must stay the same. Old is the number of old files
	// before the death, after it, and after the next deletion.
	Kept int    `json:"kept"`
	Old  [3]int `json:"old"`
	// Requests has the requests to delete before the death, and of the next deletion.
	Requests [2]int `json:"delete_requests"`
	// Next is what the product says about the next deletion.
	Next string `json:"next_deletion"`
	// Restored has each moment with its correct rows: three after the death, and three
	// after the next deletion.
	Restored []string `json:"restored"`
	// Passed is true only after the empty zone.
	Passed bool `json:"passed"`
}
