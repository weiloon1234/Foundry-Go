package logging

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/dependency"
	"github.com/weiloon1234/Foundry-Go/internal/lifecycle"
	"github.com/weiloon1234/Foundry-Go/internal/namedservice"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
)

// Stack is valid only in ChannelSettings, not as an individual file/stream sink.
const Stack SinkDriver = "stack"

// Custom selects a typed slog.Handler supplied by Go code through WithHandler.
// Deployment settings choose only its minimum Level.
const Custom SinkDriver = "custom"

// ChannelSettings composes existing JSON sinks. Stack children are named channels;
// repeated leaves are written once per record, in declaration order.
//
//foundry:config
type ChannelSettings struct {
	// Sink configures the channel's destination. With the Stack driver, only the driver is set and the
	// destination options belong to the child channels; with Custom, only Level is set.
	Sink SinkConfig
	// Stack lists the child channels a Stack channel writes to, in order. It requires one to sixteen
	// distinct children and is refused for any other driver.
	Stack []ChannelName `config:",json"`
}

// DefaultChannelSettings returns channel settings with the default sink configuration.
func DefaultChannelSettings() ChannelSettings { return ChannelSettings{Sink: DefaultSinkConfig()} }

// Validate checks sink options and stack children, rejecting unsupported combinations and
// duplicate children.
func (s ChannelSettings) Validate() error {
	if s.Sink.Driver == Custom {
		sink := s.Sink
		if len(s.Stack) != 0 || sink.Path != "" || sink.AddSource || sink.Rotation != (RotationConfig{}) || sink.TimeZone != "" || sink.Async != (AsyncConfig{}) || sink.Syslog != (SyslogConfig{}) || sink.Format != "" {
			return safeerror.NewFault(fault.Invalid, "custom log channel selects only its level")
		}
		if sink.Level < slog.LevelDebug || sink.Level > slog.LevelError {
			return safeerror.NewFault(fault.Invalid, "invalid logging level")
		}
		return nil
	}
	if s.Sink.Driver != Stack {
		if len(s.Stack) != 0 {
			return safeerror.NewFault(fault.Invalid, "sink channel cannot have stack children")
		}
		return s.Sink.Validate()
	}
	if len(s.Stack) < 1 || len(s.Stack) > 16 || s.Sink.Path != "" || s.Sink.Level != 0 || s.Sink.AddSource || s.Sink.Rotation != (RotationConfig{}) || s.Sink.TimeZone != "" || s.Sink.Async != (AsyncConfig{}) || s.Sink.Syslog != (SyslogConfig{}) || s.Sink.Format != "" {
		return safeerror.NewFault(fault.Invalid, "logging stack requires bounded children and leaf-owned sink options")
	}
	seen := make(map[ChannelName]bool, len(s.Stack))
	for _, name := range s.Stack {
		if err := name.Validate(); err != nil {
			return err
		}
		if seen[name] {
			return safeerror.NewFault(fault.Duplicate, "logging stack repeats a child")
		}
		seen[name] = true
	}
	return nil
}

// ChannelSet owns configured sinks, never a borrowed default logger. Prepare is
// pure; Start acquires files and Close releases them after all borrowers drain.
// Copying the handle keeps one lifetime owner.
type ChannelSet struct{ state *channelSetState }
type channelSetState struct {
	mu              sync.Mutex
	channels        *Channels
	sinks           []*Sink
	leaves          []channelLeaf
	started, closed bool
	closeErr        error
	noticeDrain     context.Context
}

// channelLeaf records an owned sink or custom handler for Stats.
type channelLeaf struct {
	name   ChannelName
	sink   *Sink
	custom *sinkEvents
}

// ChannelStats reports one owned leaf channel. Stacks report through their
// leaves; a borrowed default logger belongs to its owner and is not reported.
type ChannelStats struct {
	Channel ChannelName `json:"channel"`
	Sink    SinkStats   `json:"sink"`
}

// ChannelOption supplies typed Go values for configured channels.
type ChannelOption func(*channelOptions) error
type channelOptions struct{ handlers map[ChannelName]slog.Handler }

// WithHandler binds a custom slog.Handler to a channel. A channel absent from
// settings is added with the custom driver; a configured channel must select
// the custom driver, whose Level is applied as a minimum before the handler.
// The handler keeps its own ownership and receives records unchanged; wrap it
// with Correlate to add correlation and context fields.
func WithHandler(name ChannelName, handler slog.Handler) ChannelOption {
	return func(o *channelOptions) error {
		if err := name.Validate(); err != nil {
			return err
		}
		if nilHandler(handler) {
			return safeerror.NewFault(fault.Invalid, "custom log handler is nil")
		}
		if _, exists := o.handlers[name]; exists {
			return safeerror.NewFault(fault.Duplicate, "custom log handler is already bound")
		}
		o.handlers[name] = handler
		return nil
	}
}

