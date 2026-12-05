package context

import (
	stdctx "context"
	"sync"

	"github.com/lokeshgoel177/loki/internal/llm"
)

// BeforeAgentStartHook allows extensions to adjust the system prompt / injected rules before a turn starts.
type BeforeAgentStartHook func(ctx stdctx.Context, sysPrompt, userPrompt string) (newSysPrompt, newUserPrompt string, err error)

// ContextTransformHook transforms or filters conversation messages immediately before LLM submission.
type ContextTransformHook func(ctx stdctx.Context, msgs []llm.Message) ([]llm.Message, error)

// BeforeCompactHook overrides or augments default LLM summarization during compaction.
type BeforeCompactHook func(ctx stdctx.Context, history []llm.Message, focusArea string) (handled bool, result CompactionResult, err error)

// HookRegistry stores pluggable Pi-style context engineering & compaction callbacks.
type HookRegistry struct {
	mu           sync.RWMutex
	beforeStart  []BeforeAgentStartHook
	transforms   []ContextTransformHook
	beforeComp   []BeforeCompactHook
}

// NewHookRegistry creates an empty HookRegistry.
func NewHookRegistry() *HookRegistry {
	return &HookRegistry{}
}

func (r *HookRegistry) OnBeforeAgentStart(fn BeforeAgentStartHook) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.beforeStart = append(r.beforeStart, fn)
	r.mu.Unlock()
}

func (r *HookRegistry) OnContextTransform(fn ContextTransformHook) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.transforms = append(r.transforms, fn)
	r.mu.Unlock()
}

func (r *HookRegistry) OnBeforeCompact(fn BeforeCompactHook) {
	if fn == nil {
		return
	}
	r.mu.Lock()
	r.beforeComp = append(r.beforeComp, fn)
	r.mu.Unlock()
}

func (r *HookRegistry) RunBeforeAgentStart(ctx stdctx.Context, sysPrompt, userPrompt string) (string, string, error) {
	r.mu.RLock()
	hooks := append([]BeforeAgentStartHook(nil), r.beforeStart...)
	r.mu.RUnlock()

	var err error
	for _, h := range hooks {
		sysPrompt, userPrompt, err = h(ctx, sysPrompt, userPrompt)
		if err != nil {
			return sysPrompt, userPrompt, err
		}
	}
	return sysPrompt, userPrompt, nil
}

func (r *HookRegistry) RunContextTransform(ctx stdctx.Context, msgs []llm.Message) ([]llm.Message, error) {
	r.mu.RLock()
	hooks := append([]ContextTransformHook(nil), r.transforms...)
	r.mu.RUnlock()

	var err error
	for _, h := range hooks {
		msgs, err = h(ctx, msgs)
		if err != nil {
			return msgs, err
		}
	}
	return msgs, nil
}

// CompactWithHooks invokes pluggable compaction handlers first, falling back to compactor.Compact.
func (r *HookRegistry) CompactWithHooks(ctx stdctx.Context, compactor *Compactor, history []llm.Message, focusArea string, oldTokens int) (CompactionResult, error) {
	if r != nil {
		r.mu.RLock()
		hooks := append([]BeforeCompactHook(nil), r.beforeComp...)
		r.mu.RUnlock()
		for _, h := range hooks {
			handled, res, err := h(ctx, history, focusArea)
			if err != nil {
				return CompactionResult{}, err
			}
			if handled {
				return res, nil
			}
		}
	}
	if compactor != nil {
		return compactor.Compact(ctx, history, focusArea, oldTokens)
	}
	return CompactionResult{Messages: history, OldTokens: oldTokens}, nil
}
