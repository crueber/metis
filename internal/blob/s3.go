package blob

import (
	"bytes"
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
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultS3Region        = "us-east-1"
	defaultS3Timeout       = 60 * time.Second
	s3InMemoryLimit  int64 = 4 * 1024 * 1024 // 4 MiB
	s3ErrBodyLimit   int64 = 4096
)

var errS3NotFound = errors.Join(ErrBlobNotFound, os.ErrNotExist)

// S3Config configures a pure-stdlib SigV4 S3-compatible object backend (e.g. RustFS, MinIO, AWS S3).
type S3Config struct {
	Endpoint   string       `json:"endpoint"`
	Bucket     string       `json:"bucket"`
	Region     string       `json:"region"`
	AccessKey  string       `json:"-"`
	SecretKey  string       `json:"-"`
	Prefix     string       `json:"prefix"`
	PathStyle  bool         `json:"path_style"`
	HTTPClient *http.Client `json:"-"`
}

// S3Backend implements Backend (plus Stat and List) against an S3-compatible object store
// using pure Go stdlib AWS SigV4 (AWS4-HMAC-SHA256) request signing.
type S3Backend struct {
	endpoint  *url.URL
	bucket    string
	region    string
	accessKey string
	secretKey string
	prefix    string
	pathStyle bool
	client    *http.Client
	nowFn     func() time.Time
}

// NewS3Backend validates cfg and constructs an S3Backend.
func NewS3Backend(cfg S3Config) (*S3Backend, error) {
	rawEndpoint := strings.TrimSpace(cfg.Endpoint)
	if rawEndpoint == "" {
		return nil, errors.New("s3 endpoint is required")
	}
	u, err := url.Parse(rawEndpoint)
	if err != nil {
		return nil, fmt.Errorf("parse s3 endpoint: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid s3 endpoint %q: http or https URL with host is required", cfg.Endpoint)
	}
	u.Scheme = scheme
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimRight(u.Path, "/")

	bucket := strings.TrimSpace(cfg.Bucket)
	if bucket == "" || strings.ContainsAny(bucket, "/\\ \t\r\n") {
		return nil, errors.New("valid s3 bucket is required")
	}

	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = defaultS3Region
	}

	if strings.TrimSpace(cfg.AccessKey) == "" || cfg.SecretKey == "" {
		return nil, errors.New("s3 access_key and secret_key are required")
	}

	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	if prefix != "" {
		var verr error
		prefix, verr = validateObjectKey(prefix)
		if verr != nil {
			return nil, fmt.Errorf("invalid s3 prefix: %w", verr)
		}
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultS3Timeout}
	}

	return &S3Backend{
		endpoint:  u,
		bucket:    bucket,
		region:    region,
		accessKey: strings.TrimSpace(cfg.AccessKey),
		secretKey: cfg.SecretKey,
		prefix:    prefix,
		pathStyle: cfg.PathStyle,
		client:    client,
		nowFn:     time.Now,
	}, nil
}

// validateObjectKey rejects empty keys, leading slashes, backslashes, CR/LF, NUL bytes,
// empty segments, and "." or ".." traversal segments.
func validateObjectKey(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") || strings.ContainsAny(key, "\\\r\n\x00") {
		return "", ErrInvalidStorageKey
	}
	segments := strings.Split(key, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrInvalidStorageKey
		}
	}
	cleaned := path.Clean(key)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", ErrInvalidStorageKey
	}
	return cleaned, nil
}

func validateListPrefix(prefix string) (string, error) {
	if prefix == "" {
		return "", nil
	}
	if strings.HasPrefix(prefix, "/") || strings.ContainsAny(prefix, "\\\r\n\x00") {
		return "", ErrInvalidStorageKey
	}
	hasTrailingSlash := strings.HasSuffix(prefix, "/")
	trimmed := strings.TrimSuffix(prefix, "/")
	if trimmed == "" {
		return "", ErrInvalidStorageKey
	}
	cleaned, err := validateObjectKey(trimmed)
	if err != nil {
		return "", err
	}
	if hasTrailingSlash {
		return cleaned + "/", nil
	}
	return cleaned, nil
}

