package logship

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/siikanen/gokrazy-azure/imds"
)

// Client sends batches to the Azure Monitor Logs Ingestion API.
type Client struct {
	Endpoint, DCR, Stream string
	Tokens                *imds.TokenSource
	HTTP                  *http.Client
}

// Result says what to do with a batch after Send: commit it (OK or Drop) or
// retry it later, after at least RetryAfter.
type Result struct {
	OK, Drop   bool
	RetryAfter time.Duration
	Err        error
}

func (c *Client) Send(ctx context.Context, batch []Record) Result {
	tok, err := c.Tokens.Token(ctx)
	if err != nil {
		return Result{Err: err}
	}
	u, err := url.JoinPath(c.Endpoint, "dataCollectionRules", c.DCR, "streams", c.Stream)
	if err != nil {
		return Result{Err: err}
	}
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	json.NewEncoder(zw).Encode(batch) // strings into memory: cannot fail
	zw.Close()
	req, err := http.NewRequestWithContext(ctx, "POST", u+"?api-version=2023-01-01", &body)
	if err != nil {
		return Result{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Result{Err: fmt.Errorf("ingest: %w", err)}
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	st := resp.StatusCode
	err = fmt.Errorf("ingest: %s: %s", resp.Status, msg)
	switch {
	case st >= 200 && st < 300:
		return Result{OK: true}
	case st == http.StatusUnauthorized || st == http.StatusForbidden:
		c.Tokens.Invalidate()
		return Result{Err: err}
	case st == http.StatusTooManyRequests || st >= 500:
		sec, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return Result{RetryAfter: time.Duration(max(sec, 0)) * time.Second, Err: err}
	case st >= 400:
		return Result{Drop: true, Err: err}
	}
	return Result{Err: err} // 1xx/3xx: unexpected, retry
}
