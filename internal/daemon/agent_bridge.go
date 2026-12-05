package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/lokeshgoel177/loki/internal/agent"
	"github.com/lokeshgoel177/loki/internal/agents"
	"github.com/lokeshgoel177/loki/internal/auth"
	"github.com/lokeshgoel177/loki/internal/commands"
	lokictx "github.com/lokeshgoel177/loki/internal/context"
	"github.com/lokeshgoel177/loki/internal/events"
	"github.com/lokeshgoel177/loki/internal/llm"
	"github.com/lokeshgoel177/loki/internal/runtime"
	"github.com/lokeshgoel177/loki/internal/session"
	"github.com/lokeshgoel177/loki/internal/skills"
	"github.com/lokeshgoel177/loki/internal/snapshot"
	"github.com/lokeshgoel177/loki/internal/store"
	"github.com/lokeshgoel177/loki/internal/tools"
)

const defaultModel = "claude-sonnet-4-20250514"

// providerBridge adapts llm.Provider to agent.LLMProvider and records token/cost telemetry.
type providerBridge struct {
	provider      llm.Provider
	providerName  string
	model         string
	systemPrompt  string
	thinkingLevel llm.ThinkingLevel
	agentsMD      string
	sessionID     string
	broker        *events.EventBroker
	store         *store.Store
	registry      *llm.ModelRegistry
}

func (b *providerBridge) StreamChat(ctx context.Context, messages []agent.ChatMessage, defs []agent.ToolDefinition) (<-chan agent.StreamChunk, error) {
	llmMsgs := make([]llm.Message, len(messages))
	for i, m := range messages {
		blocks := make([]llm.ContentBlock, len(m.Content))
		for j, blk := range m.Content {
			blocks[j] = llm.ContentBlock{
				Type:       string(blk.Type),
				Text:       blk.Text,
				MediaType:  blk.MediaType,
				DataBase64: blk.DataBase64,
				Filename:   blk.Filename,
				ID:         blk.ID,
				Name:       blk.Name,
				Input:      blk.Input,
				ToolUseID:  blk.ToolUseID,
				Content:    blk.Content,
				IsError:    blk.IsError,
			}
		}
		llmMsgs[i] = llm.Message{
			Role:    llm.Role(m.Role),
			Content: blocks,
		}
	}

	llmTools := make([]llm.ToolSchema, len(defs))
	for i, d := range defs {
		llmTools[i] = llm.ToolSchema{
			Name:        d.Name,
			Description: d.Description,
			InputSchema: d.InputSchema,
		}
	}

	sysPrompt := strings.TrimSpace(b.systemPrompt)
	if sysPrompt == "" {
		sysPrompt = "You are Loki, a helpful coding assistant."
	}

	ch, err := b.provider.StreamChat(ctx, llm.ChatRequest{
		Model:         b.model,
		SystemPrompt:  sysPrompt,
		AgentsMD:      b.agentsMD,
		Tools:         llmTools,
		Messages:      llmMsgs,
		ThinkingLevel: b.thinkingLevel,
	})
	if err != nil {
		return nil, err
	}

	out := make(chan agent.StreamChunk, 32)
	go func() {
		defer close(out)
		var latestUsage *llm.TokenUsage
		for chunk := range ch {
			switch chunk.Type {
			case llm.ChunkTextDelta:
				out <- agent.StreamChunk{Type: "text_delta", DeltaText: chunk.DeltaText}
			case llm.ChunkThinkingDelta:
				out <- agent.StreamChunk{Type: "thinking_delta", DeltaThinking: chunk.DeltaThinking}
			case llm.ChunkUsage:
				if chunk.Usage != nil {
					u := *chunk.Usage
					latestUsage = &u
					out <- agent.StreamChunk{
						Type: "usage",
						Usage: &agent.TokenUsage{
							InputTokens:              u.InputTokens,
							OutputTokens:             u.OutputTokens,
							ThinkingTokens:           u.ThinkingTokens,
							CacheCreationInputTokens: u.CacheCreationInputTokens,
							CacheReadInputTokens:     u.CacheReadInputTokens,
						},
					}
				}
			case llm.ChunkToolUse:
				if chunk.ToolCall != nil {
					out <- agent.StreamChunk{
						Type: "tool_call_delta",
						ToolCall: &agent.ToolUseCall{
							ID:        chunk.ToolCall.ID,
							Name:      chunk.ToolCall.Name,
							InputJSON: chunk.ToolCall.InputJSON,
						},
					}
				}
			case llm.ChunkStop:
				if latestUsage != nil {
					b.recordUsage(*latestUsage)
				}
				out <- agent.StreamChunk{Type: "stop", StopReason: chunk.StopReason}
			case llm.ChunkError:
				out <- agent.StreamChunk{Error: chunk.Err}
			}
		}
	}()
	return out, nil
}