func (b *S3Backend) fullObjectKey(cleanKey string) string {
	if b.prefix == "" {
		return cleanKey
	}
	return b.prefix + "/" + cleanKey
}

func (b *S3Backend) stripConfiguredPrefix(fullKey string) string {
	if b.prefix == "" {
		return fullKey
	}
	return strings.TrimPrefix(fullKey, b.prefix+"/")
}

func (b *S3Backend) buildRequestURL(fullKey string, query url.Values) (*url.URL, string, string) {
	u := *b.endpoint
	u.RawQuery = ""
	u.Fragment = ""

	basePath := strings.TrimRight(b.endpoint.Path, "/")
	var rawPath string
	if b.pathStyle {
		u.Host = b.endpoint.Host
		if fullKey == "" {
			rawPath = basePath + "/" + b.bucket
		} else {
			rawPath = basePath + "/" + b.bucket + "/" + fullKey
		}
	} else {
		u.Host = b.bucket + "." + b.endpoint.Host
		if fullKey == "" {
			if basePath == "" {
				rawPath = "/"
			} else {
				rawPath = basePath + "/"
			}
		} else {
			rawPath = basePath + "/" + fullKey
		}
	}

	canonicalURI := encodeAWSPath(rawPath)
	u.Path = rawPath
	u.RawPath = canonicalURI

	canonicalQuery := encodeCanonicalQuery(query)
	u.RawQuery = canonicalQuery
	return &u, canonicalURI, canonicalQuery
}

// Put uploads r to key in the S3 bucket using a SHA-256 signed PUT request
// with content type application/octet-stream.
func (b *S3Backend) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	return b.PutWithContentType(ctx, key, r, "application/octet-stream")
}

// PutWithContentType uploads r to key in the S3 bucket using a SHA-256 signed PUT request.
// Payloads up to 4 MiB are buffered in memory; larger payloads spool to a 0600 temp file
// that is removed immediately after the upload completes.
func (b *S3Backend) PutWithContentType(ctx context.Context, key string, r io.Reader, contentType string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if r == nil {
		return 0, errors.New("reader is required")
	}
	cleaned, err := validateObjectKey(key)
	if err != nil {
		return 0, err
	}

	headBuf := make([]byte, s3InMemoryLimit+1)
	n, readErr := readAtMost(r, headBuf)
	if readErr != nil {
		return 0, fmt.Errorf("read s3 upload payload: %w", readErr)
	}
	head := headBuf[:n]

	var (
		size        int64
		payloadHash string
		body        io.ReadCloser
		getBody     func() (io.ReadCloser, error)
	)

	if int64(n) <= s3InMemoryLimit {
		sum := sha256.Sum256(head)
		payloadHash = hex.EncodeToString(sum[:])
		size = int64(n)
		body = io.NopCloser(bytes.NewReader(head))
		getBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(head)), nil
		}
	} else {
		tmpFile, terr := os.CreateTemp("", "metis-s3-put-*")
		if terr != nil {
			return 0, fmt.Errorf("create s3 upload temp file: %w", terr)
		}
		tmpPath := tmpFile.Name()
		defer func() {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}()
		if cerr := tmpFile.Chmod(blobFilePerm); cerr != nil {
			return 0, fmt.Errorf("chmod s3 upload temp file: %w", cerr)
		}

		h := sha256.New()
		mw := io.MultiWriter(tmpFile, h)
		writtenHead, werr := mw.Write(head)
		if werr != nil {
			return 0, fmt.Errorf("spool s3 upload header: %w", werr)
		}
		copiedTail, cerr := io.Copy(mw, r)
		if cerr != nil {
			return 0, fmt.Errorf("spool s3 upload payload: %w", cerr)
		}
		size = int64(writtenHead) + copiedTail
		payloadHash = hex.EncodeToString(h.Sum(nil))

		if _, serr := tmpFile.Seek(0, io.SeekStart); serr != nil {
			return 0, fmt.Errorf("rewind s3 upload temp file: %w", serr)
		}
		body = io.NopCloser(tmpFile)
		getBody = func() (io.ReadCloser, error) {
			if _, serr := tmpFile.Seek(0, io.SeekStart); serr != nil {
				return nil, serr
			}
			return io.NopCloser(tmpFile), nil
		}
	}

	req, err := b.newSignedRequest(ctx, http.MethodPut, b.fullObjectKey(cleaned), nil, body, size, payloadHash)
	if err != nil {
		return 0, err
	}
	req.GetBody = getBody
	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := b.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("s3 put %q: %w", cleaned, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return 0, s3StatusError("put", cleaned, resp)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, s3ErrBodyLimit))
	return size, nil
}

