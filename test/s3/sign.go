package s3

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// This file has both sides of the AWS signature, version 4: the check in the
// stand-in, and the signer that the tests use.

const algorithm = "AWS4-HMAC-SHA256"

// authenticate returns the error code of a request, or an empty string.
func (s *Server) authenticate(r *http.Request, body []byte) (readOnly bool, code string) {
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), algorithm+" ")
	if !ok {
		return false, "AccessDenied"
	}
	fields := map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		fields[name] = value
	}
	access, scope, _ := strings.Cut(fields["Credential"], "/")
	if access != s.Zone {
		return false, "AccessDenied"
	}
	sum := sha256.Sum256(body)
	hash := r.Header.Get("x-amz-content-sha256")
	if hash != "UNSIGNED-PAYLOAD" && hash != hex.EncodeToString(sum[:]) {
		return false, "SignatureDoesNotMatch"
	}
	s.mu.Lock()
	key, readOnlyKey := s.key, s.readOnlyKey
	s.mu.Unlock()
	names := strings.Split(fields["SignedHeaders"], ";")
	for _, k := range []string{key, readOnlyKey} {
		if k != "" && hmac.Equal([]byte(signature(r, names, scope, k)), []byte(fields["Signature"])) {
			return k == readOnlyKey, ""
		}
	}
	return false, "SignatureDoesNotMatch"
}

// Sign adds a signature to a request.
func Sign(r *http.Request, body []byte, zone, key, region string) {
	now := time.Now().UTC()
	sum := sha256.Sum256(body)
	r.Header.Set("x-amz-date", now.Format("20060102T150405Z"))
	r.Header.Set("x-amz-content-sha256", hex.EncodeToString(sum[:]))
	names := []string{"host"}
	for name := range r.Header {
		names = append(names, strings.ToLower(name))
	}
	sort.Strings(names)
	scope := now.Format("20060102") + "/" + region + "/s3/aws4_request"
	r.Header.Set("Authorization", algorithm+" Credential="+zone+"/"+scope+
		", SignedHeaders="+strings.Join(names, ";")+", Signature="+signature(r, names, scope, key))
}

func signature(r *http.Request, names []string, scope, key string) string {
	var headers strings.Builder
	for _, name := range names {
		value := strings.Join(r.Header.Values(name), ",")
		if name == "host" {
			value = r.Host
		}
		headers.WriteString(name + ":" + strings.Join(strings.Fields(value), " ") + "\n")
	}
	canonical := strings.Join([]string{
		r.Method, escape(r.URL.Path, true), query(r.URL.Query()), headers.String(),
		strings.Join(names, ";"), r.Header.Get("x-amz-content-sha256"),
	}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	text := strings.Join([]string{algorithm, r.Header.Get("x-amz-date"), scope, hex.EncodeToString(sum[:])}, "\n")

	secret := []byte("AWS4" + key)
	for _, part := range strings.Split(scope, "/") {
		secret = sign(secret, part)
	}
	return hex.EncodeToString(sign(secret, text))
}

func sign(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

func query(values url.Values) string {
	var parts []string
	for name, list := range values {
		for _, value := range list {
			parts = append(parts, escape(name, false)+"="+escape(value, false))
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

// escape encodes text by the rules of the signature.
func escape(text string, keepSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(text) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			strings.IndexByte("-._~", c) >= 0, keepSlash && c == '/':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}
