// Package llm is the narrow contract for Hoxi-internal, single-shot LLM calls
// (session titles, commit messages, prompt rewrites).
//
// It is a foundation package: provider.Service implements Client on top of its
// credential resolution and callSimpleLLM, and the gateway injects that Client
// into the domain packages that own each feature, so they never import
// provider. Every call goes straight to the user-configured provider; callers
// must not send session content anywhere else.
package llm

import (
	"context"
	"errors"
	"time"
)

// ErrUnavailable reports that no model with an HTTP endpoint is configured.
var ErrUnavailable = errors.New("no model is available")

// MediaQuotaError represents an upstream HTTP 402 / quota / balance rejection
// during media generation, preserving any structured balance, cost, currency,
// or plan tier metadata returned by the provider gateway.
type MediaQuotaError struct {
	StatusCode    int
	Code          string
	Message       string
	Currency      string
	Tier          string
	Balance       *float64
	EstimatedCost *float64
}

func (e *MediaQuotaError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return "HTTP 402: Insufficient balance"
}

// Client issues one bounded, non-streaming completion.
type Client interface {
	// Resolve maps request hints (empty or "auto" IDs, optional baseURL and
	// npm overrides from the UI) to a concrete model.
	Resolve(providerID, modelID, baseURL, npm string) Target
	// Complete sends prompt to target and returns the model's text answer.
	// It returns ErrUnavailable when target is not Ready.
	Complete(ctx context.Context, target Target, req Request) (string, error)
}

// Target is a resolved model. BaseURL and NPM carry the caller's overrides
// back to Complete; credentials never leave the provider package.
type Target struct {
	ProviderID string
	ModelID    string
	BaseURL    string
	NPM        string
	// HasEndpoint is true when the provider resolves to an http(s) endpoint.
	HasEndpoint bool
}

// HasModel reports whether both provider and model are known.
func (t Target) HasModel() bool { return t.ProviderID != "" && t.ModelID != "" }

// Ready reports whether Complete can be attempted.
func (t Target) Ready() bool { return t.HasModel() && t.HasEndpoint }

// Purpose selects the connection profile for a request.
type Purpose int

const (
	// PurposeInteractive is for UI-blocking helpers that should fail fast.
	PurposeInteractive Purpose = iota
)

// PromptImage carries a base64-encoded image attached to a single-shot
// multimodal completion (for example, BYOK visual GUI grounding).
type PromptImage struct {
	MimeType string
	Base64   string
}

// Request is one completion prompt with its sampling budget.
type Request struct {
	Prompt      string
	Images      []PromptImage
	MaxTokens   int
	Temperature float64
	Timeout     time.Duration
	Purpose     Purpose
	// ReasoningEffort asks reasoning models to disable ("none") or reduce ("low")
	// internal deliberation so lightweight calls stay fast and fit MaxTokens.
	// Providers that reject the parameter are downgraded ("none" -> "low" -> omitted).
	ReasoningEffort string
}