// Open fetches key from S3 and returns a ReadSeekCloser suitable for range serving.
// Objects up to 4 MiB are buffered in memory; larger objects spool to a 0600 temp file
// that is unlinked when Close() is called.
func (b *S3Backend) Open(ctx context.Context, key string) (ReadSeekCloser, ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, ObjectInfo{}, err
	}
	cleaned, err := validateObjectKey(key)
	if err != nil {
		return nil, ObjectInfo{}, err
	}

	req, err := b.newSignedRequest(ctx, http.MethodGet, b.fullObjectKey(cleaned), nil, nil, 0, emptySHA256Hex)
	if err != nil {
		return nil, ObjectInfo{}, err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, ObjectInfo{}, fmt.Errorf("s3 get %q: %w", cleaned, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, s3ErrBodyLimit))
		return nil, ObjectInfo{}, errS3NotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ObjectInfo{}, s3StatusError("get", cleaned, resp)
	}

	modTime := parseHTTPModTime(resp.Header.Get("Last-Modified"))
	expectedLen := parseResponseContentLength(resp)

	headBuf := make([]byte, s3InMemoryLimit+1)
	n, readErr := readAtMost(resp.Body, headBuf)
	if readErr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("read s3 object %q: %w", cleaned, readErr)
	}
	head := headBuf[:n]

	if int64(n) <= s3InMemoryLimit {
		if expectedLen >= 0 && int64(n) != expectedLen {
			return nil, ObjectInfo{}, fmt.Errorf("s3 get %q short read %d of %d bytes: %w", cleaned, n, expectedLen, io.ErrUnexpectedEOF)
		}
		return nopReadSeekCloser{Reader: bytes.NewReader(head)}, ObjectInfo{
			Size:    int64(n),
			ModTime: modTime,
		}, nil
	}

	tmpFile, terr := os.CreateTemp("", "metis-s3-get-*")
	if terr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("create s3 download temp file: %w", terr)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	if cerr := tmpFile.Chmod(blobFilePerm); cerr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("chmod s3 download temp file: %w", cerr)
	}
	writtenHead, werr := tmpFile.Write(head)
	if werr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("write s3 download temp file: %w", werr)
	}
	copiedTail, cerr := io.Copy(tmpFile, resp.Body)
	if cerr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("spool s3 object %q: %w", cleaned, cerr)
	}
	totalSize := int64(writtenHead) + copiedTail
	if expectedLen >= 0 && totalSize != expectedLen {
		return nil, ObjectInfo{}, fmt.Errorf("s3 get %q short read %d of %d bytes: %w", cleaned, totalSize, expectedLen, io.ErrUnexpectedEOF)
	}
	if _, serr := tmpFile.Seek(0, io.SeekStart); serr != nil {
		return nil, ObjectInfo{}, fmt.Errorf("rewind s3 download temp file: %w", serr)
	}
	cleanup = false

	return &tempFileReadSeekCloser{
		file: tmpFile,
		path: tmpPath,
	}, ObjectInfo{
		Size:    totalSize,
		ModTime: modTime,
	}, nil
}

// Stat issues an S3 HEAD request for key and returns its ObjectInfo.
func (b *S3Backend) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	info, _, err := b.StatWithContentType(ctx, key)
	return info, err
}

