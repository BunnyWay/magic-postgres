package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// Receipts is the record of the restores of the own place. It is next to the
// folder of the backup tool.
type Receipts struct{ own *Source }

// Receipts returns the record of the own place. Call Look of the service first.
func (s *Service) Receipts() Receipts {
	return Receipts{&Source{service: s, config: s.config, tool: s.tool}}
}

// Place returns the own place.
func (r Receipts) Place() restore.Place { return r.own.Place() }

// Read returns fs.ErrNotExist only if a complete list of the folder does not
// have the record. It waits while S3 does not answer.
func (r Receipts) Read(ctx context.Context) (content []byte, err error) {
	folder, name := filepath.Split(r.Place().Receipt())
	at := "--repo1-path=" + strings.TrimSuffix(folder, "/")
	return content, r.own.wait(ctx, func() error {
		list := r.own.run(ctx, "repo-ls", "--output=json", at)
		there, err := listed(list, name)
		switch {
		case err != nil:
			return err
		case !there:
			return fs.ErrNotExist
		}
		// The record has no secret, and is not encrypted.
		o := r.own.run(ctx, "repo-get", "--raw", at, name)
		if o.failed() {
			return fmt.Errorf("the backup tool cannot read the record: exit %d", o.Exit)
		}
		content = o.Stdout
		return nil
	})
}

const (
	// putLimit is how long one write can take, with all tries. After it, the
	// answer of the owner is too old.
	putLimit = time.Minute
	putPause = 2 * time.Second
)

// Write replaces the record. After an error, nobody knows if S3 has it.
func (r Receipts) Write(ctx context.Context, content []byte) error {
	return r.own.config.put(ctx, r.Place().Receipt(), content, putLimit, putPause)
}

// listed tells if a file is in the list of one folder, also if it is empty.
func listed(o Output, name string) (bool, error) {
	if o.failed() {
		return false, errAnswer
	}
	var entries map[string]*struct{ Type string }
	if err := json.Unmarshal(o.Stdout, &entries); err != nil || entries == nil {
		return false, errAnswer
	}
	for _, e := range entries {
		if e == nil || e.Type == "" {
			return false, errAnswer
		}
	}
	return entries[name] != nil, nil
}

// put writes one small file to the bucket. The backup tool cannot do this. It
// tries again while S3 does not answer, until the limit.
func (c Config) put(ctx context.Context, path string, content []byte, limit, pause time.Duration) error {
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	if c.CAFile != "" {
		ca, err := os.ReadFile(c.CAFile)
		if err != nil {
			return err
		}
		transport.TLSClientConfig.RootCAs = x509.NewCertPool()
		transport.TLSClientConfig.RootCAs.AppendCertsFromPEM(ca)
	}
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		// The names of the zone and of the path need no escape: see check.
		r, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://"+c.Endpoint+"/"+c.Bucket+path, bytes.NewReader(content))
		if err != nil {
			return err
		}
		signRequest(r, content, c.Bucket, string(c.SecretKey), c.Region, time.Now())
		answer, err := client.Do(r)
		if err == nil {
			answer.Body.Close()
			switch code := answer.StatusCode; {
			case code == http.StatusOK:
				return nil
			case code == http.StatusUnauthorized || code == http.StatusForbidden:
				return errors.New(FailureDenied.String())
			case code != http.StatusRequestTimeout && code != http.StatusTooManyRequests && code < 500:
				return fmt.Errorf("S3 gives the status %d", code)
			}
		}
		select {
		case <-ctx.Done():
			return errors.Join(errors.New(FailureTemporary.String()), err)
		case <-time.After(pause):
		}
	}
}

// signRequest adds the signature of S3, version 4, for all headers. The path
// and the query must need no escape.
func signRequest(r *http.Request, content []byte, access, key, region string, now time.Time) {
	hash := func(b []byte) string {
		sum := sha256.Sum256(b)
		return hex.EncodeToString(sum[:])
	}
	mac := func(key []byte, text string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(text))
		return h.Sum(nil)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	r.Header.Set("X-Amz-Date", stamp)
	r.Header.Set("X-Amz-Content-Sha256", hash(content))
	headers := map[string]string{"host": r.URL.Host}
	for name := range r.Header {
		headers[strings.ToLower(name)] = r.Header.Get(name)
	}
	names := slices.Sorted(maps.Keys(headers))
	var lines strings.Builder
	for _, name := range names {
		lines.WriteString(name + ":" + headers[name] + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{r.Method, r.URL.Path, "", lines.String(), signed, hash(content)}, "\n")
	scope := []string{stamp[:8], region, "s3", "aws4_request"}
	secret := []byte("AWS4" + key)
	for _, part := range scope {
		secret = mac(secret, part)
	}
	place := strings.Join(scope, "/")
	signature := mac(secret, "AWS4-HMAC-SHA256\n"+stamp+"\n"+place+"\n"+hash([]byte(canonical)))
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+access+"/"+place+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(signature))
}
