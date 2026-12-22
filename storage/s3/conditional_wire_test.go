package s3

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/weiloon1234/Foundry-Go/internal/deployrehearsal"
	"github.com/weiloon1234/Foundry-Go/storage"
)

type conditionalObject struct {
	path, tag string
	size      int64
	modified  time.Time
	metadata  http.Header
}
type conditionalUpload struct {
	key      string
	metadata http.Header
	parts    map[int]conditionalObject
}

type conditionalRequest struct{ method, path string }

// This SDK peer persists bytes to test-owned files. It does not certify service
// semantics; only the env-gated test against an actual R2 namespace can do that.
type conditionalPeer struct {
	mu         sync.Mutex
	directory  string
	requests   []conditionalRequest
	next       int
	now        time.Time
	objects    map[string]conditionalObject
	uploads    map[string]*conditionalUpload
	invalid    bool
	denyDelete bool
	denyHead   string
	partBytes  int64
}

func (p *conditionalPeer) receive(r *http.Request) (conditionalObject, error) {
	f, err := os.CreateTemp(p.directory, "bytes-")
	if err != nil {
		return conditionalObject{}, err
	}
	md := md5.New()
	sha := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, md, sha), r.Body)
	closed := f.Close()
	if err == nil {
		err = closed
	}
	if r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(md.Sum(nil)) {
		p.invalid = true
	}
	return conditionalObject{path: f.Name(), size: n, tag: `"` + hex.EncodeToString(sha.Sum(nil)) + `"`, metadata: r.Header.Clone()}, err
}
func (p *conditionalPeer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, conditionalRequest{r.Method, r.URL.Path})
	reject := func(status int, code string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
	}
	key := strings.TrimPrefix(r.URL.Path, "/fixture-bucket/")
	q := r.URL.Query()
	id := q.Get("uploadId")
	condition := func() bool {
		old, exists := p.objects[key]
		if r.Header.Get("If-None-Match") == "*" && exists {
			return false
		}
		return r.Header.Get("If-Match") == "" || exists && r.Header.Get("If-Match") == old.tag
	}
	switch {
	case r.Method == "POST" && q.Has("uploads"):
		p.next++
		id = strconv.Itoa(p.next)
		if r.Header.Get("X-Amz-Meta-"+checksumMetadata) == "" {
			p.invalid = true
		}
		p.uploads[id] = &conditionalUpload{key: key, metadata: r.Header.Clone(), parts: map[int]conditionalObject{}}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
	case r.Method == "PUT" && id != "":
		up := p.uploads[id]
		if up == nil {
			reject(404, "NoSuchUpload")
			return
		}
		part, err := p.receive(r)
		if err != nil {
			reject(400, "IncompleteBody")
			return
		}
		if part.size > p.partBytes {
			p.invalid = true
		}
		number, _ := strconv.Atoi(q.Get("partNumber"))
		up.parts[number] = part
		w.Header().Set("ETag", part.tag)
	case r.Method == "POST" && id != "":
		up := p.uploads[id]
		if up == nil {
			reject(404, "NoSuchUpload")
			return
		}
		var manifest struct {
			Parts []struct {
				Number int    `xml:"PartNumber"`
				Tag    string `xml:"ETag"`
			} `xml:"Part"`
		}
		if xml.NewDecoder(r.Body).Decode(&manifest) != nil || len(manifest.Parts) != len(up.parts) {
			reject(400, "InvalidPart")
			return
		}
		if !condition() {
			reject(412, "PreconditionFailed")
			return
		}
		file, err := os.CreateTemp(p.directory, "object-")
		if err != nil {
			reject(500, "InternalError")
			return
		}
		hash := sha256.New()
		var size int64
		for i, entry := range manifest.Parts {
			part := up.parts[entry.Number]
			if entry.Number != i+1 || entry.Tag != part.tag || i < len(manifest.Parts)-1 && part.size != p.partBytes {
				p.invalid = true
			}
			source, err := os.Open(part.path)
			if err != nil {
				p.invalid = true
				continue
			}
			n, copyErr := io.Copy(io.MultiWriter(file, hash), source)
			_ = source.Close()
			if copyErr != nil {
				p.invalid = true
			}
			size += n
		}
		_ = file.Close()
		tag := `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
		if up.metadata.Get("X-Amz-Meta-"+checksumMetadata) != hex.EncodeToString(hash.Sum(nil)) {
			p.invalid = true
		}
		p.objects[key] = conditionalObject{path: file.Name(), size: size, tag: tag, modified: p.now, metadata: up.metadata}
		for _, part := range up.parts {
			_ = os.Remove(part.path)
		}
		delete(p.uploads, id)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<CompleteMultipartUploadResult><ETag>%s</ETag></CompleteMultipartUploadResult>`, tag)
	case r.Method == "DELETE" && id != "":
		if up := p.uploads[id]; up != nil {
			for _, part := range up.parts {
				_ = os.Remove(part.path)
			}
			delete(p.uploads, id)
		}
		w.WriteHeader(204)
	case r.Method == "GET" && id != "":
		if p.uploads[id] == nil {
			reject(404, "NoSuchUpload")
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, `<ListPartsResult><IsTruncated>false</IsTruncated><Part><PartNumber>1</PartNumber></Part></ListPartsResult>`)
	case r.Method == "GET" && q.Has("uploads"):
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, `<ListMultipartUploadsResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>`)
		ids := make([]string, 0, len(p.uploads))
		for id := range p.uploads {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintf(w, `<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>2026-11-13T00:00:00Z</Initiated></Upload>`, url.QueryEscape(p.uploads[id].key), id)
		}
		io.WriteString(w, `</ListMultipartUploadsResult>`)
	case r.Method == "PUT":
		object, err := p.receive(r)
		if err != nil {
			reject(400, "IncompleteBody")
			return
		}
		if !condition() {
			_ = os.Remove(object.path)
			reject(412, "PreconditionFailed")
			return
		}
		object.modified = p.now
		p.objects[key] = object
		w.Header().Set("ETag", object.tag)
	case r.Method == "GET" && q.Get("list-type") == "2":
		keys := make([]string, 0, len(p.objects))
		for key := range p.objects {
			if strings.HasPrefix(key, q.Get("prefix")) {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, `<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>`)
		for _, key := range keys {
			object := p.objects[key]
			fmt.Fprintf(w, `<Contents><Key>%s</Key><ETag>%s</ETag><Size>%d</Size><LastModified>%s</LastModified></Contents>`, url.QueryEscape(key), object.tag, object.size, object.modified.Format(time.RFC3339))
		}
		io.WriteString(w, `</ListBucketResult>`)
	case r.Method == "DELETE":
		if p.denyDelete {
			reject(403, "AccessDenied")
			return
		}
		if !condition() {
			reject(412, "PreconditionFailed")
			return
		}
		if object, ok := p.objects[key]; ok {
			_ = os.Remove(object.path)
			delete(p.objects, key)
		}
		w.WriteHeader(204)
	case r.Method == "GET" || r.Method == "HEAD":
		if r.Method == http.MethodHead && r.URL.Path == p.denyHead {
			reject(403, "AccessDenied")
			return
		}
		object, ok := p.objects[key]
		if !ok {
			reject(404, "NoSuchKey")
			return
		}
		if !condition() {
			reject(412, "PreconditionFailed")
			return
		}
		offset, length := int64(0), object.size
		partial := r.Method == "GET" && r.Header.Get("Range") != ""
		if partial {
			var end int64
			if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &offset, &end); err != nil || offset < 0 || end < offset {
				reject(400, "InvalidArgument")
				return
			}
			if offset >= object.size {
				reject(416, "InvalidRange")
				return
			}
			length = min(end, object.size-1) - offset + 1
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, object.size))
		}
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.Header().Set("Content-Type", object.metadata.Get("Content-Type"))
		w.Header().Set("ETag", object.tag)
		w.Header().Set("Last-Modified", object.modified.Format(http.TimeFormat))
		for k, values := range object.metadata {
			if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
				w.Header()[k] = values
			}
		}
		if r.Method == "GET" {
			f, err := os.Open(object.path)
			if err != nil {
				p.invalid = true
				return
			}
			if partial {
				w.WriteHeader(http.StatusPartialContent)
			}
			_, _ = io.Copy(w, io.NewSectionReader(f, offset, length))
			_ = f.Close()
		}
	default:
		reject(400, "UnexpectedFixtureOperation")
	}
}