var usageSeq atomic.Uint64

func (b *providerBridge) recordUsage(u llm.TokenUsage) {
	reg := b.registry
	if reg == nil {
		reg = llm.NewDefaultModelRegistry()
	}
	ref := b.model
	if b.providerName != "" && !strings.Contains(ref, "/") {
		ref = b.providerName + "/" + b.model
	}
	costUSD := reg.EstimateCostUSD(ref, u)

	if b.store != nil && b.sessionID != "" {
		_ = b.store.RecordUsage(context.Background(), store.UsageRecord{
			ID:               fmt.Sprintf("use-%s-%d", b.sessionID, usageSeq.Add(1)),
			SessionID:        b.sessionID,
			Provider:         b.providerName,
			Model:            b.model,
			InputTokens:      u.InputTokens,
			OutputTokens:     u.OutputTokens,
			CacheReadTokens:  u.CacheReadInputTokens,
			CacheWriteTokens: u.CacheCreationInputTokens,
			ThinkingTokens:   u.ThinkingTokens,
			CostUSD:          costUSD,
		})
	}
	if b.broker != nil && b.sessionID != "" {
		_, _ = b.broker.Publish(fmt.Sprintf("session.%s.usage.updated", b.sessionID), b.sessionID, map[string]any{
			"session_id":      b.sessionID,
			"model":           b.model,
			"input_tokens":    u.InputTokens,
			"output_tokens":   u.OutputTokens,
			"thinking_tokens": u.ThinkingTokens,
			"cache_read":      u.CacheReadInputTokens,
			"cost_usd":        costUSD,
		})
	}
}

func selectProviderFromEnv() (llm.Provider, string, error) {
	return selectProvider("")
}

type providerCandidate struct {
	name    string
	envVars []string
	defMod  string
}

var openaiEnvCandidates = []providerCandidate{
	{name: "openai", envVars: []string{"OPENAI_API_KEY"}, defMod: "gpt-4.1"},
	{name: "openrouter", envVars: []string{"OPENROUTER_API_KEY"}, defMod: "anthropic/claude-sonnet-4"},
	{name: "groq", envVars: []string{"GROQ_API_KEY"}, defMod: "llama-3.3-70b-versatile"},
	{name: "deepseek", envVars: []string{"DEEPSEEK_API_KEY"}, defMod: "deepseek-chat"},
	{name: "xai", envVars: []string{"XAI_API_KEY"}, defMod: "grok-3"},
	{name: "together", envVars: []string{"TOGETHER_API_KEY"}, defMod: "meta-llama/Llama-3.3-70B-Instruct-Turbo"},
	{name: "fireworks", envVars: []string{"FIREWORKS_API_KEY"}, defMod: "accounts/fireworks/models/deepseek-r1"},
	{name: "mistral", envVars: []string{"MISTRAL_API_KEY"}, defMod: "mistral-large-latest"},
}

