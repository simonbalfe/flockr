package objvfs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type S3Config struct {
	Endpoint        string
	Bucket          string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
}

type S3Store struct {
	cfg        S3Config
	http       *http.Client
	streamHTTP *http.Client
}

func NewS3Store(cfg S3Config) *S3Store {
	if cfg.Region == "" {
		cfg.Region = "auto"
	}
	return &S3Store{
		cfg:        cfg,
		http:       &http.Client{Timeout: 30 * time.Second},
		streamHTTP: &http.Client{Timeout: 5 * time.Minute},
	}
}

func (s *S3Store) streamClient() *http.Client {
	if s.streamHTTP != nil {
		return s.streamHTTP
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (s *S3Store) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := s.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("s3 GET %s status %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (s *S3Store) GetStream(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	resp, err := s.doStream(ctx, s.streamClient(), http.MethodGet, key, nil, 0, sha256Hex(nil), "")
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, 0, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("s3 GET %s status %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return resp.Body, resp.ContentLength, nil
}

func (s *S3Store) Put(ctx context.Context, key string, data []byte) error {
	resp, err := s.do(ctx, http.MethodPut, key, data)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("s3 PUT %s status %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *S3Store) PutStream(ctx context.Context, key string, r io.ReadSeeker, contentLength int64, payloadSHA256, contentType string) error {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return err
	}
	payloadHash := strings.TrimSpace(payloadSHA256)
	if payloadHash == "" {
		payloadHash = "UNSIGNED-PAYLOAD"
	}
	resp, err := s.doStream(ctx, s.streamClient(), http.MethodPut, key, r, contentLength, payloadHash, contentType)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("s3 PUT %s status %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *S3Store) Head(ctx context.Context, key string) (bool, error) {
	resp, err := s.do(ctx, http.MethodHead, key, nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode >= 300 {
		return false, fmt.Errorf("s3 HEAD %s status %d", key, resp.StatusCode)
	}
	return true, nil
}

func (s *S3Store) PresignURL(method, key string, ttl time.Duration) (string, error) {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		return "", fmt.Errorf("method is required")
	}
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	const maxPresignTTL = 7 * 24 * time.Hour
	if ttl > maxPresignTTL {
		ttl = maxPresignTTL
	}

	endpoint := strings.TrimRight(s.cfg.Endpoint, "/")
	cleanKey := strings.TrimLeft(key, "/")
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	basePath := strings.TrimRight(u.Path, "/")
	u.Path = fmt.Sprintf("%s/%s/%s", basePath, s.cfg.Bucket, cleanKey)
	canonicalURI := awsURIEncodePath(u.Path)

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	region := s.cfg.Region
	if region == "" {
		region = "auto"
	}

	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	credential := fmt.Sprintf("%s/%s", s.cfg.AccessKeyID, credentialScope)
	expiresSec := fmt.Sprintf("%d", int(ttl.Seconds()))

	canonicalQuery := strings.Join([]string{
		"X-Amz-Algorithm=AWS4-HMAC-SHA256",
		"X-Amz-Credential=" + awsURIEncodeComponent(credential),
		"X-Amz-Date=" + amzDate,
		"X-Amz-Expires=" + expiresSec,
		"X-Amz-SignedHeaders=host",
	}, "&")

	canonicalHeaders := fmt.Sprintf("host:%s\n", u.Host)
	signedHeaders := "host"
	payloadHash := "UNSIGNED-PAYLOAD"

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	return fmt.Sprintf("%s://%s%s?%s&X-Amz-Signature=%s", u.Scheme, u.Host, canonicalURI, canonicalQuery, signature), nil
}

func (s *S3Store) Delete(ctx context.Context, key string) error {
	resp, err := s.do(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("s3 DELETE %s status %d: %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *S3Store) do(ctx context.Context, method, key string, body []byte) (*http.Response, error) {
	var reader io.Reader
	var contentLength int64
	if body != nil {
		reader = bytes.NewReader(body)
		contentLength = int64(len(body))
	}
	return s.doStream(ctx, s.http, method, key, reader, contentLength, sha256Hex(body), "")
}

func awsURIEncodePath(p string) string {
	if p == "" {
		return "/"
	}
	var b strings.Builder
	b.Grow(len(p) + 16)
	for i := 0; i < len(p); i++ {
		c := p[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func awsURIEncodeComponent(v string) string {
	var b strings.Builder
	b.Grow(len(v) + 16)
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *S3Store) doStream(ctx context.Context, client *http.Client, method, key string, reader io.Reader, contentLength int64, payloadHash, contentType string) (*http.Response, error) {
	endpoint := strings.TrimRight(s.cfg.Endpoint, "/")
	cleanKey := strings.TrimLeft(key, "/")

	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	basePath := strings.TrimRight(u.Path, "/")
	u.Path = fmt.Sprintf("%s/%s/%s", basePath, s.cfg.Bucket, cleanKey)
	canonicalURI := awsURIEncodePath(u.Path)
	u.RawPath = canonicalURI

	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, err
	}
	if reader != nil {
		req.ContentLength = contentLength
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("Host", u.Host)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", u.Host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		u.RawQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+s.cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, s.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, credentialScope, signedHeaders, signature,
	)
	req.Header.Set("Authorization", authHeader)

	return client.Do(req)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}
