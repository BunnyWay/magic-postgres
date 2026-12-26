// Package s3 is a stand-in for Bunny S3, with failures on request.
//
// It behaves like Bunny S3, and not like Amazon S3:
//
//   - Several conditional writes that arrive together all succeed. A
//     conditional write that arrives later fails correctly.
//   - A folder stays in the list after its last object is deleted, also after the
//     deletion of a folder in it. With a delimiter, it is only a common prefix.
//   - A list without a delimiter also has the markers of folders with objects,
//     but no list has the one of a folder that is the prefix, with objects or empty.
//   - The answer of a list has no XML namespace.
//   - The access key is the name of the zone. A second, read-only key exists.
//   - An operation that Bunny S3 does not have gives "501 NotImplemented".
//
// It supports only what the backup tool and the image need. Everything else
// also gives 501, so that a test never passes because of a wrong guess.
package s3

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"maps"
	"math/big"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Region is the name of the region in the request signatures.
const Region = "de"

// raceWindow is the time in which conditional writes do not see each other.
const raceWindow = 30 * time.Millisecond

// Server is one storage region with one zone.
type Server struct {
	Zone string
	// Port is open on all addresses, so that containers can connect.
	Port int
	// CA is the certificate that a client must trust, in PEM format.
	CA []byte

	http *http.Server

	mu          sync.Mutex
	key         string
	readOnlyKey string
	objects     map[string]object
	uploads     map[string]*upload
	nextUpload  int
	faults      []*Fault
}

type object struct {
	data     []byte
	etag     string
	modified time.Time
}

type upload struct {
	key   string
	parts map[int]object
}

// Start opens the stand-in on a free port, with TLS.
func Start(zone, key, readOnlyKey string) (*Server, error) {
	return StartAt(":0", zone, key, readOnlyKey)
}

// StartAt starts the stand-in at a fixed address, for example ":9000".
func StartAt(address, zone, key, readOnlyKey string) (*Server, error) {
	cert, ca, err := certificate()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	s := &Server{
		Zone: zone, Port: listener.Addr().(*net.TCPAddr).Port, CA: ca,
		key: key, readOnlyKey: readOnlyKey,
		objects: map[string]object{}, uploads: map[string]*upload{},
	}
	s.http = &http.Server{
		Handler:   s,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}},
		// HTTP/1.1 only, as Bunny S3 clients see it. A cut request then cuts
		// the full connection.
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){},
		// Cut connections are normal here.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go s.http.ServeTLS(listener, "", "")
	return s, nil
}

// Close stops the stand-in and cuts all connections.
func (s *Server) Close() { s.http.Close() }

// SetKey changes the key of the zone. The old key stops working.
func (s *Server) SetKey(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = key
}

// Objects returns the ETag of each object. Two equal results mean that nobody
// changed the zone.
func (s *Server) Objects() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for key, o := range s.objects {
		out[key] = o.etag
	}
	return out
}

// Read returns the content of an object.
func (s *Server) Read(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[key]
	return o.data, ok
}

// Write puts an object into the zone directly, for example to damage a backup.
func (s *Server) Write(key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put(key, newObject(data))
}

// Delete removes an object from the zone directly.
func (s *Server) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(key)
}

func newObject(data []byte) object {
	sum := md5.Sum(data)
	return object{data: data, etag: `"` + hex.EncodeToString(sum[:]) + `"`, modified: time.Now().UTC()}
}

// put stores an object. The folder is no longer empty, so its marker goes.
func (s *Server) put(key string, o object) {
	s.objects[key] = o
	for folder := parent(key); folder != ""; folder = parent(folder) {
		delete(s.objects, folder)
	}
}

// remove deletes an object. If its folder is then empty, a marker stays: an
// object without content and with a "/" at the end of its name.
func (s *Server) remove(key string) {
	if _, ok := s.objects[key]; !ok {
		return
	}
	delete(s.objects, key)
	folder := parent(key)
	if folder == "" {
		return
	}
	for other := range s.objects {
		if strings.HasPrefix(other, folder) {
			return
		}
	}
	s.objects[folder] = newObject(nil)
}

