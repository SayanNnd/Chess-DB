package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// staging keeps encrypted big files until they are on Lichess.
type staging interface {
	put(ctx context.Context, id string, data []byte) error
	get(ctx context.Context, id string, offset, length int64) ([]byte, error)
	remove(ctx context.Context, id string) error // succeeds if it does not exist
}

func newStaging(c S3Config, dir string) (staging, error) {
	if c == (S3Config{}) {
		return folder(dir), os.MkdirAll(dir, 0o700)
	}
	if c.Region == "" {
		c.Region = "auto"
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || u.Path != "" && u.Path != "/" || c.Bucket == "" || c.KeyID == "" || c.Secret == "" {
		return nil, errors.New("S3 staging needs an endpoint without a path, a bucket, a key ID and a secret")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname())) {
		return nil, errors.New("the S3 endpoint must use https")
	}
	return &s3{c, u, &http.Client{Timeout: time.Minute}}, nil
}

type folder string

func (f folder) put(_ context.Context, id string, data []byte) error {
	w, err := os.OpenFile(filepath.Join(string(f), id), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return errors.Join(err, w.Sync(), w.Close())
}

func (f folder) get(_ context.Context, id string, offset, length int64) ([]byte, error) {
	r, err := os.Open(filepath.Join(string(f), id))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data := make([]byte, length)
	_, err = r.ReadAt(data, offset)
	return data, err
}

func (f folder) remove(_ context.Context, id string) error {
	if err := os.Remove(filepath.Join(string(f), id)); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// S3Config points to a bucket of any service with the S3 API.
type S3Config struct{ Endpoint, Region, Bucket, KeyID, Secret string }

type s3 struct {
	S3Config
	base *url.URL
	http *http.Client
}

func (s *s3) call(ctx context.Context, method, id string, body []byte, header map[string]string) (*http.Response, error) {
	u := *s.base
	u.Path = "/" + s.Bucket + "/chess-db/" + id // IDs are hex, so nothing needs escaping
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, value := range header {
		req.Header.Set(name, value)
	}
	s.sign(req, body, time.Now().UTC())
	return s.http.Do(req)
}

// sign adds an AWS Signature Version 4.
func (s *s3) sign(req *http.Request, body []byte, at time.Time) {
	sum := sha256.Sum256(body)
	content := hex.EncodeToString(sum[:])
	stamp := at.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", content)
	const signed = "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery,
		"host:" + req.URL.Host, "x-amz-content-sha256:" + content, "x-amz-date:" + stamp, "", signed, content}, "\n")
	scope := strings.Join([]string{stamp[:8], s.Region, "s3", "aws4_request"}, "/")
	sum = sha256.Sum256([]byte(canonical))
	text := strings.Join([]string{"AWS4-HMAC-SHA256", stamp, scope, hex.EncodeToString(sum[:])}, "\n")
	key := []byte("AWS4" + s.Secret)
	for part := range strings.SplitSeq(scope+"/", "/") {
		if part != "" {
			key = mac(key, part)
		}
	}
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%x", s.KeyID, scope, signed, mac(key, text)))
}

func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

func (s *s3) put(ctx context.Context, id string, data []byte) error {
	res, err := s.call(ctx, "PUT", id, data, nil)
	return finished(res, err, http.StatusOK)
}

func (s *s3) get(ctx context.Context, id string, offset, length int64) ([]byte, error) {
	res, err := s.call(ctx, "GET", id, nil, map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)})
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("the staging bucket answered with status %d", res.StatusCode)
	}
	data := make([]byte, length)
	_, err = io.ReadFull(res.Body, data)
	return data, err
}

func (s *s3) remove(ctx context.Context, id string) error {
	res, err := s.call(ctx, "DELETE", id, nil, nil)
	return finished(res, err, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
}

func finished(res *http.Response, err error, fine ...int) error {
	if err != nil {
		return err
	}
	res.Body.Close()
	for _, status := range fine {
		if res.StatusCode == status {
			return nil
		}
	}
	return fmt.Errorf("the staging bucket answered with status %d", res.StatusCode)
}
