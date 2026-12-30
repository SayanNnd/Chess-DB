// Package chessdb is a minimal client for the Chess_DB HTTP API.
package chessdb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Error is returned for any non-success response.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("chessdb: %d: %s", e.Status, e.Message) }

type Client struct {
	base, token string
	http        *http.Client
}

func New(baseURL, token string) *Client {
	return &Client{strings.TrimRight(baseURL, "/"), token, &http.Client{
		Timeout: 30 * time.Second,
		// Never carry the token to another host; a 3xx surfaces as an Error instead.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Put stores value under key and reports whether the key was created rather than replaced.
func (c *Client) Put(ctx context.Context, key string, value []byte, contentType string) (created bool, err error) {
	status, _, _, err := c.send(ctx, http.MethodPut, key, value, contentType)
	return status == http.StatusCreated, err
}

func (c *Client) Get(ctx context.Context, key string) (value []byte, contentType string, err error) {
	_, value, contentType, err = c.send(ctx, http.MethodGet, key, nil, "")
	return value, contentType, err
}

func (c *Client) Delete(ctx context.Context, key string) error {
	_, _, _, err := c.send(ctx, http.MethodDelete, key, nil, "")
	return err
}

func (c *Client) send(ctx context.Context, method, key string, body []byte, contentType string) (int, []byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/v1/keys/"+url.PathEscape(key), bytes.NewReader(body))
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, nil, "", err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var detail struct{ Error string }
		if json.Unmarshal(data, &detail) != nil || detail.Error == "" {
			detail.Error = http.StatusText(res.StatusCode)
		}
		return res.StatusCode, nil, "", &Error{res.StatusCode, detail.Error}
	}
	return res.StatusCode, data, res.Header.Get("Content-Type"), nil
}
