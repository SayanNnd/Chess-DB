// Package chessdb is a small client for the Chess-DB API. A client reaches one
// storage, the one its API key belongs to. The key gives full
// access to it, so keep it secret.
package chessdb

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Error is any answer other than success. /docs lists the codes. If
// waiting helps, RetryAt says until when.
type Error struct {
	Status  int
	Message string    `json:"error"`
	Code    string    `json:"code"`
	RetryAt time.Time `json:"retryAt"`
}

func (e *Error) Error() string { return fmt.Sprintf("chessdb: %d: %s", e.Status, e.Message) }

type Client struct {
	base, key string
	http      *http.Client
}

// New returns a client for a server such as http://127.0.0.1:8347.
func New(server, apiKey string) *Client {
	return &Client{strings.TrimRight(server, "/") + "/api/v1/", apiKey, &http.Client{
		Timeout: 3 * time.Minute, // a write goes to Lichess and back
		// Never carry the key to another host. A redirect becomes an Error instead.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Reply is what one SQL request returned.
type Reply struct {
	Results []Result `json:"results"` // one for every statement
	Commit  uint32   `json:"commit"`  // 0 if nothing changed
	Games   int      `json:"games"`   // chess games that the change took
}

// Result holds rows of nil, json.Number, string or []byte.
type Result struct {
	Columns      []string `json:"columns"`
	Rows         [][]any  `json:"rows"`
	Truncated    bool     `json:"truncated"` // there are more rows than one reply may hold
	Changes      int64    `json:"changes"`
	LastInsertID int64    `json:"lastInsertId"`
}

type blob struct {
	Base64 []byte `json:"base64"`
}

// SQL runs one or more statements as one transaction. Parameters may be nil,
// bool, numbers, string or []byte.
func (c *Client) SQL(ctx context.Context, sql string, params ...any) (reply Reply, err error) {
	sent := make([]any, len(params))
	for i, p := range params {
		if b, ok := p.([]byte); ok {
			p = blob{append([]byte{}, b...)}
		}
		sent[i] = p
	}
	body, err := json.Marshal(map[string]any{"sql": sql, "params": sent})
	if err != nil {
		return reply, err
	}
	_, data, err := c.send(ctx, "POST", "sql", "application/json", body)
	if err != nil {
		return reply, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := d.Decode(&reply); err != nil {
		return reply, err
	}
	for _, r := range reply.Results {
		for _, row := range r.Rows {
			for i, v := range row {
				if b, ok := v.(map[string]any); ok {
					text, _ := b["base64"].(string)
					if row[i], err = base64.StdEncoding.DecodeString(text); err != nil {
						return reply, err
					}
				}
			}
		}
	}
	return reply, nil
}

type File struct {
	Name   string    `json:"name"`
	Type   string    `json:"type"`
	Size   int       `json:"size"`
	Time   time.Time `json:"time"`
	SHA256 string    `json:"sha256"`
	Games  int       `json:"games"`
}

// Files lists the files whose names start with a prefix.
func (c *Client) Files(ctx context.Context, prefix string) ([]File, error) {
	_, data, err := c.send(ctx, "GET", "files?prefix="+url.QueryEscape(prefix), "", nil)
	var list struct{ Files []File }
	if err == nil {
		err = json.Unmarshal(data, &list)
	}
	return list.Files, err
}

// Put stores a file, or replaces it. A big one is refused with status 413 and
// the number of games and days it would take, see PutQueued.
func (c *Client) Put(ctx context.Context, name, contentType string, data []byte) error {
	_, _, err := c.send(ctx, "PUT", filePath(name), contentType, data)
	return err
}

// PutQueued also accepts big files, which the server then sends to Lichess over
// several days. It reports whether that is the case.
func (c *Client) PutQueued(ctx context.Context, name, contentType string, data []byte) (queued bool, err error) {
	status, _, err := c.send(ctx, "PUT", filePath(name)+"?queue=1", contentType, data)
	return status == http.StatusAccepted, err
}

func (c *Client) Get(ctx context.Context, name string) ([]byte, error) {
	_, data, err := c.send(ctx, "GET", filePath(name), "", nil)
	return data, err
}

func (c *Client) Delete(ctx context.Context, name string) error {
	_, _, err := c.send(ctx, "DELETE", filePath(name), "", nil)
	return err
}

func filePath(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "files/" + strings.Join(parts, "/")
}

func (c *Client) send(ctx context.Context, method, path, contentType string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, nil, err
	}
	if res.StatusCode/100 != 2 {
		e := &Error{}
		if json.Unmarshal(data, e) != nil || e.Message == "" {
			e.Message = http.StatusText(res.StatusCode)
		}
		e.Status = res.StatusCode
		return res.StatusCode, nil, e
	}
	return res.StatusCode, data, nil
}