// parent returns the folder of a key with a "/" at the end, or "".
func parent(key string) string {
	return key[:strings.LastIndex(strings.TrimSuffix(key, "/"), "/")+1]
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.applyFaults(w, r) {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	readOnly, code := s.authenticate(r, body)
	if code != "" {
		fail(w, http.StatusForbidden, code)
		return
	}
	zone, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if zone != s.Zone {
		fail(w, http.StatusForbidden, "AccessDenied")
		return
	}
	if readOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
		fail(w, http.StatusForbidden, "AccessDenied")
		return
	}

	q := r.URL.Query()
	allowed := func(names ...string) bool {
		for name := range q {
			known := false
			for _, n := range names {
				known = known || n == name
			}
			if !known {
				return false
			}
		}
		return true
	}
	switch {
	case key == "" && r.Method == http.MethodGet && q.Get("list-type") == "2" &&
		allowed("list-type", "prefix", "delimiter", "max-keys", "continuation-token", "start-after"):
		s.list(w, r)
	case key == "" && r.Method == http.MethodPost && q.Has("delete") && allowed("delete"):
		s.deleteMany(w, r, body)
	case key == "":
		fail(w, http.StatusNotImplemented, "NotImplemented")
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && allowed():
		s.get(w, r, key)
	case r.Method == http.MethodPut && allowed():
		s.putObject(w, r, key, body)
	case r.Method == http.MethodDelete && allowed():
		s.Delete(key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && q.Has("uploads") && allowed("uploads"):
		s.startUpload(w, key)
	case r.Method == http.MethodPut && q.Has("partNumber") && allowed("partNumber", "uploadId"):
		s.putPart(w, r, key, body)
	case r.Method == http.MethodPost && q.Has("uploadId") && allowed("uploadId"):
		s.completeUpload(w, r, key, body)
	case r.Method == http.MethodDelete && q.Has("uploadId") && allowed("uploadId"):
		s.abortUpload(w, r, key)
	default:
		fail(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key string) {
	s.mu.Lock()
	o, ok := s.objects[key]
	s.mu.Unlock()
	if !ok {
		fail(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	w.Header().Set("ETag", o.etag)
	w.Header().Set("Content-Type", "binary/octet-stream")
	// ServeContent answers ranges and conditional reads.
	http.ServeContent(w, r, "", o.modified, bytes.NewReader(o.data))
}

func (s *Server) putObject(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	// The documentation lists If-Match only for reads. So it is an error here.
	if r.Header.Get("If-Match") != "" || r.Header.Get("x-amz-copy-source") != "" {
		fail(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	if !digestOK(r, body) {
		fail(w, http.StatusBadRequest, "BadDigest")
		return
	}
	switch r.Header.Get("If-None-Match") {
	case "":
	case "*":
		// The check and the write are separate steps, as on Bunny S3.
		s.mu.Lock()
		_, exists := s.objects[key]
		s.mu.Unlock()
		if exists {
			fail(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		time.Sleep(raceWindow)
	default:
		fail(w, http.StatusNotImplemented, "NotImplemented")
		return
	}
	o := newObject(body)
	s.mu.Lock()
	s.put(key, o)
	s.mu.Unlock()
	w.Header().Set("ETag", o.etag)
}

func digestOK(r *http.Request, body []byte) bool {
	if want := r.Header.Get("Content-MD5"); want != "" {
		sum := md5.Sum(body)
		if want != base64.StdEncoding.EncodeToString(sum[:]) {
			return false
		}
	}
	if want := r.Header.Get("x-amz-checksum-sha256"); want != "" {
		sum := sha256.Sum256(body)
		if want != base64.StdEncoding.EncodeToString(sum[:]) {
			return false
		}
	}
	return true
}

// listResult has no namespace, as on Bunny S3. It reads answers with and without one.
type listResult struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string
	Prefix                string
	Delimiter             string `xml:",omitempty"`
	MaxKeys               int
	KeyCount              int
	IsTruncated           bool
	NextContinuationToken string `xml:",omitempty"`
	Contents              []listEntry
	CommonPrefixes        []listPrefix
}

type listEntry struct {
	Key          string
	LastModified string
	ETag         string
	Size         int
	StorageClass string
}

type listPrefix struct{ Prefix string }

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			fail(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		limit = min(n, 1000)
	}
	after := q.Get("start-after")
	if token := q.Get("continuation-token"); token != "" {
		raw, err := base64.URLEncoding.DecodeString(token)
		if err != nil {
			fail(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		after = string(raw)
	}
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	out := listResult{Name: s.Zone, Prefix: prefix, Delimiter: delimiter, MaxKeys: limit}

	s.mu.Lock()
	defer s.mu.Unlock()
	listed := s.objects
	if delimiter == "" {
		listed = s.withFolders()
	}
	var keys []string
	for key := range listed {
		// Bunny leaves out the folder that is the prefix, also an empty one.
		if strings.HasPrefix(key, prefix) && (key != prefix || !strings.HasSuffix(key, "/")) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	last := ""
	for _, key := range keys {
		folder := ""
		if delimiter != "" {
			if i := strings.Index(key[len(prefix):], delimiter); i >= 0 {
				folder = key[:len(prefix)+i+len(delimiter)]
			}
		}
		// A folder counts as one entry, and pages can end after it.
		name := key
		if folder != "" {
			name = folder
		}
		if name <= after || name == last {
			continue
		}
		if out.KeyCount == limit {
			out.IsTruncated = true
			out.NextContinuationToken = base64.URLEncoding.EncodeToString([]byte(last))
			break
		}
		last = name
		out.KeyCount++
		if folder != "" {
			out.CommonPrefixes = append(out.CommonPrefixes, listPrefix{folder})
			continue
		}
		o := listed[key]
		out.Contents = append(out.Contents, listEntry{
			Key: key, ETag: o.etag, Size: len(o.data), StorageClass: "STANDARD",
			LastModified: o.modified.Format("2006-01-02T15:04:05.000Z"),
		})
	}
	reply(w, http.StatusOK, out)
}

// withFolders returns all objects, and a marker for each folder above them. Its
// time is the one of the oldest object, so that two lists of an unchanged zone are
// equal. The caller holds the lock.
func (s *Server) withFolders() map[string]object {
	all := maps.Clone(s.objects)
	for key, o := range s.objects {
		for folder := parent(key); folder != ""; folder = parent(folder) {
			if _, ok := s.objects[folder]; ok {
				continue
			}
			marker, ok := all[folder]
			if !ok {
				marker = newObject(nil)
			}
			if !ok || o.modified.Before(marker.modified) {
				marker.modified = o.modified
			}
			all[folder] = marker
		}
	}
	return all
}

func (s *Server) deleteMany(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Header.Get("Content-MD5") == "" && r.Header.Get("x-amz-checksum-sha256") == "" {
		fail(w, http.StatusBadRequest, "InvalidRequest")
		return
	}
	if !digestOK(r, body) {
		fail(w, http.StatusBadRequest, "BadDigest")
		return
	}
	var in struct {
		Quiet  bool
		Object []struct{ Key string }
	}
	if err := xml.Unmarshal(body, &in); err != nil || len(in.Object) == 0 || len(in.Object) > 1000 {
		fail(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	type deleted struct{ Key string }
	out := struct {
		XMLName xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ DeleteResult"`
		Deleted []deleted
	}{}
	var keys []string
	for _, o := range in.Object {
		keys = append(keys, o.Key)
		if !in.Quiet {
			out.Deleted = append(out.Deleted, deleted{o.Key})
		}
	}
	// The backup tool names a folder before its files. After that, Bunny does not
	// list the folder. So the files go first here.
	sort.Sort(sort.Reverse(sort.StringSlice(keys)))
	for _, key := range keys {
		s.Delete(key)
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) startUpload(w http.ResponseWriter, key string) {
	s.mu.Lock()
	s.nextUpload++
	id := "upload-" + strconv.Itoa(s.nextUpload)
	s.uploads[id] = &upload{key: key, parts: map[int]object{}}
	s.mu.Unlock()
	reply(w, http.StatusOK, struct {
		XMLName               xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ InitiateMultipartUploadResult"`
		Bucket, Key, UploadId string
	}{Bucket: s.Zone, Key: key, UploadId: id})
}

// open returns the upload of a request. The caller holds the lock.
func (s *Server) open(r *http.Request, key string) (string, *upload) {
	id := r.URL.Query().Get("uploadId")
	if u := s.uploads[id]; u != nil && u.key == key {
		return id, u
	}
	return "", nil
}

func (s *Server) putPart(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	number, err := strconv.Atoi(r.URL.Query().Get("partNumber"))
	if err != nil || number < 1 || number > 10000 {
		fail(w, http.StatusBadRequest, "InvalidArgument")
		return
	}
	if !digestOK(r, body) {
		fail(w, http.StatusBadRequest, "BadDigest")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, u := s.open(r, key)
	if u == nil {
		fail(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	u.parts[number] = newObject(body)
	w.Header().Set("ETag", u.parts[number].etag)
}

func (s *Server) completeUpload(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	var in struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	if err := xml.Unmarshal(body, &in); err != nil || len(in.Part) == 0 {
		fail(w, http.StatusBadRequest, "MalformedXML")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, u := s.open(r, key)
	if u == nil {
		fail(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	var data, sums []byte
	for _, p := range in.Part {
		part, ok := u.parts[p.PartNumber]
		if !ok || strings.Trim(p.ETag, `"`) != strings.Trim(part.etag, `"`) {
			fail(w, http.StatusBadRequest, "InvalidPart")
			return
		}
		data = append(data, part.data...)
		sum := md5.Sum(part.data)
		sums = append(sums, sum[:]...)
	}
	delete(s.uploads, id)
	total := md5.Sum(sums)
	o := newObject(data)
	o.etag = fmt.Sprintf(`"%s-%d"`, hex.EncodeToString(total[:]), len(in.Part))
	s.put(key, o)
	reply(w, http.StatusOK, struct {
		XMLName                     xml.Name `xml:"http://s3.amazonaws.com/doc/2006-03-01/ CompleteMultipartUploadResult"`
		Location, Bucket, Key, ETag string
	}{Location: "/" + s.Zone + "/" + key, Bucket: s.Zone, Key: key, ETag: o.etag})
}

func (s *Server) abortUpload(w http.ResponseWriter, r *http.Request, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, u := s.open(r, key)
	if u == nil {
		fail(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	delete(s.uploads, id)
	w.WriteHeader(http.StatusNoContent)
}

func fail(w http.ResponseWriter, status int, code string) {
	reply(w, status, struct {
		XMLName       xml.Name `xml:"Error"`
		Code, Message string
	}{Code: code, Message: "S3 stand-in: " + code})
}

func reply(w http.ResponseWriter, status int, body any) {
	text, err := xml.Marshal(body)
	if err != nil {
		panic(err)
	}
	text = append([]byte(xml.Header), text...)
	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	w.Write(text)
}

// certificate creates a self-signed certificate for this computer, for the name
// that containers use for it, and for the addresses of Bunny S3. A test sends one
// of these addresses here, so that the image has the same settings as on the
// platform.
func certificate() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "S3 stand-in"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		DNSNames: []string{"localhost", "host.docker.internal", "*.storage.bunnycdn.com"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
