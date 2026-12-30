package moderator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// LocalScanner calls an offline local NudeNet (+ optional weapon ONNX) HTTP sidecar.
type LocalScanner struct {
	baseURL    string
	threshold  float64
	httpClient *http.Client
}

// NewLocalScanner creates a client targeting a local scanner URL (e.g. http://127.0.0.1:8787).
func NewLocalScanner(baseURL string, threshold float64) *LocalScanner {
	return &LocalScanner{
		baseURL:   strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		threshold: threshold,
		httpClient: &http.Client{
			Timeout: 25 * time.Second,
		},
	}
}

// Enabled reports whether a local scanner URL is configured.
func (l *LocalScanner) Enabled() bool {
	return l != nil && l.baseURL != ""
}

// Name returns the scanner provider label.
func (l *LocalScanner) Name() string {
	if !l.Enabled() {
		return "disabled"
	}
	return "local-nudenet"
}

// Threshold returns the minimum confidence required to enforce a violation.
func (l *LocalScanner) Threshold() float64 {
	if l.threshold <= 0 {
		return 0.60
	}
	return l.threshold
}

// ScanImage sends raw image bytes to the offline local sidecar (/scan).
func (l *LocalScanner) ScanImage(ctx context.Context, imgBytes []byte, mimeType string) (Result, error) {
	if !l.Enabled() {
		return Result{Safe: true, Category: "none"}, nil
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	url := fmt.Sprintf("%s/scan?threshold=%.2f", l.baseURL, l.Threshold())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(imgBytes))
	if err != nil {
		return Result{}, fmt.Errorf("build local scan request: %w", err)
	}
	req.Header.Set("Content-Type", mimeType)

	resp, err := l.httpClient.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("local scanner request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Result{}, fmt.Errorf("read local scanner response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("local scanner status %d: %s", resp.StatusCode, string(body))
	}

	var res Result
	if err := json.Unmarshal(body, &res); err != nil {
		return Result{}, fmt.Errorf("decode local scanner verdict: %w", err)
	}
	if res.Safe || res.Confidence < l.Threshold() {
		return Result{
			Safe:       true,
			Category:   res.Category,
			Confidence: res.Confidence,
			Reason:     res.Reason,
		}, nil
	}
	return res, nil
}
