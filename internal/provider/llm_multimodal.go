package provider

import (
	"strings"

	"github.com/hoxiai/hoxi/internal/llm"
)

func normalizedImageMime(raw string) string {
	m := strings.ToLower(strings.TrimSpace(raw))
	switch m {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return m
	default:
		return "image/jpeg"
	}
}

func buildOpenAIChatMessages(prompt string, images []llm.PromptImage) any {
	if len(images) == 0 {
		return []map[string]string{
			{"role": "user", "content": prompt},
		}
	}
	parts := make([]map[string]any, 0, len(images)+1)
	parts = append(parts, map[string]any{"type": "text", "text": prompt})
	for _, img := range images {
		if strings.TrimSpace(img.Base64) == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"type": "image_url",
			"image_url": map[string]any{
				"url":    "data:" + normalizedImageMime(img.MimeType) + ";base64," + strings.TrimSpace(img.Base64),
				"detail": "high",
			},
		})
	}
	return []map[string]any{
		{"role": "user", "content": parts},
	}
}

func buildOpenAIResponsesInput(prompt string, images []llm.PromptImage) any {
	if len(images) == 0 {
		return prompt
	}
	parts := make([]map[string]any, 0, len(images)+1)
	parts = append(parts, map[string]any{"type": "input_text", "text": prompt})
	for _, img := range images {
		if strings.TrimSpace(img.Base64) == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"type":      "input_image",
			"image_url": "data:" + normalizedImageMime(img.MimeType) + ";base64," + strings.TrimSpace(img.Base64),
			"detail":    "high",
		})
	}
	return []map[string]any{
		{"role": "user", "content": parts},
	}
}

func buildAnthropicMessages(prompt string, images []llm.PromptImage) any {
	if len(images) == 0 {
		return []map[string]string{
			{"role": "user", "content": prompt},
		}
	}
	parts := make([]map[string]any, 0, len(images)+1)
	for _, img := range images {
		if strings.TrimSpace(img.Base64) == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": normalizedImageMime(img.MimeType),
				"data":       strings.TrimSpace(img.Base64),
			},
		})
	}
	parts = append(parts, map[string]any{"type": "text", "text": prompt})
	return []map[string]any{
		{"role": "user", "content": parts},
	}
}

func buildGoogleParts(prompt string, images []llm.PromptImage) any {
	if len(images) == 0 {
		return []map[string]string{
			{"text": prompt},
		}
	}
	parts := make([]map[string]any, 0, len(images)+1)
	parts = append(parts, map[string]any{"text": prompt})
	for _, img := range images {
		if strings.TrimSpace(img.Base64) == "" {
			continue
		}
		parts = append(parts, map[string]any{
			"inlineData": map[string]any{
				"mimeType": normalizedImageMime(img.MimeType),
				"data":     strings.TrimSpace(img.Base64),
			},
		})
	}
	return parts
}
