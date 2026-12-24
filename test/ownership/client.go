package ownership

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BunnyWay/magic-postgres/test/s3"
)

const (
	// MaxBody is the largest object that a client reads or writes.
	MaxBody = 1024
	// maxListAnswer is the largest answer to a list.
	maxListAnswer = 64 << 10
)

// ErrLiveDisabled is the answer to each endpoint that is not on this computer.
// Stage 5A has no switch for it. See README.md.
var ErrLiveDisabled = errors.New("ownership: the endpoint must be http://<loopback IP>:<port>, because live tests are disabled")

// Config selects one zone.
type Config struct {
	Endpoint, Region, Zone string
	Key                    Secret
}

// Client signs its requests with the AWS signature, version 4.
type Client struct {
	config Config
	http   *http.Client
}

var _ Store = (*Client)(nil)

// NewClient returns a client with its own connections.
func NewClient(c Config) (*Client, error) {
	if !local(c.Endpoint) {
		return nil, ErrLiveDisabled
	}
	if c.Region == "" || c.Zone == "" || strings.ContainsAny(c.Region+c.Zone, "/?#% ") || c.Key.value() == "" {
		return nil, errors.New("ownership: the region, the zone, or the key is missing or not valid")
	}
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	return &Client{config: c, http: &http.Client{
		// No proxy. A new connection for each request also prevents the hidden
		// repeats of net/http.
		Transport: &http.Transport{
			DisableKeepAlives: true, DisableCompression: true,
			Protocols: &protocols, MaxResponseHeaderBytes: 16 << 10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// local accepts only an IP address, so that no name can lead somewhere else.
func local(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || endpoint != "http://"+u.Host {
		return false
	}
	address, err := netip.ParseAddrPort(u.Host)
	return err == nil && address.Addr().IsLoopback()
}

func (c *Client) Put(ctx context.Context, key string, body []byte, when Condition) Result {
	name, value, valid := when.Header()
	if !valid || len(body) > MaxBody {
		return Result{Outcome: NotSent}
	}
	r, _ := c.do(ctx, http.MethodPut, key, nil, body, name, value)
	if r.Outcome != Done {
		r.ETag = ""
	}
	return r
}

func (c *Client) Get(ctx context.Context, key string) Result {
	r, body := c.do(ctx, http.MethodGet, key, nil, nil, "", "")
	if r.Outcome == Done {
		r.Body = body
	}
	return r
}

func (c *Client) Delete(ctx context.Context, key string) Result {
	r, _ := c.do(ctx, http.MethodDelete, key, nil, nil, "", "")
	return r
}

func (c *Client) List(ctx context.Context, prefix, token string, limit int) Result {
	q := url.Values{"list-type": {"2"}, "prefix": {prefix}, "max-keys": {strconv.Itoa(limit)}}
	if token != "" {
		q.Set("continuation-token", token)
	}
	r, body := c.do(ctx, http.MethodGet, "", q, nil, "", "")
	if r.Outcome != Done {
		return r
	}
	var page struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		IsTruncated           string
		NextContinuationToken string
		Contents              []struct{ Key string }
	}
	err := xml.Unmarshal(body, &page)
	more := page.IsTruncated == "true"
	if err != nil || !more && page.IsTruncated != "false" || more && page.NextContinuationToken == "" {
		r.Outcome = Unknown
		return r
	}
	for _, o := range page.Contents {
		r.Keys = append(r.Keys, o.Key)
	}
	if more {
		r.Next = page.NextContinuationToken
	}
	return r
}

// do sends one request. Each problem gives Unknown, because the server can
// have the request already.
func (c *Client) do(ctx context.Context, method, key string, q url.Values, body []byte, name, value string) (Result, []byte) {
	address := c.config.Endpoint + "/" + c.config.Zone + "/" + key
	if q != nil {
		address += "?" + strings.ReplaceAll(q.Encode(), "+", "%20")
	}
	var sent, answered atomic.Pointer[time.Time]
	now := func(p *atomic.Pointer[time.Time]) { t := time.Now(); p.Store(&t) }
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:              func(httptrace.GotConnInfo) { now(&sent) },
		GotFirstResponseByte: func() { now(&answered) },
	})
	r, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(body))
	if err != nil {
		return Result{Outcome: NotSent}, nil
	}
	if name != "" {
		r.Header.Set(name, value)
	}
	s3.Sign(r, body, c.config.Zone, c.config.Key.value(), c.config.Region)
	answer, err := c.http.Do(r)
	if err != nil {
		return Result{}, nil
	}
	defer answer.Body.Close()
	limit := MaxBody
	if q != nil {
		limit = maxListAnswer
	}
	data, err := io.ReadAll(io.LimitReader(answer.Body, int64(limit)+1))
	if err != nil || len(data) > limit {
		return Result{}, nil
	}
	out := Result{Outcome: outcome(method, answer.StatusCode, data), Status: answer.StatusCode, ETag: answer.Header.Get("ETag")}
	if s, a := sent.Load(), answered.Load(); s != nil && a != nil {
		out.Sent, out.Answered = *s, *a
	}
	return out, data
}

func outcome(method string, status int, body []byte) Outcome {
	var refusal struct {
		XMLName xml.Name `xml:"Error"`
		Code    string
	}
	// Without a valid body, the code is empty.
	_ = xml.Unmarshal(body, &refusal)
	switch {
	case status == http.StatusOK, status == http.StatusNoContent && method == http.MethodDelete:
		return Done
	case status == http.StatusPreconditionFailed:
		return PreconditionFailed
	case status == http.StatusConflict && refusal.Code == "ConditionalRequestConflict":
		return Conflict
	case status == http.StatusNotFound && refusal.Code == "NoSuchKey":
		return Missing
	case status == http.StatusNotImplemented, status == http.StatusBadRequest && refusal.Code == "NotImplemented":
		return Unsupported
	}
	return Unknown
}
