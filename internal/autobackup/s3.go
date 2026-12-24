package autobackup

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/allister/allister/internal/httperr"
)

// emptySHA256 is the hex SHA-256 of an empty payload.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// unsignedPayload marks an upload whose body is not hashed into the signature.
const unsignedPayload = "UNSIGNED-PAYLOAD"

// s3Target is a bucket (and optional prefix) on an S3-compatible service
// (AWS, Backblaze B2, Wasabi, MinIO, ...), signed with Signature Version 4.
type s3Target struct {
	scheme, host string // the endpoint; host includes the bucket when virtual-hosted
	basePath     string // "" or the endpoint's path, plus "/bucket" for path style
	baseErr      error
	region       string
	keyPrefix    string // "" or "prefix/"
	access       string
	secret       string
	hc           *http.Client
	rd           httperr.Redactor
	now          func() time.Time
}

// NewS3 returns the bucket on the S3-compatible endpoint (for example
// https://s3.eu-central-003.backblazeb2.com; "https://" is assumed when no
// scheme is given). prefix is an optional folder inside the bucket. With
// pathStyle the bucket is part of the path (https://endpoint/bucket/key),
// otherwise of the host name (https://bucket.endpoint/key). A nil hc uses a
// client with connect, TLS and response-header timeouts but no overall one.
func NewS3(endpoint, region, bucket, prefix, accessKey, secretKey string, pathStyle bool, hc *http.Client) Target {
	s := &s3Target{
		region: region, access: accessKey, secret: secretKey,
		hc: targetClient(hc), rd: newRedactor(secretKey), now: time.Now,
	}
	if s.region == "" {
		s.region = "us-east-1"
	}
	if p := strings.Trim(prefix, "/"); p != "" {
		s.keyPrefix = p + "/"
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil:
		s.baseErr = errors.New("S3: invalid endpoint URL")
		return s
	case bucket == "" || strings.ContainsAny(bucket, "/?#") || strings.TrimSpace(bucket) != bucket:
		s.baseErr = errors.New("S3: invalid bucket name")
		return s
	}
	s.scheme, s.host = u.Scheme, u.Host
	s.basePath = strings.TrimSuffix(u.Path, "/")
	if pathStyle {
		s.basePath += "/" + bucket
	} else {
		s.host = bucket + "." + u.Host
	}
	return s
}

// request builds a signed request for key ("" for the bucket) and query.
func (s *s3Target) request(ctx context.Context, method, key string, query url.Values, body io.ReadCloser, size int64, payloadHash string) (*http.Request, error) {
	p := s.basePath + "/" + key
	if key == "" && s.basePath != "" {
		p = s.basePath
	}
	u := &url.URL{Scheme: s.scheme, Host: s.host, Path: p, RawPath: uriEncode(p, false), RawQuery: canonicalQuery(query)}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("S3 %s: invalid request", method)
	}
	if body != nil {
		req.Body, req.ContentLength = body, size
	}
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	signV4(req, payloadHash, s.access, s.secret, s.region, "s3", s.now())
	return req, nil
}

// send runs req and returns the response when its status is one of ok.
func (s *s3Target) send(op string, req *http.Request, ok ...int) (*http.Response, error) {
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, s.rd.TransportError(op, err)
	}
	for _, c := range ok {
		if resp.StatusCode == c {
			return resp, nil
		}
	}
	return nil, s.statusError(op, resp)
}

func (s *s3Target) statusError(op string, resp *http.Response) error {
	e := &StatusError{Op: op, Code: resp.StatusCode}
	body := httperr.ReadError(resp)
	var xe struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	}
	parsed := xml.Unmarshal(body, &xe) == nil && xe.Code != ""
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		e.Detail = "check the access key, secret key, region and the key's permissions"
		if parsed && isWord(xe.Code) {
			e.Detail = xe.Code + "; " + e.Detail
		}
	default:
		if parsed {
			e.Detail = s.rd.Detail([]byte(strings.TrimSpace(xe.Code + ": " + xe.Message)))
		} else {
			e.Detail = s.rd.Detail(body)
		}
	}
	return e
}

