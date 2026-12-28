package core

import (
	"context"
	"sort"
)

// TransitionEvent carries context across BeforeTransition, ValidateDone,
// AfterTransition and PrepareDispatch hooks.
type TransitionEvent struct {
	Slug          string
	Ticket        string
	Action        string
	Arg           string
	FromStage     string
	NextStage     string
	Role          string
	Branch        string
	State         *FlowState
	EndMap        map[string]string
	BaseSHA       string
	EndSHA        string
	Verdict       string
	SyncDone      bool
	FreshMode     string // "", "fresh", "reuse"
	UseFreshChat  bool
	DispatchTask  string
	PromptAppends []string
	Warnings      []string
}

// PromptSection is a named chunk contributed to either the cacheable static
// prefix or the dynamic tail of an agent prompt.
type PromptSection struct {
	ID       string
	Priority int
	Content  string
}

// PromptEvent collects static and dynamic prompt sections in two distinct phases
// to preserve LLM prefix prompt caching across features and fallback runs.
type PromptEvent struct {
	Role            string
	Slug            string
	Ticket          string
	Packs           []string
	Branch          string
	Root            string
	State           *FlowState
	Quick           bool
	NoWorktree      bool
	Fallback        bool
	Fresh           bool
	Task            string
	StaticSections  []PromptSection
	DynamicSections []PromptSection
}

// AddStatic appends a section to the static prefix slot.
func (p *PromptEvent) AddStatic(id string, priority int, content string) {
	if content == "" {
		return
	}
	p.StaticSections = append(p.StaticSections, PromptSection{ID: id, Priority: priority, Content: content})
}

// AddDynamic appends a section to the dynamic tail slot.
func (p *PromptEvent) AddDynamic(id string, priority int, content string) {
	if content == "" {
		return
	}
	p.DynamicSections = append(p.DynamicSections, PromptSection{ID: id, Priority: priority, Content: content})
}

// FinishEvent carries context for finish-plan, merge and cleanup hooks.
type FinishEvent struct {
	Slug   string
	Action string // "plan" | "merge" | "cleanup"
	State  *FlowState
	Result map[string]any
}

type transitionHandler struct {
	priority int
	seq      int
	fn       func(context.Context, *Context, *TransitionEvent) error
}

type promptHandler struct {
	priority int
	seq      int
	fn       func(context.Context, *Context, *PromptEvent) error
}

type finishHandler struct {
	priority int
	seq      int
	fn       func(context.Context, *Context, *FinishEvent) error
}

// HookBus is a typed, priority-ordered lifecycle event bus shared by core and plugins.
type HookBus struct {
	nextSeq int

	beforeTransition []transitionHandler
	validateDone     []transitionHandler
	afterTransition  []transitionHandler
	prepareDispatch  []transitionHandler

	promptStatic  []promptHandler
	promptDynamic []promptHandler

	beforeFinish []finishHandler
	afterFinish  []finishHandler
	afterCleanup []finishHandler
}

// NewHookBus creates an empty HookBus.
func NewHookBus() *HookBus {
	return &HookBus{}
}

func (b *HookBus) addTransition(dst *[]transitionHandler, priority int, fn func(context.Context, *Context, *TransitionEvent) error) {
	b.nextSeq++
	*dst = append(*dst, transitionHandler{priority: priority, seq: b.nextSeq, fn: fn})
	sort.Slice(*dst, func(i, j int) bool {
		if (*dst)[i].priority != (*dst)[j].priority {
			return (*dst)[i].priority < (*dst)[j].priority
		}
		return (*dst)[i].seq < (*dst)[j].seq
	})
}

func (b *HookBus) addPrompt(dst *[]promptHandler, priority int, fn func(context.Context, *Context, *PromptEvent) error) {
	b.nextSeq++
	*dst = append(*dst, promptHandler{priority: priority, seq: b.nextSeq, fn: fn})
	sort.Slice(*dst, func(i, j int) bool {
		if (*dst)[i].priority != (*dst)[j].priority {
			return (*dst)[i].priority < (*dst)[j].priority
		}
		return (*dst)[i].seq < (*dst)[j].seq
	})
}

