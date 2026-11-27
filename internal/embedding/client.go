// Package embedding is the HTTP client for the Rust embedding sidecar.
package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// ErrInvalidInput is returned when the sidecar rejects the input itself (HTTP 422, or 413 for an
// oversized image), e.g. an undecodable image. Retrying will not help.
var ErrInvalidInput = errors.New("embedding: invalid input")

type Info struct {
	Model string `json:"model"`
	Dim   int    `json:"dim"`
}

type Result struct {
	Model     string    `json:"model"`
	Dim       int       `json:"dim"`
	Embedding []float32 `json:"embedding"`
}

type Client struct {
	base string
	http *http.Client
}

func New(baseURL string) *Client {
	return &Client{base: baseURL, http: &http.Client{Timeout: 60 * time.Second}}
}

func (c *Client) Info(ctx context.Context) (Info, error) {
	var info Info
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/info", nil)
	if err != nil {
		return info, err
	}
	err = c.do(req, &info)
	if err == nil && (info.Model == "" || info.Dim <= 0) {
		err = fmt.Errorf("embedding: sidecar returned incomplete info %+v", info)
	}
	return info, err
}

func (c *Client) EmbedText(ctx context.Context, text string) (Result, error) {
	body, _ := json.Marshal(map[string]string{"text": text})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/embed/text", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.embed(req)
}

func (c *Client) EmbedImage(ctx context.Context, image []byte) (Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/embed/image", bytes.NewReader(image))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	return c.embed(req)
}

func (c *Client) embed(req *http.Request) (Result, error) {
	var r Result
	if err := c.do(req, &r); err != nil {
		return Result{}, err
	}
	if len(r.Embedding) == 0 || len(r.Embedding) != r.Dim {
		return Result{}, fmt.Errorf("embedding: sidecar returned %d values for dim %d", len(r.Embedding), r.Dim)
	}
	return r, nil
}

func (c *Client) do(req *http.Request, out any) error {
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("embedding: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("embedding: reading response: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnprocessableEntity, resp.StatusCode == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %s", ErrInvalidInput, errorMessage(body))
	case resp.StatusCode/100 != 2:
		return fmt.Errorf("embedding: sidecar returned %s: %s", resp.Status, errorMessage(body))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("embedding: decoding response: %w", err)
	}
	return nil
}

func errorMessage(body []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return e.Error
	}
	s := string(body)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