// StatWithContentType issues an S3 HEAD request for key and returns its ObjectInfo and Content-Type.
func (b *S3Backend) StatWithContentType(ctx context.Context, key string) (ObjectInfo, string, error) {
	if err := ctx.Err(); err != nil {
		return ObjectInfo{}, "", err
	}
	cleaned, err := validateObjectKey(key)
	if err != nil {
		return ObjectInfo{}, "", err
	}

	req, err := b.newSignedRequest(ctx, http.MethodHead, b.fullObjectKey(cleaned), nil, nil, 0, emptySHA256Hex)
	if err != nil {
		return ObjectInfo{}, "", err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return ObjectInfo{}, "", fmt.Errorf("s3 head %q: %w", cleaned, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return ObjectInfo{}, "", errS3NotFound
	}
	if resp.StatusCode != http.StatusOK {
		return ObjectInfo{}, "", s3StatusError("head", cleaned, resp)
	}

	size := parseResponseContentLength(resp)
	if size < 0 {
		size = 0
	}

	return ObjectInfo{
		Size:    size,
		ModTime: parseHTTPModTime(resp.Header.Get("Last-Modified")),
	}, strings.TrimSpace(resp.Header.Get("Content-Type")), nil
}

// Exists reports whether key is stored in S3.
func (b *S3Backend) Exists(ctx context.Context, key string) (bool, error) {
	_, err := b.Stat(ctx, key)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrBlobNotFound) {
		return false, nil
	}
	return false, err
}

// Delete removes key from S3; 200, 204, and 404 responses succeed idempotently.
func (b *S3Backend) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleaned, err := validateObjectKey(key)
	if err != nil {
		return err
	}

	req, err := b.newSignedRequest(ctx, http.MethodDelete, b.fullObjectKey(cleaned), nil, nil, 0, emptySHA256Hex)
	if err != nil {
		return err
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("s3 delete %q: %w", cleaned, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, s3ErrBodyLimit))

	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent, http.StatusNotFound:
		return nil
	default:
		return s3StatusError("delete", cleaned, resp)
	}
}

type listBucketResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

// List enumerates keys matching prefix using S3 ListObjectsV2 pagination and returns
// keys relative to S3Backend.Prefix.
func (b *S3Backend) List(ctx context.Context, prefix string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanPrefix, err := validateListPrefix(prefix)
	if err != nil {
		return nil, err
	}

	fullPrefix := cleanPrefix
	if b.prefix != "" {
		if cleanPrefix != "" {
			fullPrefix = b.prefix + "/" + cleanPrefix
		} else {
			fullPrefix = b.prefix + "/"
		}
	}

	var keys []string
	continuationToken := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		q := url.Values{}
		q.Set("list-type", "2")
		if fullPrefix != "" {
			q.Set("prefix", fullPrefix)
		}
		if continuationToken != "" {
			q.Set("continuation-token", continuationToken)
		}

		req, err := b.newSignedRequest(ctx, http.MethodGet, "", q, nil, 0, emptySHA256Hex)
		if err != nil {
			return nil, err
		}
		resp, err := b.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("s3 list: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			serr := s3StatusError("list", fullPrefix, resp)
			_ = resp.Body.Close()
			return nil, serr
		}

		var page listBucketResult
		decErr := xml.NewDecoder(resp.Body).Decode(&page)
		_ = resp.Body.Close()
		if decErr != nil {
			return nil, fmt.Errorf("decode s3 list response: %w", decErr)
		}

		for _, obj := range page.Contents {
			if obj.Key == "" {
				continue
			}
			keys = append(keys, b.stripConfiguredPrefix(obj.Key))
		}

		if !page.IsTruncated || page.NextContinuationToken == "" {
			break
		}
		continuationToken = page.NextContinuationToken
	}
	return keys, nil
}

const (
	emptySHA256Hex          = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedPayloadSentinel = "UNSIGNED-PAYLOAD"
	defaultPresignTTL       = 60 * time.Second
	maxPresignTTL           = 7 * 24 * time.Hour
)