func (b *HookBus) addFinish(dst *[]finishHandler, priority int, fn func(context.Context, *Context, *FinishEvent) error) {
	b.nextSeq++
	*dst = append(*dst, finishHandler{priority: priority, seq: b.nextSeq, fn: fn})
	sort.Slice(*dst, func(i, j int) bool {
		if (*dst)[i].priority != (*dst)[j].priority {
			return (*dst)[i].priority < (*dst)[j].priority
		}
		return (*dst)[i].seq < (*dst)[j].seq
	})
}

func (b *HookBus) OnBeforeTransition(priority int, fn func(context.Context, *Context, *TransitionEvent) error) {
	b.addTransition(&b.beforeTransition, priority, fn)
}

func (b *HookBus) OnValidateDone(priority int, fn func(context.Context, *Context, *TransitionEvent) error) {
	b.addTransition(&b.validateDone, priority, fn)
}

func (b *HookBus) OnAfterTransition(priority int, fn func(context.Context, *Context, *TransitionEvent) error) {
	b.addTransition(&b.afterTransition, priority, fn)
}

func (b *HookBus) OnPrepareDispatch(priority int, fn func(context.Context, *Context, *TransitionEvent) error) {
	b.addTransition(&b.prepareDispatch, priority, fn)
}

func (b *HookBus) OnPromptStatic(priority int, fn func(context.Context, *Context, *PromptEvent) error) {
	b.addPrompt(&b.promptStatic, priority, fn)
}

func (b *HookBus) OnPromptDynamic(priority int, fn func(context.Context, *Context, *PromptEvent) error) {
	b.addPrompt(&b.promptDynamic, priority, fn)
}

func (b *HookBus) OnBeforeFinish(priority int, fn func(context.Context, *Context, *FinishEvent) error) {
	b.addFinish(&b.beforeFinish, priority, fn)
}

func (b *HookBus) OnAfterFinish(priority int, fn func(context.Context, *Context, *FinishEvent) error) {
	b.addFinish(&b.afterFinish, priority, fn)
}

func (b *HookBus) OnAfterCleanup(priority int, fn func(context.Context, *Context, *FinishEvent) error) {
	b.addFinish(&b.afterCleanup, priority, fn)
}

func emitTransition(ctx context.Context, hctx *Context, handlers []transitionHandler, ev *TransitionEvent) error {
	for _, h := range handlers {
		if err := h.fn(ctx, hctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func emitPrompt(ctx context.Context, hctx *Context, handlers []promptHandler, ev *PromptEvent) error {
	for _, h := range handlers {
		if err := h.fn(ctx, hctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func emitFinish(ctx context.Context, hctx *Context, handlers []finishHandler, ev *FinishEvent) error {
	for _, h := range handlers {
		if err := h.fn(ctx, hctx, ev); err != nil {
			return err
		}
	}
	return nil
}

func (b *HookBus) EmitBeforeTransition(ctx context.Context, hctx *Context, ev *TransitionEvent) error {
	return emitTransition(ctx, hctx, b.beforeTransition, ev)
}

func (b *HookBus) EmitValidateDone(ctx context.Context, hctx *Context, ev *TransitionEvent) error {
	return emitTransition(ctx, hctx, b.validateDone, ev)
}

func (b *HookBus) EmitAfterTransition(ctx context.Context, hctx *Context, ev *TransitionEvent) error {
	return emitTransition(ctx, hctx, b.afterTransition, ev)
}

func (b *HookBus) EmitPrepareDispatch(ctx context.Context, hctx *Context, ev *TransitionEvent) error {
	return emitTransition(ctx, hctx, b.prepareDispatch, ev)
}

func (b *HookBus) EmitPromptStatic(ctx context.Context, hctx *Context, ev *PromptEvent) error {
	return emitPrompt(ctx, hctx, b.promptStatic, ev)
}

func (b *HookBus) EmitPromptDynamic(ctx context.Context, hctx *Context, ev *PromptEvent) error {
	return emitPrompt(ctx, hctx, b.promptDynamic, ev)
}

func (b *HookBus) EmitBeforeFinish(ctx context.Context, hctx *Context, ev *FinishEvent) error {
	return emitFinish(ctx, hctx, b.beforeFinish, ev)
}

func (b *HookBus) EmitAfterFinish(ctx context.Context, hctx *Context, ev *FinishEvent) error {
	return emitFinish(ctx, hctx, b.afterFinish, ev)
}

func (b *HookBus) EmitAfterCleanup(ctx context.Context, hctx *Context, ev *FinishEvent) error {
	return emitFinish(ctx, hctx, b.afterCleanup, ev)
}