type conditionalRedirect struct {
	client   *http.Client
	endpoint *url.URL
}

func (c conditionalRedirect) Do(r *http.Request) (*http.Response, error) {
	next := r.Clone(r.Context())
	u := *r.URL
	u.Scheme, u.Host = c.endpoint.Scheme, c.endpoint.Host
	next.URL = &u
	next.Host = ""
	return c.client.Do(next)
}
func conditionalWire(t *testing.T) (*storage.Disk, *Backend, *conditionalGate, *conditionalPeer) {
	return conditionalWireProfile(t, R2)
}

const conditionalHost = "0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com"

func conditionalWireProfile(t *testing.T, provider Provider) (*storage.Disk, *Backend, *conditionalGate, *conditionalPeer) {
	t.Helper()
	return conditionalWireEndpoint(t, provider, "https://"+conditionalHost)
}
func conditionalWireEndpoint(t *testing.T, provider Provider, address string) (*storage.Disk, *Backend, *conditionalGate, *conditionalPeer) {
	t.Helper()
	peer := &conditionalPeer{directory: t.TempDir(), now: time.Unix(1700000000, 0).UTC(), objects: map[string]conditionalObject{}, uploads: map[string]*conditionalUpload{}, partBytes: 8 << 20}
	server := httptest.NewTLSServer(peer)
	t.Cleanup(server.Close)
	endpoint, _ := url.Parse(server.URL)
	gate := &conditionalGate{client: conditionalRedirect{server.Client(), endpoint}}
	cfg := conditionalWireConfig(provider, address)
	cfg.HTTPClient = gate
	disk, backend := openConditionalDisk(t, "conditional-wire", cfg)
	return disk, backend, gate, peer
}

