package ollama

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOllamaEndpointLoopbackValidation(t *testing.T) {
	u, err := OllamaURL("/api/tags", "http://127.0.0.1:11434")
	if err != nil || u != "http://127.0.0.1:11434/api/tags" {
		t.Fatalf("expected loopback URL, got %q err=%v", u, err)
	}
	u2, err := OllamaURL("/api/generate", "http://localhost:11434/")
	if err != nil || u2 != "http://localhost:11434/api/generate" {
		t.Fatalf("expected localhost URL, got %q err=%v", u2, err)
	}
	if _, err := OllamaEndpoint("https://127.0.0.1:11434"); err == nil {
		t.Fatal("expected https to be rejected")
	}
	if _, err := OllamaEndpoint("http://192.168.1.50:11434"); err == nil {
		t.Fatal("expected non-loopback host to be rejected")
	}
	if _, err := OllamaEndpoint("http://user:pass@127.0.0.1:11434"); err == nil {
		t.Fatal("expected credentials in URL to be rejected")
	}
}

func TestInferenceLeaseAcquireAndRelease(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "lease.db")
	val, err := WithInferenceLease(context.Background(), "ollama-test", func(info LeaseInfo) (string, error) {
		if info.QueueWaitMs < 0 {
			t.Fatalf("unexpected negative QueueWaitMs: %d", info.QueueWaitMs)
		}
		return "ok", nil
	}, LeaseOptions{Path: dbPath, PollMs: 10})
	if err != nil || val != "ok" {
		t.Fatalf("WithInferenceLease failed: val=%q err=%v", val, err)
	}
}

func TestQwenPromptAndSampling(t *testing.T) {
	pNoThink := QwenPrompt("hello", false)
	if !strings.Contains(pNoThink, "<think>\n\n</think>") {
		t.Fatalf("expected empty think block for non-thinking prompt: %q", pNoThink)
	}
	pThink := Qwen35Prompt("hello", true)
	if !strings.Contains(pThink, "<|im_start|>assistant\n<think>\n") {
		t.Fatalf("unexpected qwen3.5 thinking prompt: %q", pThink)
	}
	s := QwenSampling("qwen3.5:9b", false)
	if s["temperature"] == nil || s["top_p"] == nil {
		t.Fatalf("expected sampling parameters, got %+v", s)
	}
	if !IsQwen35Model("qwen3.5:9b") || IsQwen35Model("qwen3:8b") || !IsQwenModel("qwen3:8b") {
		t.Fatal("model family detection mismatch")
	}
}

func TestNormalizeRawReasoning(t *testing.T) {
	body := &GenerateResponse{
		Response: "Thinking Process:\nStep 1\n</think>\n{\"ok\":true}",
	}
	norm, err := NormalizeRawReasoning(body, &Counter{ReasoningOpened: true}, true)
	if err != nil {
		t.Fatalf("NormalizeRawReasoning failed: %v", err)
	}
	if strings.TrimSpace(norm.Response) != `{"ok":true}` {
		t.Fatalf("expected stripped JSON response, got %q", norm.Response)
	}
	if !strings.Contains(norm.Thinking, "Step 1") {
		t.Fatalf("expected captured thinking, got %q", norm.Thinking)
	}
}