// isWord reports whether s is a short run of ASCII letters (an S3 error code).
func isWord(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

func (s *s3Target) Put(ctx context.Context, name string, r io.Reader, size int64) error {
	if err := checkName(name); err != nil {
		return err
	}
	if s.baseErr != nil {
		return s.baseErr
	}
	op := "S3 PUT " + s.keyPrefix + name
	body, n := requestBody(r, size)
	req, err := s.request(ctx, http.MethodPut, s.keyPrefix+name, nil, body, n, unsignedPayload)
	if err != nil {
		return err
	}
	resp, err := s.send(op, req, http.StatusOK)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

func (s *s3Target) Delete(ctx context.Context, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	if s.baseErr != nil {
		return s.baseErr
	}
	req, err := s.request(ctx, http.MethodDelete, s.keyPrefix+name, nil, nil, 0, emptySHA256)
	if err != nil {
		return err
	}
	resp, err := s.send("S3 DELETE "+s.keyPrefix+name, req, http.StatusOK, http.StatusNoContent, http.StatusNotFound)
	if err != nil {
		return err
	}
	drain(resp)
	return nil
}

// maxListPages bounds the ListObjectsV2 loop (1000 keys per page).
const maxListPages = 1000

type listBucketResult struct {
	Contents []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

func (s *s3Target) List(ctx context.Context) ([]string, error) {
	if s.baseErr != nil {
		return nil, s.baseErr
	}
	const op = "S3 list"
	var names []string
	token := ""
	for range maxListPages {
		q := url.Values{"list-type": {"2"}, "prefix": {s.keyPrefix}, "delimiter": {"/"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		req, err := s.request(ctx, http.MethodGet, "", q, nil, 0, emptySHA256)
		if err != nil {
			return nil, err
		}
		resp, err := s.send(op, req, http.StatusOK)
		if err != nil {
			return nil, err
		}
		var res listBucketResult
		err = xml.NewDecoder(io.LimitReader(resp.Body, listLimit)).Decode(&res)
		drain(resp)
		if err != nil {
			return nil, fmt.Errorf("%s: the server's answer could not be read", op)
		}
		for _, c := range res.Contents {
			n, ok := strings.CutPrefix(c.Key, s.keyPrefix)
			if ok && n != "" && !strings.Contains(n, "/") {
				names = append(names, n)
			}
		}
		if !res.IsTruncated {
			return names, nil
		}
		if res.NextContinuationToken == "" || res.NextContinuationToken == token {
			return nil, fmt.Errorf("%s: the server's listing does not continue", op)
		}
		token = res.NextContinuationToken
	}
	return nil, fmt.Errorf("%s: too many files under the prefix", op)
}

// uriEncode encodes s as Signature Version 4 requires: every byte except
// A-Z a-z 0-9 - _ . ~ as %XX (upper case); "/" stays unless encodeSlash.
func uriEncode(s string, encodeSlash bool) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~', c == '/' && !encodeSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}

// canonicalQuery is the query in Signature Version 4 form: encoded names
// and values, sorted by name, then value.
func canonicalQuery(q url.Values) string {
	// AWS sorts by encoded name, then by encoded value; sorting the joined
	// "name=value" strings would put "a-b=" before "a=" ('-' < '=')
	type pair struct{ k, v string }
	pairs := make([]pair, 0, len(q))
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, pair{uriEncode(k, true), uriEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	out := make([]string, len(pairs))
	for i, p := range pairs {
		out[i] = p.k + "=" + p.v
	}
	return strings.Join(out, "&")
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// signV4 signs req with AWS Signature Version 4 at time t: it sets
// X-Amz-Date and Authorization. The signed headers are host and every
// X-Amz-* header on the request; payloadHash is the hex SHA-256 of the body
// or UNSIGNED-PAYLOAD. The request's path and query must already be in
// canonical form on the wire (see uriEncode, canonicalQuery).
func signV4(req *http.Request, payloadHash, accessKey, secretKey, region, service string, t time.Time) {
	t = t.UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	headers := map[string]string{"host": host}
	for k, vs := range req.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-amz-") {
			vals := make([]string, len(vs))
			for i, v := range vs {
				vals[i] = strings.Join(strings.Fields(v), " ")
			}
			headers[lk] = strings.Join(vals, ",")
		}
	}
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + headers[k] + "\n")
	}
	signed := strings.Join(names, ";")

	p := req.URL.Path
	if p == "" {
		p = "/"
	}
	canonical := strings.Join([]string{
		req.Method,
		uriEncode(p, false),
		canonicalQuery(req.URL.Query()),
		canonHeaders.String(),
		signed,
		payloadHash,
	}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	scope := day + "/" + region + "/" + service + "/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hex.EncodeToString(sum[:])

	key := hmacSHA256([]byte("AWS4"+secretKey), day)
	key = hmacSHA256(key, region)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(key, toSign))

	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signed+", Signature="+sig)
}
