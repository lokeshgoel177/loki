package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMultimodalPayloadSerialization_AllProviders(t *testing.T) {
	req := ChatRequest{
		Model: "test-model",
		Messages: []Message{{
			Role: RoleUser,
			Content: []ContentBlock{
				{Type: "text", Text: "describe"},
				{Type: "image", MediaType: "image/png", DataBase64: "AQID"},
				{Type: "document", MediaType: "application/pdf", DataBase64: "JVBERg=="},
			},
		}},
	}

	anth, err := NewAnthropicProvider(AnthropicConfig{APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	ab, err := anth.buildPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ab), `"type":"document"`) || !strings.Contains(string(ab), `"media_type":"image/png"`) {
		t.Fatalf("anthropic payload missing multimodal blocks: %s", string(ab))
	}

	gem, err := NewGeminiProvider(GeminiConfig{APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	gb, err := gem.buildPayload(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gb), `"mimeType":"image/png"`) || !strings.Contains(string(gb), `"mimeType":"application/pdf"`) {
		t.Fatalf("gemini payload missing inlineData: %s", string(gb))
	}

	oai, err := NewOpenAICompatibleProvider(OpenAIConfig{Dialect: "openai", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	ob, err := oai.buildChatPayload("gpt-4.1", req)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(ob, &parsed); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ob), `data:image/png;base64,AQID`) {
		t.Fatalf("openai payload missing data URL: %s", string(ob))
	}
}