func nilHandler(handler slog.Handler) bool {
	if handler == nil {
		return true
	}
	value := reflect.ValueOf(handler)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}

// PrepareChannels snapshots and validates named channels and stack dependencies, then prepares
// their sinks. The optional default logger is borrowed.
func PrepareChannels(selected ChannelName, settings map[ChannelName]ChannelSettings, borrowedDefault *slog.Logger, options ...ChannelOption) (*ChannelSet, error) {
	if err := selected.Validate(); err != nil {
		return nil, err
	}
	configured := channelOptions{handlers: make(map[ChannelName]slog.Handler)}
	for _, option := range options {
		if option == nil {
			return nil, safeerror.NewFault(fault.Invalid, "nil logging channel option")
		}
		if err := option(&configured); err != nil {
			return nil, err
		}
	}
	settings = maps.Clone(settings)
	if settings == nil {
		settings = make(map[ChannelName]ChannelSettings)
	}
	for name := range configured.handlers {
		if item, exists := settings[name]; !exists {
			settings[name] = ChannelSettings{Sink: SinkConfig{Driver: Custom}}
		} else if item.Sink.Driver != Custom {
			return nil, safeerror.NewFault(fault.Invalid, "custom log handler requires a custom channel")
		}
	}
	if len(settings) == 0 || len(settings) > namedservice.MaxEntries {
		return nil, safeerror.NewFault(fault.Invalid, "logging requires bounded named channels")
	}
	if _, ok := settings[selected]; !ok {
		return nil, safeerror.NewFault(fault.Missing, "default log channel is not configured")
	}
	names := slices.Sorted(maps.Keys(settings))
	for _, name := range names {
		if err := name.Validate(); err != nil {
			return nil, err
		}
		item := settings[name]
		item.Stack = slices.Clone(item.Stack)
		settings[name] = item
		if !item.Sink.Format.valid() {
			return nil, safeerror.NewFault(fault.Invalid, "log.channels."+string(name)+`.sink.format must be "json" or "text"`)
		}
		if err := item.Validate(); err != nil {
			return nil, err
		}
	}
	order, failure := dependency.Order(names, func(name ChannelName) ([]ChannelName, bool) { item, ok := settings[name]; return item.Stack, ok })
	if failure != nil {
		if failure.Kind == dependency.Cycle {
			return nil, safeerror.NewFault(fault.Cycle, "logging stack contains a cycle")
		}
		return nil, safeerror.NewFault(fault.Missing, "logging stack refers to an unknown channel")
	}
	state := &channelSetState{}
	values := make(map[ChannelName]*slog.Logger, len(settings))
	leaves := make(map[ChannelName][]ChannelName, len(settings))
	for _, name := range order {
		item := settings[name]
		if name == selected && borrowedDefault != nil {
			values[name] = borrowedDefault
			leaves[name] = []ChannelName{name}
			continue
		}
		if item.Sink.Driver == Custom {
			handler, ok := configured.handlers[name]
			if !ok {
				return nil, safeerror.NewFault(fault.Missing, "custom log channel has no handler")
			}
			events := newSinkEvents(Custom, nil)
			state.leaves = append(state.leaves, channelLeaf{name: name, custom: events})
			values[name] = slog.New(customHandler{next: handler, level: item.Sink.Level, events: events})
			leaves[name] = []ChannelName{name}
			continue
		}
		if item.Sink.Driver != Stack {
			sink, err := PrepareSink(item.Sink)
			if err != nil {
				return nil, err
			}
			state.sinks = append(state.sinks, sink)
			state.leaves = append(state.leaves, channelLeaf{name: name, sink: sink})
			values[name] = sink.Logger()
			leaves[name] = []ChannelName{name}
			continue
		}
		seen := make(map[ChannelName]bool)
		var handlers []slog.Handler
		for _, child := range item.Stack {
			for _, leaf := range leaves[child] {
				if seen[leaf] {
					continue
				}
				seen[leaf] = true
				leaves[name] = append(leaves[name], leaf)
				handlers = append(handlers, values[leaf].Handler())
			}
		}
		values[name] = slog.New(stackHandler{handlers})
	}
	entries := make([]NamedChannel, 0, len(names))
	for _, name := range names {
		entries = append(entries, NamedChannel{Name: name, Value: values[name]})
	}
	registry, err := NewChannels(selected, entries...)
	if err != nil {
		return nil, err
	}
	state.channels = registry
	return &ChannelSet{state}, nil
}