// PresignGet generates a short-lived AWS SigV4 presigned GET URL for key.
func (b *S3Backend) PresignGet(key string, ttl time.Duration) (*url.URL, error) {
	cleaned, err := validateObjectKey(key)
	if err != nil {
		return nil, err
	}
	if ttl <= 0 {
		ttl = defaultPresignTTL
	}
	if ttl > maxPresignTTL {
		ttl = maxPresignTTL
	}
	expiresSec := int64(ttl / time.Second)
	if expiresSec < 1 {
		expiresSec = 1
	}

	now := b.nowFn().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := dateStamp + "/" + b.region + "/s3/aws4_request"

	q := url.Values{}
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", b.accessKey+"/"+credentialScope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.FormatInt(expiresSec, 10))
	q.Set("X-Amz-SignedHeaders", "host")

	u, canonicalURI, canonicalQuery := b.buildRequestURL(b.fullObjectKey(cleaned), q)
	canonicalHeaders := "host:" + strings.TrimSpace(u.Host) + "\n"
	canonicalRequest := strings.Join([]string{
		http.MethodGet,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		unsignedPayloadSentinel,
	}, "\n")

	crHash := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(b.signingKey(dateStamp), stringToSign))
	q.Set("X-Amz-Signature", signature)
	u.RawQuery = encodeCanonicalQuery(q)
	return u, nil
}

func (b *S3Backend) newSignedRequest(ctx context.Context, method, fullKey string, query url.Values, body io.ReadCloser, contentLength int64, payloadSHA256 string) (*http.Request, error) {
	u, canonicalURI, canonicalQuery := b.buildRequestURL(fullKey, query)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build s3 request: %w", err)
	}
	req.Host = u.Host
	if contentLength > 0 {
		req.ContentLength = contentLength
	}

	now := b.nowFn().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadSHA256)

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		strings.TrimSpace(u.Host), payloadSHA256, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadSHA256,
	}, "\n")

	crHash := sha256.Sum256([]byte(canonicalRequest))
	credentialScope := dateStamp + "/" + b.region + "/s3/aws4_request"
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(b.signingKey(dateStamp), stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		b.accessKey, credentialScope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)

	return req, nil
}

func (b *S3Backend) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+b.secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, b.region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

