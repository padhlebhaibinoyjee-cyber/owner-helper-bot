package moderator

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Result represents the AI safety verdict for a single image/sticker/emoji frame.
type Result struct {
	Safe       bool    `json:"safe"`
	Category   string  `json:"category"`   // "none", "nudity", "guns", "drugs", "gore", "other_violation"
	Confidence float64 `json:"confidence"` // 0.0..1.0
	Reason     string  `json:"reason"`     // Clear English explanation for the owner DM
}

// Scanner analyzes raw media bytes for Telegram-reportable violations (nudity, guns, drugs, gore).
type Scanner interface {
	Enabled() bool
	Name() string
	ScanImage(ctx context.Context, imgBytes []byte, mimeType string) (Result, error)
}

// GeminiScanner uses Google Gemini Vision API to detect nudity, weapons/guns, drugs, and gore.
type GeminiScanner struct {
	apiKey     string
	threshold  float64
	httpClient *http.Client
}

// NewGeminiScanner creates a Gemini-based moderation scanner (disabled when apiKey is empty).
func NewGeminiScanner(apiKey string, threshold float64) *GeminiScanner {
	return &GeminiScanner{
		apiKey:    strings.TrimSpace(apiKey),
		threshold: threshold,
		httpClient: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

// Enabled reports whether a Gemini API key is configured.
func (g *GeminiScanner) Enabled() bool {
	return g != nil && g.apiKey != ""
}

// Name returns the scanner provider label.
func (g *GeminiScanner) Name() string {
	if !g.Enabled() {
		return "disabled"
	}
	return "gemini-vision"
}

// Threshold returns the minimum confidence required to trigger an enforcement action.
func (g *GeminiScanner) Threshold() float64 {
	if g.threshold <= 0 {
		return 0.75
	}
	return g.threshold
}

const safetyPrompt = `You are a strict Telegram group safety moderator.
Analyze this image (photo, sticker, or custom emoji) ONLY for content that puts a Telegram group/channel at risk of being reported or banned:
- Explicit nudity, sexual/pornographic content, NSFW depictions ("nudity")
- Real guns, firearms, weapons, or threats of violence ("guns")
- Illegal drugs, narcotics, drug paraphernalia ("drugs")
- Extreme gore / graphic self-harm ("gore")

Ignore normal memes, harmless cartoons, text jokes, faces, pets, food, games, or ordinary emojis.
Respond ONLY with raw JSON matching this exact schema (no markdown fences):
{"safe": true/false, "category": "none"|"nudity"|"guns"|"drugs"|"gore", "confidence": 0.0-1.0, "reason": "short English explanation"}`

// ScanImage sends the image to Gemini 2.5 Flash for safety classification.
func (g *GeminiScanner) ScanImage(ctx context.Context, imgBytes []byte, mimeType string) (Result, error) {
	if !g.Enabled() {
		return Result{Safe: true, Category: "none"}, nil
	}
	if mimeType == "" {
		mimeType = "image/jpeg"
	}

	payload := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{"text": safetyPrompt},
					{
						"inline_data": map[string]string{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(imgBytes),
						},
					},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      0,
			"responseMimeType": "application/json",
		},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return Result{}, fmt.Errorf("encode gemini payload: %w", err)
	}

	url := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent?key=" + g.apiKey
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return Result{}, fmt.Errorf("build gemini request: %s", g.redact(err.Error()))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("gemini request failed: %s", g.redact(err.Error()))
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return Result{}, fmt.Errorf("read gemini response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, fmt.Errorf("gemini API status %d: %s", resp.StatusCode, g.redact(string(respBytes)))
	}

	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return Result{}, fmt.Errorf("decode gemini envelope: %w", err)
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return Result{Safe: true, Category: "none"}, nil
	}

	rawText := strings.TrimSpace(parsed.Candidates[0].Content.Parts[0].Text)
	rawText = strings.TrimPrefix(rawText, "```json")
	rawText = strings.TrimPrefix(rawText, "```")
	rawText = strings.TrimSuffix(rawText, "```")
	rawText = strings.TrimSpace(rawText)

	var res Result
	if err := json.Unmarshal([]byte(rawText), &res); err != nil {
		return Result{}, fmt.Errorf("decode gemini verdict %q: %w", rawText, err)
	}
	if res.Safe || res.Confidence < g.Threshold() {
		return Result{
			Safe:       true,
			Category:   res.Category,
			Confidence: res.Confidence,
			Reason:     res.Reason,
		}, nil
	}
	return res, nil
}

func (g *GeminiScanner) redact(s string) string {
	if g.apiKey == "" {
		return s
	}
	return strings.ReplaceAll(s, g.apiKey, "<REDACTED>")
}