func conditionalWireConfig(provider Provider, address string) Config {
	cfg := R2Config("fixture-bucket", address, credentials.NewStaticCredentialsProvider("fixture", "fixture", ""))
	cfg.PartAttempts = 1
	cfg.Provider = provider
	switch provider {
	case AWS:
		cfg.Region = "us-east-1"
	case Compatible:
		cfg.Compatible = CompatibleCapabilities{ConditionalCreate: true, ConditionalReplace: true, ConditionalDelete: true, RequiresNFCKeys: true}
		cfg.AllowHTTP = strings.HasPrefix(address, "http://")
	}
	return cfg
}

func openConditionalDisk(t *testing.T, id storage.DiskID, cfg Config) (*storage.Disk, *Backend) {
	t.Helper()
	b, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	disk, err := storage.NewDisk(id, b, storage.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disk.Close(context.Background()) })
	return disk, b
}
func TestR2ConditionalPublicationWireMatrix(t *testing.T) {
	for _, size := range []int64{8 << 20, (8 << 20) + 1} {
		t.Run(strconv.FormatInt(size, 10), func(t *testing.T) {
			disk, b, gate, peer := conditionalWire(t)
			runConditionalMatrix(t, disk, b, gate, size)
			peer.mu.Lock()
			defer peer.mu.Unlock()
			if peer.invalid {
				t.Fatal("wire metadata, checksum, part size or manifest invalid")
			}
		})
	}
}
func TestCompatibleSingleRequestConditionsRejectMultipart(t *testing.T) {
	_, b, _, _ := conditionalWireProfile(t, Compatible)
	b.config.Compatible.SingleRequestConditions = true
	if b.Capabilities().ConditionalWriteMaxBytes != b.config.PartBytes {
		t.Fatal("compatible single-request bound missing")
	}
	key, _ := storage.ParseKey("restricted")
	for _, condition := range []storage.WriteCondition{storage.IfAbsent(), conditionFor(t, `"old"`)} {
		source := &conditionalCountReader{}
		_, err := b.Put(t.Context(), key, source, conditionalOptions(b.config.PartBytes+1, 'a', condition))
		if !errors.Is(err, storage.Unsupported) || source.read != 0 {
			t.Fatal("single-request-only condition reached source", err)
		}
	}
}

type conditionalCountReader struct{ read int }

func (r *conditionalCountReader) Read(p []byte) (int, error) { r.read++; return 0, io.EOF }

func TestLargeConditionalMultipartStreamsDefaultParts(t *testing.T) {
	disk, b, _, peer := conditionalWire(t)
	if b.config.PartBytes != 8<<20 || b.config.PartConcurrency != 1 {
		t.Fatal("default multipart resource budget changed")
	}
	const size int64 = 65 << 20
	key, _ := storage.ParseKey("large")
	options := conditionalOptions(size, 'x', storage.IfAbsent())
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	first, err := disk.Put(t.Context(), key, io.LimitReader(conditionalByte('x'), size), options)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal("large conditional multipart publication failed", err)
	}
	if after.TotalAlloc-before.TotalAlloc > 32<<20 {
		t.Fatal("multipart publication allocated content-sized memory")
	}
	conditionalRead(t, disk, key, size, 'x')
	if _, err := conditionalPut(t.Context(), disk, key, size, 'y', conditionFor(t, first.Object.ETag)); err != nil {
		t.Fatal(err)
	}
	conditionalRead(t, disk, key, size, 'y')
	peer.mu.Lock()
	defer peer.mu.Unlock()
	if peer.invalid || len(peer.uploads) != 0 {
		t.Fatal("invalid default-part transfer or retained staging")
	}
}