func readAtMost(r io.Reader, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		nr, err := r.Read(buf[n:])
		if nr > 0 {
			n += nr
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func parseResponseContentLength(resp *http.Response) int64 {
	if resp == nil {
		return -1
	}
	if resp.ContentLength >= 0 {
		return resp.ContentLength
	}
	if rawLen := strings.TrimSpace(resp.Header.Get("Content-Length")); rawLen != "" {
		if parsed, err := strconv.ParseInt(rawLen, 10, 64); err == nil && parsed >= 0 {
			return parsed
		}
	}
	return -1
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

type s3ErrorXML struct {
	Code string `xml:"Code"`
}

// EnsureBucket verifies the configured S3 bucket exists via HEAD and creates it if missing (404).
// Treats 409 BucketAlreadyOwnedByYou / BucketAlreadyExists as success so concurrent replicas race cleanly.
func (b *S3Backend) EnsureBucket(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	headReq, err := b.newSignedRequest(ctx, http.MethodHead, "", nil, nil, 0, emptySHA256Hex)
	if err != nil {
		return err
	}
	headResp, err := b.client.Do(headReq)
	if err != nil {
		return fmt.Errorf("s3 head bucket %q: %w", b.bucket, err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(headResp.Body, s3ErrBodyLimit))
	_ = headResp.Body.Close()

	switch headResp.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		return nil
	case http.StatusNotFound:
	default:
		return s3StatusError("head-bucket", b.bucket, headResp)
	}

	var body io.ReadCloser
	var size int64
	payloadHash := emptySHA256Hex
	if b.region != "" && b.region != defaultS3Region {
		cfgXML := fmt.Sprintf(`<CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><LocationConstraint>%s</LocationConstraint></CreateBucketConfiguration>`, b.region)
		raw := []byte(cfgXML)
		sum := sha256.Sum256(raw)
		payloadHash = hex.EncodeToString(sum[:])
		size = int64(len(raw))
		body = io.NopCloser(bytes.NewReader(raw))
	}

	putReq, err := b.newSignedRequest(ctx, http.MethodPut, "", nil, body, size, payloadHash)
	if err != nil {
		return err
	}
	if size > 0 {
		putReq.Header.Set("Content-Type", "application/xml")
	}
	putResp, err := b.client.Do(putReq)
	if err != nil {
		return fmt.Errorf("s3 create bucket %q: %w", b.bucket, err)
	}
	defer putResp.Body.Close()

	if putResp.StatusCode == http.StatusOK || putResp.StatusCode == http.StatusNoContent || putResp.StatusCode == http.StatusCreated {
		_, _ = io.Copy(io.Discard, io.LimitReader(putResp.Body, s3ErrBodyLimit))
		return nil
	}
	if putResp.StatusCode == http.StatusConflict {
		rawErr, _ := io.ReadAll(io.LimitReader(putResp.Body, s3ErrBodyLimit))
		var parsed s3ErrorXML
		if xml.Unmarshal(rawErr, &parsed) == nil &&
			(parsed.Code == "BucketAlreadyOwnedByYou" || parsed.Code == "BucketAlreadyExists") {
			return nil
		}
		return fmt.Errorf("s3 create-bucket %q: status %d: %s", b.bucket, putResp.StatusCode, strings.TrimSpace(string(rawErr)))
	}
	return s3StatusError("create-bucket", b.bucket, putResp)
}

func encodeAWSPath(rawPath string) string {
	if rawPath == "" || rawPath == "/" {
		return "/"
	}
	trailingSlash := strings.HasSuffix(rawPath, "/")
	trimmed := strings.TrimPrefix(rawPath, "/")
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" {
		return "/"
	}
	parts := strings.Split(trimmed, "/")
	for i, part := range parts {
		parts[i] = awsPercentEncode(part, true)
	}
	out := "/" + strings.Join(parts, "/")
	if trailingSlash {
		out += "/"
	}
	return out
}

func encodeCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct {
		k string
		v string
	}
	pairs := make([]kv, 0, len(q))
	for k, vals := range q {
		ek := awsPercentEncode(k, true)
		if len(vals) == 0 {
			pairs = append(pairs, kv{k: ek, v: ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{k: ek, v: awsPercentEncode(v, true)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.k + "=" + p.v
	}
	return strings.Join(parts, "&")
}

func awsPercentEncode(s string, encodeSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	const hexChars = "0123456789ABCDEF"
	for i := 0; i < len(s); i++ {
		c := s[i]
		isUnreserved := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' ||
			(!encodeSlash && c == '/')
		if isUnreserved {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0F])
		}
	}
	return b.String()
}

func parseHTTPModTime(raw string) time.Time {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func s3StatusError(op, key string, resp *http.Response) error {
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, s3ErrBodyLimit))
	msg := strings.TrimSpace(string(bodyBytes))
	if msg == "" {
		return fmt.Errorf("s3 %s %q: unexpected status %d", op, key, resp.StatusCode)
	}
	return fmt.Errorf("s3 %s %q: status %d: %s", op, key, resp.StatusCode, msg)
}

type nopReadSeekCloser struct {
	*bytes.Reader
}

func (nopReadSeekCloser) Close() error { return nil }

type tempFileReadSeekCloser struct {
	file *os.File
	path string
}

func (t *tempFileReadSeekCloser) Read(p []byte) (int, error) {
	return t.file.Read(p)
}

func (t *tempFileReadSeekCloser) Seek(offset int64, whence int) (int64, error) {
	return t.file.Seek(offset, whence)
}

func (t *tempFileReadSeekCloser) Close() error {
	err := t.file.Close()
	if remErr := os.Remove(t.path); remErr != nil && !errors.Is(remErr, os.ErrNotExist) && err == nil {
		err = remErr
	}
	return err
}
