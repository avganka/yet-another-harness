package core

// Plugin is the unified contract for all built-in harness extensions.
// Each plugin subscribes to lifecycle events on ctx.Hooks inside Apply.
type Plugin interface {
	Name() string
	Apply(ctx *Context) error
}