func TestCompatibleRehearsalGrantRefusesBeforeIO(t *testing.T) {
	_, b, _, _ := conditionalWireProfile(t, Compatible)
	b.config.Compatible.SingleRequestConditions = true
	b.config = b.config.WithRehearsal("uploads", deployrehearsal.New(map[storage.DiskID]int64{"uploads": b.config.PartBytes}))
	if err := b.config.Validate(); err != nil {
		t.Fatal(err)
	}
	key, _ := storage.ParseKey("restricted")
	for _, condition := range []storage.WriteCondition{storage.IfAbsent(), conditionFor(t, `"old"`)} {
		source := &conditionalCountReader{}
		_, err := b.Put(t.Context(), key, source, conditionalOptions(b.config.PartBytes+1, 'a', condition))
		if !errors.Is(err, storage.RehearsalLimitExceeded) || source.read != 0 {
			t.Fatal("rehearsal condition reached source", err)
		}
	}
	b.config.Provider = R2
	if err := b.config.Validate(); !errors.Is(err, storage.Invalid) {
		t.Fatal("R2 accepted marker", err)
	}
}

// A server copy cannot know the size a single-request condition needs, so the
// copy streams and takes the size from the source.
func TestCompatibleSingleRequestConditionalCopyStreamsWithTheSourceSize(t *testing.T) {
	_, backend, _, peer := conditionalWireProfile(t, Compatible)
	config := backend.config
	config.Compatible.SingleRequestConditions = true
	disk, _ := openConditionalDisk(t, "single-request-copy", config)
	source, _ := storage.ParseKey("copy-source")
	target, _ := storage.ParseKey("copy-target")
	if _, err := conditionalPut(t.Context(), disk, source, 16, 'a', storage.WriteCondition{}); err != nil {
		t.Fatal(err)
	}
	options := storage.CopyOptions{Destination: storage.PutOptions{Condition: storage.IfAbsent()}}
	if _, err := disk.CopyTo(t.Context(), source, disk, target, options); err != nil {
		t.Fatal("conditional copy without a declared size was refused", err)
	}
	conditionalRead(t, disk, target, 16, 'a')
	peer.mu.Lock()
	defer peer.mu.Unlock()
	if peer.invalid {
		t.Fatal("streamed copy sent an invalid request")
	}
}

func TestCompatibleMoveRejectsEndpointSpellingAliasesBeforeDeletingOnlyCopy(t *testing.T) {
	const (
		https = "https://" + conditionalHost
		http  = "http://" + conditionalHost
	)
	for _, test := range []struct {
		name, source, target string
		virtualHost          bool
		distinct             bool
	}{
		{name: "HTTP and HTTPS", source: http, target: https},
		{name: "HTTPS default port", source: https, target: https + ":443"},
		{name: "HTTP default port", source: http + ":80", target: http},
		{name: "distinct HTTPS port", source: https, target: https + ":8443", distinct: true},
		{name: "empty port", source: https, target: https + ":"},
		{name: "default port leading zero", source: https, target: https + ":0443"},
		{name: "nondefault port leading zero", source: https + ":9000", target: https + ":09000"},
		{name: "host case", source: https, target: "https://" + strings.ToUpper(conditionalHost)},
		{name: "scheme case", source: https, target: "HTTPS://" + conditionalHost},
		{name: "DNS root dot", source: https, target: https + "."},
		{name: "IPv6 literal", source: "https://[2001:db8::1]", target: "https://[2001:0DB8:0:0:0:0:0:0001]:443"},
		{name: "IPv4-mapped literal", source: "http://127.0.0.1:9000", target: "http://[::ffff:127.0.0.1]:9000"},
		{name: "root slash", source: https, target: https + "/"},
		{name: "virtual host", source: https, target: https, virtualHost: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			first, firstBackend, _, peer := conditionalWireEndpoint(t, Compatible, test.source)
			config := firstBackend.config
			config.Endpoint = test.target
			config.PathStyle = !test.virtualHost
			second, secondBackend := openConditionalDisk(t, "conditional-alias", config)
			key, _ := storage.ParseKey("only-copy")
			if test.distinct {
				// The fixture routes both ports to one peer. Compare identities without moving the object.
				source, sourceErr := firstBackend.Locate(key)
				target, targetErr := secondBackend.Locate(key)
				if sourceErr != nil || targetErr != nil || source == target {
					t.Fatal("nondefault endpoint port did not yield a distinct identity", sourceErr, targetErr)
				}
				return
			}
			if _, err := conditionalPut(t.Context(), first, key, 16, 'a', storage.WriteCondition{}); err != nil {
				t.Fatal(err)
			}
			peer.mu.Lock()
			before := len(peer.requests)
			peer.mu.Unlock()
			if _, err := first.MoveTo(t.Context(), key, second, key, storage.CopyOptions{}); !errors.Is(err, storage.Invalid) {
				t.Error("move between two spellings of one endpoint was not rejected as a physical alias", err)
			}
			peer.mu.Lock()
			after := len(peer.requests)
			_, present := peer.objects["only-copy"]
			peer.mu.Unlock()
			if after != before {
				t.Error("aliased move reached the provider", after-before)
			}
			if !present {
				t.Fatal("the only copy was deleted by a move onto itself")
			}
			conditionalRead(t, first, key, 16, 'a')
		})
	}
}
