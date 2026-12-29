package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("Examples failed:\n%v", err)
	}
}

// run executes every example and reports all failures, so a wrong key or endpoint ends in a non-zero exit.
func run() error {
	fmt.Println("=== Anthropic Claude Provider Examples ===")
	var errs []error
	for i, example := range []struct {
		name string
		run  func() error
	}{
		{"Basic Configuration", basicExample},
		{"Using Different Models", modelExample},
		{"Streaming Responses", streamingExample},
		{"Multi-turn Conversation", conversationExample},
		{"Token Usage Tracking", tokenUsageExample},
		{"Error Handling", errorHandlingExample},
	} {
		fmt.Printf("\nExample %d: %s\n", i+1, example.name)
		if err := example.run(); err != nil {
			errs = append(errs, fmt.Errorf("example %d (%s): %w", i+1, example.name, err))
		}
	}
	return errors.Join(errs...)
}

// newProvider applies the same endpoint to every example, so a gateway key is never sent elsewhere.
// When ANTHROPIC_API_BASE_URL is empty, the provider reads ANTHROPIC_BASE_URL, then uses the official endpoint.
func newProvider(apiKey string, opts ...llm.ClientOption) (*providers.AnthropicProvider, error) {
	return providers.NewAnthropicWithOptions(append([]llm.ClientOption{
		llm.WithBaseURL(os.Getenv("ANTHROPIC_API_BASE_URL")),
		llm.WithAPIKey(apiKey),
		llm.WithTimeout(60 * time.Second),
	}, opts...)...)
}

// Example 1: Basic Configuration
func basicExample() error {
	// Initialize provider with API key from environment
	provider, err := newProvider(
		os.Getenv("ANTHROPIC_API_KEY"),
		llm.WithModel("claude-opus-5-5"), // Optional: defaults to claude-opus-5-5
	)
	if err != nil {
		return fmt.Errorf("create provider: %w", err)
	}

	// Create a simple completion request
	ctx := context.Background()
	resp, err := llm.Complete(ctx, provider, &llm.CompletionRequest{
		Messages: []llm.Message{
			{Role: "user", Content: "What is the capital of France?"},
		},
	})
	if err != nil {
		return err
	}

	fmt.Printf("Response: %s\n", resp.Content)
	fmt.Printf("Model: %s\n", resp.Model)
	fmt.Printf("Tokens Used: %d\n", resp.TokensUsed)
	return nil
}

// Example 2: Using Different Models
func modelExample() error {
	models := []string{
		"claude-opus-5-5",   // Most capable Opus
		"claude-sonnet-5-5", // Balanced
		"claude-haiku-5-5",  // Fastest
	}

	var errs []error
	for _, model := range models {
		provider, err := newProvider(os.Getenv("ANTHROPIC_API_KEY"), llm.WithModel(model))
		if err != nil {
			errs = append(errs, fmt.Errorf("create provider for %s: %w", model, err))
			continue
		}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		resp, err := llm.Complete(ctx, provider, &llm.CompletionRequest{
			Messages: []llm.Message{
				{Role: "user", Content: "Say hello in one word."},
			},
			MaxTokens: 50,
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", model, err))
			continue
		}

		fmt.Printf("Model: %s\n", model)
		fmt.Printf("Response: %s\n", resp.Content)
		fmt.Printf("Tokens: %d\n\n", resp.TokensUsed)
	}
	return errors.Join(errs...)
}

// Example 3: Streaming Responses
func streamingExample() error {
	provider, err := newProvider(os.Getenv("ANTHROPIC_API_KEY"))
	if err != nil {
		return fmt.Errorf("create provider: %w", err)
	}

	ctx := context.Background()
	stream, err := provider.CompleteStream(ctx, &llm.CompletionRequest{Messages: []llm.Message{llm.UserMessage("Write a haiku about programming.")}})
	if err != nil {
		return err
	}

	fmt.Print("Streaming response: ")
	for chunk := range stream {
		if chunk.Error != nil {
			fmt.Println()
			return chunk.Error
		}
		fmt.Print(chunk.Delta)
	}
	fmt.Println()
	return nil
}

// Example 4: Multi-turn Conversation
func conversationExample() error {
	provider, err := newProvider(os.Getenv("ANTHROPIC_API_KEY"), llm.WithMaxTokens(1000))
	if err != nil {
		return fmt.Errorf("create provider: %w", err)
	}

	// Conversation history
	messages := []llm.Message{
		{Role: "user", Content: "My name is Alice. What's the weather like?"},
	}

	ctx := context.Background()

	// First turn
	resp1, err := llm.Complete(ctx, provider, &llm.CompletionRequest{
		Messages: messages,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Assistant: %s\n\n", resp1.Content)

	// Add response to history
	messages = append(messages, llm.Message{
		Role:    constants.RoleAssistant,
		Content: resp1.Content,
	})

	// Second turn - reference earlier context
	messages = append(messages, llm.Message{
		Role:    constants.RoleUser,
		Content: "Do you remember my name?",
	})

	resp2, err := llm.Complete(ctx, provider, &llm.CompletionRequest{
		Messages: messages,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Assistant: %s\n", resp2.Content)
	return nil
}

// Example 5: Token Usage Tracking
func tokenUsageExample() error {
	provider, err := newProvider(os.Getenv("ANTHROPIC_API_KEY"))
	if err != nil {
		return fmt.Errorf("create provider: %w", err)
	}

	ctx := context.Background()
	resp, err := llm.Complete(ctx, provider, &llm.CompletionRequest{
		Messages: []llm.Message{
			{Role: "user", Content: "Explain quantum computing in 50 words."},
		},
		MaxTokens: 100,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Response: %s\n\n", resp.Content)
	fmt.Println("Token Usage:")
	if resp.Usage != nil {
		fmt.Printf("  Prompt Tokens: %d\n", resp.Usage.PromptTokens)
		fmt.Printf("  Completion Tokens: %d\n", resp.Usage.CompletionTokens)
		fmt.Printf("  Total Tokens: %d\n", resp.Usage.TotalTokens)
	}
	fmt.Printf("  Finish Reason: %s\n", resp.FinishReason)
	return nil
}

// Example 6: Error Handling
func errorHandlingExample() error {
	// Example with invalid API key
	provider, err := newProvider("invalid-key")
	if err != nil {
		return fmt.Errorf("create provider: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err = llm.Complete(ctx, provider, &llm.CompletionRequest{
		Messages: []llm.Message{
			{Role: "user", Content: "Test"},
		},
	})
	if err != nil {
		fmt.Printf("API error (expected): %v\n", err)
		// In production, you would handle specific error types:
		// - Invalid API key (401)
		// - Rate limit (429)
		// - Server error (500+)
		// - Context timeout
	}
	return nil
}