func selectProvider(configDir string) (llm.Provider, string, error) {
	var vault *auth.Vault
	if configDir != "" {
		if v, err := auth.OpenVault(filepath.Join(configDir, "auth.json"), ""); err == nil {
			vault = v
		}
	}

	modelOverride := strings.TrimSpace(os.Getenv("LOKI_MODEL"))
	requestedProvider := ""
	if idx := strings.Index(modelOverride, "/"); idx > 0 {
		prefix := strings.ToLower(modelOverride[:idx])
		switch prefix {
		case "anthropic", "gemini", "google", "openai", "azure", "openrouter", "groq",
			"together", "fireworks", "deepseek", "xai", "mistral", "ollama", "vllm", "lmstudio",
			"bedrock", "vertex":
			requestedProvider = prefix
			modelOverride = modelOverride[idx+1:]
		}
	}

	tryProvider := func(name string) (llm.Provider, string, bool, error) {
		switch name {
		case "gemini", "google":
			if key := vault.ResolveAPIKey("gemini", "GEMINI_API_KEY", "GOOGLE_API_KEY"); key != "" {
				p, err := llm.NewGeminiProvider(llm.GeminiConfig{APIKey: key})
				if err != nil {
					return nil, "", false, err
				}
				m := "gemini-2.5-flash"
				if modelOverride != "" {
					m = modelOverride
				}
				return p, m, true, nil
			}
		case "anthropic":
			if key := vault.ResolveAPIKey("anthropic", "ANTHROPIC_API_KEY"); key != "" {
				p, err := llm.NewAnthropicProvider(llm.AnthropicConfig{APIKey: key})
				if err != nil {
					return nil, "", false, err
				}
				m := defaultModel
				if modelOverride != "" {
					m = modelOverride
				}
				return p, m, true, nil
			}
		case "bedrock":
			ak := strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID"))
			sk := strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY"))
			if ak != "" && sk != "" {
				p, err := llm.NewBedrockProvider(llm.BedrockConfig{
					Region:          firstNonEmpty(os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION"), "us-east-1"),
					AccessKeyID:     ak,
					SecretAccessKey: sk,
					SessionToken:    os.Getenv("AWS_SESSION_TOKEN"),
				})
				if err != nil {
					return nil, "", false, err
				}
				m := "anthropic.claude-sonnet-4-20250514-v1:0"
				if modelOverride != "" {
					m = modelOverride
				}
				return p, m, true, nil
			}
		case "vertex":
			proj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT"))
			tok := vault.ResolveAPIKey("vertex", "VERTEX_ACCESS_TOKEN", "GOOGLE_OAUTH_ACCESS_TOKEN")
			if proj != "" && tok != "" {
				p, err := llm.NewVertexProvider(llm.VertexConfig{
					ProjectID:   proj,
					Location:    firstNonEmpty(os.Getenv("GOOGLE_CLOUD_LOCATION"), "us-central1"),
					AccessToken: tok,
				})
				if err != nil {
					return nil, "", false, err
				}
				m := "gemini-2.5-flash"
				if modelOverride != "" {
					m = modelOverride
				}
				return p, m, true, nil
			}
		case "ollama":
			host := strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
			if host != "" || requestedProvider == "ollama" {
				baseURL := host
				if baseURL != "" && !strings.HasSuffix(baseURL, "/v1") {
					baseURL = strings.TrimRight(baseURL, "/") + "/v1"
				}
				p, err := llm.NewOpenAICompatibleProvider(llm.OpenAIConfig{
					Dialect: "ollama",
					BaseURL: baseURL,
				})
				if err != nil {
					return nil, "", false, err
				}
				m := "qwen2.5-coder:7b"
				if modelOverride != "" {
					m = modelOverride
				}
				return p, m, true, nil
			}
		default:
			for _, cand := range openaiEnvCandidates {
				if cand.name != name {
					continue
				}
				if key := vault.ResolveAPIKey(cand.name, cand.envVars...); key != "" {
					p, err := llm.NewOpenAICompatibleProvider(llm.OpenAIConfig{
						Dialect: cand.name,
						APIKey:  key,
					})
					if err != nil {
						return nil, "", false, err
					}
					m := cand.defMod
					if modelOverride != "" {
						m = modelOverride
					}
					return p, m, true, nil
				}
			}
		}
		return nil, "", false, nil
	}

	if requestedProvider != "" {
		p, m, ok, err := tryProvider(requestedProvider)
		if err != nil {
			return nil, "", err
		}
		if ok {
			return p, m, nil
		}
	}

	order := []string{"gemini", "anthropic", "openai", "openrouter", "groq", "deepseek", "xai", "together", "fireworks", "mistral", "bedrock", "vertex", "ollama"}
	for _, name := range order {
		p, m, ok, err := tryProvider(name)
		if err != nil {
			return nil, "", err
		}
		if ok {
			return p, m, nil
		}
	}

	return nil, "", nil
}

func expandPromptTemplate(ctx context.Context, prompt, workDir, configDir string, discoveredSkills []skills.Skill) string {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, "/") {
		return prompt
	}
	parts := strings.SplitN(trimmed[1:], " ", 2)
	cmdName := strings.TrimSpace(parts[0])
	rawArgs := ""
	if len(parts) > 1 {
		rawArgs = strings.TrimSpace(parts[1])
	}
	if strings.HasPrefix(strings.ToLower(cmdName), "skill:") {
		skillName := strings.TrimPrefix(cmdName, "skill:")
		for _, sk := range discoveredSkills {
			if strings.EqualFold(sk.Name, skillName) {
				if body, err := skills.LoadFull(sk); err == nil {
					if rawArgs != "" {
						return body + "\n\nUser request:\n" + rawArgs
					}
					return body
				}
			}
		}
	}
	for _, tpl := range commands.Discover(workDir, workDir, configDir) {
		if strings.EqualFold(tpl.Name, cmdName) {
			return commands.Render(ctx, tpl, rawArgs, workDir, true)
		}
	}
	return prompt
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (s *Server) runSessionPrompt(sess *session.Session, prompt string) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()

		configDir := ""
		if s.cfg != nil {
			configDir = s.cfg.ConfigDir
		}

		primaryMode := agents.ModeBuild
		if rawMode, ok := sess.GetMetadata("primary_mode"); ok {
			if ms, ok := rawMode.(string); ok && ms == string(agents.ModePlan) {
				primaryMode = agents.ModePlan
			}
		}
		profiles := agents.Discover(sess.WorkingDir, sess.WorkingDir, configDir)
		activeProfile := profiles[string(primaryMode)]
		if matched, stripped, ok := agents.ResolveMention(prompt, profiles); ok {
			activeProfile = matched
			prompt = stripped
		}

		// Dispatch external/graph runtime cleanly if selected by profile or session metadata.
		extRuntimeID := activeProfile.Runtime
		if extRuntimeID == "" {
			if v, ok := sess.GetMetadata("runtime"); ok {
				extRuntimeID, _ = v.(string)
			}
		}
		if extRuntimeID != "" && extRuntimeID != "native" && s.runtimes != nil {
			if extRT, ok := s.runtimes.Get(extRuntimeID); ok {
				sess.SetMetadata("runtime", extRuntimeID)
				evCh, err := extRT.StartRun(sess.Context(), runtime.RunRequest{
					SessionID:   sess.ID,
					ThreadID:    sess.ID,
					AssistantID: activeProfile.Name,
					WorkingDir:  sess.WorkingDir,
					Prompt:      prompt,
				})
				if err != nil {
					_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
						"session_id": sess.ID,
						"error":      err.Error(),
					})
					return
				}
				_, intr, runErr := runtime.BridgeEventsToBroker(s.broker, sess.ID, evCh)
				if runErr != nil {
					_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
						"session_id": sess.ID,
						"error":      runErr.Error(),
					})
					return
				}
				if intr == nil {
					_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
						"session_id": sess.ID,
					})
				}
				return
			}
		}

		provider, model, err := selectProvider(configDir)
		if err != nil {
			slog.Error("failed to initialize LLM provider", "session_id", sess.ID, "error", err)
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"error":      err.Error(),
			})
			return
		}
		if provider == nil {
			slog.Warn("no LLM API key configured in agentd environment", "session_id", sess.ID)
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.message.delta", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"delta":      "No LLM API key configured. Set GEMINI_API_KEY (or GOOGLE_API_KEY / ANTHROPIC_API_KEY) and restart agentd.",
			})
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
			})
			return
		}
		if activeProfile.Model != "" {
			model = activeProfile.Model
		}

		slog.Info("running session prompt", "session_id", sess.ID, "model", model, "working_dir", sess.WorkingDir)

		agentsMD, _, _ := lokictx.LoadAgentsMD(sess.WorkingDir, sess.WorkingDir, s.cfg.ConfigDir)
		discoveredSkills := skills.Discover(sess.WorkingDir, sess.WorkingDir, configDir)
		if skillSummary := skills.FormatAvailablePrompt(discoveredSkills); skillSummary != "" {
			if agentsMD != "" {
				agentsMD += "\n\n"
			}
			agentsMD += skillSummary
		}

		// Expand /skill:<name> or Markdown slash command templates before entering the ReAct loop.
		prompt = expandPromptTemplate(s.ctx, prompt, sess.WorkingDir, configDir, discoveredSkills)

		todoStore := tools.NewTodoStore(sess.ID, s.broker)
		reg := tools.NewExpandedRegistry(sess.WorkingDir, todoStore)
		if len(discoveredSkills) > 0 {
			reg.Register(tools.NewLoadSkillTool(discoveredSkills))
		}
		if s.cfg != nil {
			formatter := tools.NewFormatterRunner(s.cfg.ConfigDir)
			reg.AddPostWriteHook(func(ctx context.Context, filePath string) string {
				return formatter.FormatFile(ctx, filePath)
			})
		}
		if s.lspMgr != nil {
			reg.Register(tools.NewLspTool(sess.WorkingDir, s.lspMgr))
			workDir := sess.WorkingDir
			reg.AddPostWriteHook(func(ctx context.Context, filePath string) string {
				diag := s.lspMgr.PostEditDiagnostics(ctx, workDir, filePath)
				if diag == "" {
					return ""
				}
				return "[LSP Diagnostics]\n" + diag
			})
		}
		thinkingLevel := llm.ThinkingLevel(strings.TrimSpace(os.Getenv("LOKI_THINKING_LEVEL")))
		if activeProfile.ThinkingLevel != "" {
			thinkingLevel = llm.ThinkingLevel(activeProfile.ThinkingLevel)
		}
		if rawTL, ok := sess.GetMetadata("thinking_level"); ok {
			if tl, ok := rawTL.(string); ok && tl != "" {
				thinkingLevel = llm.ThinkingLevel(tl)
			}
		}
		bridge := &providerBridge{
			provider:      provider,
			model:         model,
			systemPrompt:  activeProfile.SystemPrompt,
			thinkingLevel: thinkingLevel,
			agentsMD:      agentsMD,
			sessionID:     sess.ID,
			broker:        s.broker,
			store:         s.store,
			registry:      llm.NewDefaultModelRegistry(),
		}
		filteredDefs := agents.FilterToolDefinitions(reg.Definitions(), activeProfile, primaryMode)
		filteredExec := agents.NewModeFilteredExecutor(reg, activeProfile, primaryMode)
		eng := agent.NewEngine(bridge, filteredExec, s.broker, filteredDefs)

		var history []agent.ChatMessage
		for _, item := range sess.History() {
			if msg, ok := item.(agent.ChatMessage); ok {
				history = append(history, msg)
			}
		}
		if len(history) == 0 && s.store != nil {
			if branchMsgs, err := s.store.LinearizeBranch(s.ctx, sess.ID, ""); err == nil {
				for _, bm := range branchMsgs {
					role := agent.RoleUser
					if bm.Role == "assistant" {
						role = agent.RoleAssistant
					}
					text := bm.Content
					var unq string
					if json.Unmarshal([]byte(bm.Content), &unq) == nil {
						text = unq
					}
					history = append(history, agent.ChatMessage{
						Role:    role,
						Content: []agent.ContentBlock{{Type: agent.BlockTypeText, Text: text}},
					})
				}
			}
		}

		var snapStore *snapshot.Store
		var preTreeOID string
		if s.cfg != nil && s.cfg.LokiDir != "" && sess.WorkingDir != "" {
			snapStore = snapshot.NewStore(s.cfg.LokiDir)
			if oid, serr := snapStore.Capture(s.ctx, sess.WorkingDir); serr == nil {
				preTreeOID = oid
			}
		}

		updated, runErr := eng.RunTurn(sess.Context(), sess, history, prompt)
		if runErr != nil {
			slog.Error("session prompt failed", "session_id", sess.ID, "error", runErr)
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"error":      runErr.Error(),
			})
			return
		}
		slog.Info("session prompt finished", "session_id", sess.ID)

		// Drain any queued follow-up prompts sequentially before marking session finished.
		for {
			nextPrompt, ok := sess.DequeueFollowUp()
			if !ok {
				break
			}
			_, _ = s.broker.Publish(fmt.Sprintf("session.%s.queue.delivered", sess.ID), sess.ID, map[string]any{
				"session_id": sess.ID,
				"mode":       "follow_up",
				"prompt":     nextPrompt,
			})
			updated, runErr = eng.RunTurn(sess.Context(), sess, updated, nextPrompt)
			if runErr != nil {
				slog.Error("follow-up prompt failed", "session_id", sess.ID, "error", runErr)
				_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.failed", sess.ID), sess.ID, map[string]any{
					"session_id": sess.ID,
					"error":      runErr.Error(),
				})
				return
			}
		}

		rawHist := make([]any, len(updated))
		for i, m := range updated {
			rawHist[i] = m
		}
		sess.SetHistory(rawHist)

		if s.store != nil {
			nodeID := fmt.Sprintf("%s-u-%d", sess.ID, len(updated))
			b, _ := json.Marshal(prompt)
			_ = s.store.AppendMessage(s.ctx, store.MessageRecord{
				ID:        nodeID,
				SessionID: sess.ID,
				Role:      "user",
				Content:   string(b),
			})
			if snapStore != nil && preTreeOID != "" {
				if postTreeOID, serr := snapStore.Capture(s.ctx, sess.WorkingDir); serr == nil {
					_ = s.store.RecordSnapshot(s.ctx, store.SnapshotRecord{
						SessionID:   sess.ID,
						NodeID:      nodeID,
						PreTreeOID:  preTreeOID,
						PostTreeOID: postTreeOID,
					})
				}
			}
		}

		_, _ = s.broker.Publish(fmt.Sprintf("session.%s.session.finished", sess.ID), sess.ID, map[string]any{
			"session_id": sess.ID,
		})
	}()
}
