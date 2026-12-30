package quickstart

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
)

const (
	SecretName   = "secret-name"
	passwordName = "SECRET_POSTGRES_PASSWORD"
	refusalLog   = "limit=100"
)

// Keep the name first for the deploy guard. Never expose this app through a public endpoint.
func omitPassword(env, config string) error {
	var file struct {
		Version string `json:"version"`
		App     struct {
			Name       string                               `json:"name"`
			Containers map[string]map[string]jsontext.Value `json:"containers"`
			Regions    []string                             `json:"regions"`
			Scaling    jsontext.Value                       `json:"scaling"`
		} `json:"app"`
	}
	text, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, &file); err != nil {
		return err
	}
	delete(file.App.Containers["db"], "endpoints")
	text, err = json.Marshal(file)
	if err != nil {
		return err
	}
	return errors.Join(os.WriteFile(config, text, 0o600), os.Remove(env))
}

func (p *person) refused(ctx context.Context, x *Resource) error {
	s := p.session()
	if _, err := s.NoEndpoint(ctx, &x.Resource); err != nil {
		return err
	}
	x.Address = "none"
	if err := p.Save(); err != nil {
		return err
	}
	// Read the whole log of this new app. A search for MP105 alone can hide a start or a password.
	err := s.Several(ctx, p.Time.Ready, "refusal with MP105", func() error {
		out, err := s.ReadLog(ctx, &x.Resource, refusalLog)
		if err != nil {
			return err
		}
		var leak, started, exited bool
		if err := applog.Texts(out, func(line string) {
			leak = leak || strings.Contains(line, passwordName) || strings.Contains(line, "postgres://")
			started = started || strings.Contains(line, "database system is ready to accept connections")
			exited = exited || strings.Contains(line, "Received 'die' event with exit code 1 for pod ")
		}); err != nil {
			return err
		}
		if leak {
			return base.Stop("the log shows a password")
		}
		if started {
			return base.Stop("PostgreSQL accepts connections")
		}
		for _, code := range []string{"MP201", "MP202", "MP601"} {
			hits, err := applog.Codes(out, code)
			if err != nil {
				return err
			}
			if hits[code] != 0 {
				return base.Stop("the log shows " + code)
			}
		}
		hits, err := applog.Codes(out, applog.AnyRefusal)
		if err != nil {
			return err
		}
		if hits["MP105"] == 0 || !exited {
			return platform.Plain("the log must show REFUSED MP105 and exit code 1")
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.app.Refusal = "MP105"
	p.app.Proofs = append(p.app.Proofs, "The image exits with code 1. The log shows no database creation, start or password.")
	return nil
}
