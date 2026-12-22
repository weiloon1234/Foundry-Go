package raw

import (
	"time"

	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/keyspace"
)

const (
	// MaxArguments is the most arguments, keys included and the command name excluded, that one command holds.
	MaxArguments = 256
	// MaxCommands is the most commands one pipeline can queue.
	MaxCommands = 256
	// MaxRequestBytes caps the names, script sources and arguments of one command or one whole pipeline.
	MaxRequestBytes = 16 << 20
	// MaxArgumentBytes is the largest Text or Bytes argument. A larger one makes running or queuing its command fail.
	MaxArgumentBytes = 1 << 20
	// MaxScriptBytes is the longest Lua source NewScript accepts.
	MaxScriptBytes = 64 << 10
	// MaxReplyBytes is the largest ReplyLimits.Bytes a store accepts.
	MaxReplyBytes = 16 << 20
	// MaxReplyNodes is the largest ReplyLimits.Nodes a store accepts.
	MaxReplyNodes = 65536
	// MaxReplyDepth is the largest ReplyLimits.Depth a store accepts.
	MaxReplyDepth = 64
)

// ReplyLimits apply to the complete reply, or the combined batch. They bound
// retained/captured replies after the driver parses RESP, not malicious server
// parser allocations. Depth counts the root as zero.
type ReplyLimits struct {
	// Bytes is the most text bytes a reply carries, up to MaxReplyBytes (default 1 MiB). A larger reply fails with
	// fault.Invalid.
	Bytes int
	// Nodes is the most values in the reply tree, arrays included, up to MaxReplyNodes (default 8192).
	Nodes int
	// Depth is the deepest nesting level accepted, up to MaxReplyDepth (default 32). A single command's reply is
	// level 0 and its array elements level 1; in a pipeline each command's reply already starts at level 1.
	Depth int
}

// DefaultReplyLimits returns reply bounds of 1 MiB, 8,192 nodes, and depth 32.
func DefaultReplyLimits() ReplyLimits { return ReplyLimits{1 << 20, 8192, 32} }

// Validate checks byte, node, and depth bounds against the package maxima.
func (l ReplyLimits) Validate() error {
	if l.Bytes <= 0 || l.Bytes > MaxReplyBytes || l.Nodes <= 0 || l.Nodes > MaxReplyNodes || l.Depth < 0 || l.Depth > MaxReplyDepth {
		return safeerror.NewFault(fault.Invalid, "invalid raw Redis reply bounds")
	}
	return nil
}

// Limits bounds request arguments, batch commands, request bytes, and captured replies.
type Limits struct {
	// Arguments is the most arguments of one command, keys included, up to MaxArguments (default 256). It also
	// caps the keys given to one Keys.DeleteMany.
	Arguments int
	// Commands is the most commands one pipeline run sends, up to MaxCommands (default 64).
	Commands int
	// RequestBytes caps the names, script sources and arguments of one command or one whole pipeline, up to
	// MaxRequestBytes (default 1 MiB).
	RequestBytes int
	// Reply bounds the reply of one command, or all replies of one pipeline together.
	Reply ReplyLimits
}

// DefaultLimits returns bounded request and reply defaults with at most 64 batch commands.
func DefaultLimits() Limits { return Limits{MaxArguments, 64, 1 << 20, DefaultReplyLimits()} }

// Validate checks request bounds and the nested reply limits.
func (l Limits) Validate() error {
	if l.Arguments <= 0 || l.Arguments > MaxArguments || l.Commands <= 0 || l.Commands > MaxCommands || l.RequestBytes <= 0 || l.RequestBytes > MaxRequestBytes {
		return safeerror.NewFault(fault.Invalid, "invalid raw Redis request bounds")
	}
	return l.Reply.Validate()
}

// Config sets the raw store namespace, declaration capacity, concurrency, timeout, and request limits.
type Config struct {
	// Namespace is the required application and environment of every key. A command holding a key of another
	// namespace is refused.
	Namespace keyspace.Namespace
	// MaxDeclarations is the most key family name and version pairs that can be bound (default 256).
	MaxDeclarations int
	// MaxKeyBytes is the longest encoded resource key, up to 4096 bytes (default 1024).
	MaxKeyBytes int
	// MaxConcurrent is the most operations running at once, up to 65536 (default 128). A further call queues for
	// at most five seconds, within Timeout, then fails with fault.Overloaded.
	MaxConcurrent int
	// Timeout is the deadline of one command, key operation or whole pipeline, including its wait for a free slot
	// (default 5s).
	Timeout time.Duration
	// Limits bounds the requests sent and replies accepted (default DefaultLimits).
	Limits Limits
}

// DefaultConfig returns bounded raw store defaults for the supplied namespace.
func DefaultConfig(ns keyspace.Namespace) Config {
	return Config{ns, 256, 1024, 128, 5 * time.Second, DefaultLimits()}
}

// Validate checks the namespace, store bounds, timeout, and request limits.
func (c Config) Validate() error {
	if err := c.Namespace.Validate(); err != nil {
		return err
	}
	if c.MaxDeclarations <= 0 || c.MaxKeyBytes <= 0 || c.MaxKeyBytes > keyspace.MaxKeyBytes || c.MaxConcurrent <= 0 || c.MaxConcurrent > 65536 || c.Timeout <= 0 {
		return safeerror.NewFault(fault.Invalid, "invalid raw Redis store bounds")
	}
	return c.Limits.Validate()
}