// Channels returns the channel registry, or nil for an uninitialized set.
func (s *ChannelSet) Channels() *Channels {
	if s == nil || s.state == nil {
		return nil
	}
	return s.state.channels
}

// Stats reports owned leaf channels in name order. Counters remain readable
// after Close.
func (s *ChannelSet) Stats() []ChannelStats {
	if s == nil || s.state == nil {
		return nil
	}
	result := make([]ChannelStats, 0, len(s.state.leaves))
	for _, leaf := range s.state.leaves {
		stats := leaf.custom.snapshot()
		if leaf.sink != nil {
			stats = leaf.sink.Stats()
		}
		result = append(result, ChannelStats{Channel: leaf.name, Sink: stats})
	}
	slices.SortFunc(result, func(a, b ChannelStats) int { return strings.Compare(string(a.Channel), string(b.Channel)) })
	return result
}

// Start starts owned sinks once. A startup failure closes all owned sinks and permanently closes
// the set.
func (s *ChannelSet) Start(ctx context.Context) error {
	if s == nil || s.state == nil || ctx == nil {
		return safeerror.NewFault(fault.Invalid, "logging channels require an owner and context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return safeerror.NewFault(fault.Closed, "logging channels are closed")
	}
	if state.started {
		return nil
	}
	state.noticeDrain = lifecycle.NoticeDrain(ctx)
	for _, sink := range state.sinks {
		if err := sink.Start(ctx); err != nil {
			state.closed = true
			state.closeErr = closeSinks(state.noticeDrain, state.sinks)
			return safeerror.Join("operation failed", err, state.closeErr)
		}
	}
	state.started = true
	return nil
}

// Close closes owned sinks once and retains the close result for later calls.
func (s *ChannelSet) Close() error {
	if s == nil || s.state == nil {
		return nil
	}
	state := s.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.closed {
		return state.closeErr
	}
	state.closed = true
	state.closeErr = closeSinks(state.noticeDrain, state.sinks)
	return state.closeErr
}
func closeSinks(parent context.Context, sinks []*Sink) error {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, noticeDrainTimeout)
	defer cancel()
	var result error
	for i := len(sinks) - 1; i >= 0; i-- {
		result = safeerror.Join("operation failed", result, sinks[i].close(ctx))
	}
	return result
}

// Format writes a fixed label without exposing channel configuration.
func (ChannelSet) Format(s fmt.State, _ rune) { _, _ = s.Write([]byte("logging channels")) }

// LogValue returns a fixed log label without exposing channel configuration.
func (ChannelSet) LogValue() slog.Value { return slog.StringValue("logging channels") }

type stackHandler struct{ handlers []slog.Handler }

// Enabled reports whether any child handler enables the level.
func (h stackHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, child := range h.handlers {
		if child.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

// Handle always offers the record to every enabled child. A failing child is
// counted by its own leaf and never prevents delivery to the others.
func (h stackHandler) Handle(ctx context.Context, record slog.Record) error {
	var result error
	for _, child := range h.handlers {
		if child.Enabled(ctx, record.Level) {
			result = safeerror.Join("operation failed", result, child.Handle(ctx, record.Clone()))
		}
	}
	return result
}

// WithAttrs returns a stack whose children each receive an independent attribute slice.
func (h stackHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	children := make([]slog.Handler, len(h.handlers))
	for i, child := range h.handlers {
		children[i] = child.WithAttrs(slices.Clone(attrs))
	}
	return stackHandler{children}
}

// WithGroup returns a stack whose children each have the group applied.
func (h stackHandler) WithGroup(name string) slog.Handler {
	children := make([]slog.Handler, len(h.handlers))
	for i, child := range h.handlers {
		children[i] = child.WithGroup(name)
	}
	return stackHandler{children}
}

// customHandler applies a channel's minimum level and counts delivery outcomes
// of an application-supplied handler. The handler receives records unchanged.
type customHandler struct {
	next   slog.Handler
	level  slog.Level
	events *sinkEvents
}

// Enabled reports whether both the configured threshold and underlying handler allow the level.
func (h customHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= h.level && h.next.Enabled(ctx, level)
}

// Handle forwards the record and updates success or failure counters.
func (h customHandler) Handle(ctx context.Context, record slog.Record) error {
	if err := h.next.Handle(ctx, record); err != nil {
		h.events.failures.Add(1)
		h.events.dropped.Add(1)
		return err
	}
	h.events.records.Add(1)
	return nil
}

// WithAttrs returns a handler with a copied attribute slice passed to the underlying handler.
func (h customHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.next = h.next.WithAttrs(slices.Clone(attrs))
	return h
}

// WithGroup returns a handler with the underlying group applied.
func (h customHandler) WithGroup(name string) slog.Handler {
	h.next = h.next.WithGroup(name)
	return h
}
