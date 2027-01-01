package replica

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/quickstart/guidecmd"
)

const (
	primaryDir = "cd ~/my-db && "
	replicaDir = "cd ~/my-db-replica && "
	files      = "mkdir -m 700 ~/my-db-replica && cd ~/my-db-replica &&\n" +
		"mkdir .bunny && echo '{}' > .bunny/app.json &&\n" +
		"(umask 077 && p=$(openssl rand -hex 24) &&\n" +
		"echo \"SECRET_REPLICA_PASSWORD=$p\" > .env &&\n" +
		"echo \"REPLICA_PASSWORD=$p\" > changed.env)"
)

// Check the guide before the first reservation. Never run shell code from the guide.
func checkGuide(repo string) (string, error) {
	text, sum, err := guidecmd.Replica(repo)
	if err != nil {
		return "", err
	}
	const (
		deployment = "3. Deploy the replica"
		connect    = "6. Connect the readers"
		permit     = "Permit the address of the replica"
	)
	rest := text
	for _, part := range []struct {
		section string
		shapes  []string
	}{
		{"1. Prepare the password and the folder", []string{files, primaryDir + commands[endpoints]}},
		{"2. Set the password on the primary", []string{primaryDir + commands[password]}},
		{deployment, []string{strings.TrimSpace(replicaDir) + "\n" + guidecmd.SecretCheck, replicaDir + commands[deploy]}},
		{"4. Wait for the copy", []string{commands[status]}},
		{connect, []string{replicaDir + commands[certificate], replicaDir + commands[endpoints], commands[reader]}},
		{permit, []string{commands[address], primaryDir + strings.Replace(commands[allow], "*", "'203.0.113.7,203.0.113.20'", 1)}},
	} {
		body, err := guidecmd.Find(text, guidecmd.ReplicaFile, part.section)
		if err != nil {
			return "", err
		}
		var found bool
		if _, rest, found = strings.Cut(rest, body); !found {
			return "", fmt.Errorf("%s is out of order in %s", part.section, guidecmd.ReplicaFile)
		}
		switch part.section {
		case deployment:
			if !sameSettings(body) {
				return "", platform.Plain("the replica guide needs the bunny.jsonc of the deployment before its commands")
			}
		case connect:
			// The endpoint command is inline in step 3.
			body = strings.Replace(body, "`"+part.shapes[1]+"`", "\n```sh\n"+part.shapes[1]+"\n```\n", 1)
		case permit:
			// The unlabelled block shows the refusal from PostgreSQL.
			body = refusalExample.ReplaceAllString(body, "")
		}
		if _, err := guidecmd.Commands(body, guidecmd.ReplicaFile, part.section, part.shapes, part.section == deployment); err != nil {
			return "", fmt.Errorf("%s: check the commands in %q", guidecmd.ReplicaFile, part.section)
		}
	}
	return sum, nil
}

var (
	refusalExample = regexp.MustCompile("(?m)^ +```\n +no pg_hba.conf entry for replication connection from host [^\n]+\n +```$")
	exampleImage   = regexp.MustCompile(`^` + regexp.QuoteMeta(platform.PublicRepository) + `:[0-9]+\.[0-9]+-v[0-9]+$`)
)

// Use the same settings as deploy. The live list supplies the region, pinned image and registry.
func sameSettings(body string) bool {
	blocks := guidecmd.ConfigBlock.FindAllStringSubmatch(body, -1)
	if len(blocks) != 1 || strings.Index(body, "```") != strings.Index(body, blocks[0][0]) {
		return false
	}
	var example struct {
		App struct {
			Regions    []platform.Place `json:"regions"`
			Containers map[string]struct {
				Image string `json:"image"`
			} `json:"containers"`
		} `json:"app"`
	}
	got := jsontext.Value(blocks[0][1])
	if json.Unmarshal(got, &example) != nil || len(example.App.Regions) != 1 {
		return false
	}
	c := Config{Region: example.App.Regions[0], Image: example.App.Containers["db"].Image}
	if !exampleImage.MatchString(c.Image) {
		return false
	}
	env, secrets := replicaEnv("PRIMARY_ADDRESS", "")
	settings, err := c.settings("my-db-replica", env, secrets)
	want := jsontext.Value(settings)
	return err == nil && want.Canonicalize() == nil && got.Canonicalize() == nil && bytes.Equal(want, got)
}
