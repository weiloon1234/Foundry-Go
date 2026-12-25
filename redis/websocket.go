package redis

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	driver "github.com/redis/go-redis/v9"
	"github.com/weiloon1234/Foundry-Go/fault"
	"github.com/weiloon1234/Foundry-Go/internal/jsonwire"
	"github.com/weiloon1234/Foundry-Go/internal/safeerror"
	"github.com/weiloon1234/Foundry-Go/model"
	"github.com/weiloon1234/Foundry-Go/pubsub"
	"github.com/weiloon1234/Foundry-Go/websocket"
)

// websocketText is Lua source that only newWebSocketProgram may turn into a
// program text. It is not a string, so evalScript and Script.Run cannot be
// handed it without an explicit conversion: the only loader of this script is
// WebSocketBackend.run.
type websocketText string

//go:embed websocket.lua
var websocketScript websocketText

// maxRedisRevision is the largest revision or position the script reports.
const maxRedisRevision = 1<<53 - 1

// websocketProgram is the exact script text one namespace sends under one
// history gate, with its digest. The gate is written into the header comment
// and into ARGV[5] from the same field, so the two cannot disagree, and the
// text of one namespace never shares a cache entry with another namespace's or
// with the other gate's (a cached text implies its rotation happened).
type websocketProgram struct {
	source, digest string
	history        bool
	epochKey       string
}

// historyGate is the one spelling of the gate, in the header and in ARGV[5].
func historyGate(history bool) string {
	if history {
		return "1"
	}
	return "0"
}

// newWebSocketProgram builds the text "-- foundry websocket namespace <base>
// history=<0|1>\n" followed by the embedded script. variant is empty in
// production; a test gives a program a new digest with it.
func newWebSocketProgram(base string, history bool, variant string) websocketProgram {
	header := "-- foundry websocket namespace " + base + " history=" + historyGate(history)
	if variant != "" {
		header += " variant=" + variant
	}
	source := header + "\n" + string(websocketScript)
	sum := sha1.Sum([]byte(source))
	return websocketProgram{source: source, digest: hex.EncodeToString(sum[:]), history: history, epochKey: base + ":epoch"}
}

type websocketProgramKey struct {
	base    string
	history bool
}

// WebSocketBackend borrows the existing Redis pool and pub/sub implementation.
// It owns no server/connection lifecycle and never retries a state mutation.
// Keep its Client alive until every borrowing Hub/Publisher has actually stopped.
type WebSocketBackend struct {
	client   *Client
	mu       sync.Mutex
	programs map[websocketProgramKey]websocketProgram
}

// NewWebSocketBackend borrows a prepared Redis client without I/O or a separate connection lifecycle.
func NewWebSocketBackend(client *Client) (*WebSocketBackend, error) {
	if client == nil || client.done == nil {
		return nil, safeerror.NewFault(fault.Invalid, "WebSocket Redis backend requires a prepared client")
	}
	return &WebSocketBackend{client: client, programs: make(map[websocketProgramKey]websocketProgram)}, nil
}

var _ websocket.ClusterBackend = (*WebSocketBackend)(nil)

// program returns the memoised program of a namespace and gate.
func (b *WebSocketBackend) program(base string, history bool) websocketProgram {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := websocketProgramKey{base, history}
	program, ok := b.programs[key]
	if !ok {
		program = newWebSocketProgram(base, history, "")
		b.programs[key] = program
	}
	return program
}

// Publish delegates ephemeral publication to the borrowed client and returns the server subscription count.
func (b *WebSocketBackend) Publish(ctx context.Context, channel pubsub.Channel, data []byte) (uint64, error) {
	if b == nil || b.client == nil {
		return 0, safeerror.NewFault(fault.Invalid, "WebSocket Redis backend is not initialized")
	}
	return b.client.Publish(ctx, channel, data)
}

// Subscribe establishes an exact-channel stream through the borrowed client.
func (b *WebSocketBackend) Subscribe(ctx context.Context, channels []pubsub.Channel, limits pubsub.Limits) (pubsub.Stream, error) {
	if b == nil || b.client == nil {
		return nil, safeerror.NewFault(fault.Invalid, "WebSocket Redis backend is not initialized")
	}
	return b.client.Subscribe(ctx, channels, limits)
}

type websocketRequest struct {
	Op             string `json:"op"`
	Instance       string `json:"instance"`
	Connection     string `json:"connection"`
	Scope          string `json:"scope"`
	WholeScope     string `json:"whole_scope"`
	HasRoom        bool   `json:"has_room"`
	Subject        string `json:"subject"`
	Presence       bool   `json:"presence"`
	Data           string `json:"data"`
	Channel        string `json:"channel"`
	Frame          string `json:"frame"`
	Message        string `json:"message"`
	Count          int    `json:"count"`
	Resume         string `json:"resume"`
	ReplayMessages int    `json:"replay_messages"`
	ReplayBytes    int    `json:"replay_bytes"`
	ReplayTTL      int64  `json:"replay_ttl"`
}
type websocketEntry struct {
	ID    string `json:"id"`
	Rev   uint64 `json:"rev"`
	Frame string `json:"frame"`
}
type websocketReply struct {
	Revision uint64 `json:"revision"`
	Members  []struct {
		ID          websocket.MemberID `json:"id"`
		Data        string             `json:"data"`
		Connections int                `json:"connections"`
	} `json:"members"`
	Epoch    string           `json:"epoch"`
	Rev      uint64           `json:"rev"`
	PrevRev  uint64           `json:"prev_rev"`
	Evicted  int              `json:"evicted"`
	Repaired bool             `json:"repaired"`
	Verdict  int              `json:"verdict"`
	Head     string           `json:"head"`
	ScopeRev uint64           `json:"scope_rev"`
	WholeRev uint64           `json:"whole_rev"`
	Entries  []websocketEntry `json:"entries"`
}

// scriptLoadRefused is the outcome of a load transaction that Redis refused
// before executing anything: the script ran nowhere and nothing was cached or
// rotated. It travels as a value so that it is not classified as a failure.
type scriptLoadRefused struct{ cause error }

// loadUnknown is the error of a load transaction whose EXEC executed but whose
// replies cannot be trusted (the rotation's DEL did not answer with an integer).
var loadUnknown = safeerror.NewFault(fault.Internal, "Redis WebSocket script load ended with an unknown outcome")

// run executes the program: EVALSHA first, and only on NOSCRIPT, which proves
// nothing ran, one load. A namespace without history loads with a plain EVAL
// that rotates nothing; a namespace with history loads through the transaction
// that also removes its epoch, so "the text is cached" implies "the epoch was
// rotated". Any other answer of EVALSHA, error or not, is final.
func (b *WebSocketBackend) run(ctx context.Context, client *driver.Client, program websocketProgram, keys []string, args []any) (any, error) {
	reply := client.EvalSha(ctx, program.digest, keys, args...)
	if !scriptMissing(reply.Err()) {
		return reply.Result()
	}
	if !program.history {
		return client.Eval(ctx, program.source, keys, args...).Result()
	}
	return loadWithRotation(ctx, client, program, keys, args)
}

// isRedisReply reports a Redis error reply, as opposed to a transport error or
// a cancelled context.
func isRedisReply(err error) bool {
	var reply driver.Error
	return errors.As(err, &reply)
}

// loadWithRotation sends MULTI, DEL epoch, EVAL, EXEC one command at a time on
// one sticky connection, reading every reply before the next command is sent.
// DEL and EVAL are never sent unless MULTI was answered OK, and a pipeline is
// not used: a pipelined sequence would send them outside any transaction when
// MULTI is refused. A transaction that ends without EXEC sent or DISCARD
// answered OK leaves the connection inside MULTI, so that connection is removed
// from the pool instead of being returned to it.
func loadWithRotation(ctx context.Context, client *driver.Client, program websocketProgram, keys []string, args []any) (any, error) {
	conn := client.Conn()
	defer conn.Close()
	if err := conn.Do(ctx, "multi").Err(); err != nil {
		if isRedisReply(err) {
			return scriptLoadRefused{err}, nil
		}
		return nil, err
	}
	open := true
	defer func() {
		if open {
			discardConnection(conn)
		}
	}()
	if err := conn.Do(ctx, "del", program.epochKey).Err(); err != nil {
		return refusedQueue(ctx, conn, err, &open)
	}
	if err := conn.Eval(ctx, program.source, keys, args...).Err(); err != nil {
		return refusedQueue(ctx, conn, err, &open)
	}
	open = false // after EXEC is sent no transaction is open, whatever the reply
	replies, err := conn.Do(ctx, "exec").Slice()
	switch {
	case err == nil:
		return execReplies(replies)
	case driver.HasErrorPrefix(err, "EXECABORT") || errors.Is(err, driver.Nil):
		return scriptLoadRefused{err}, nil // nothing executed
	default:
		return nil, err // transport error or timeout: the outcome of the block is unknown
	}
}

// refusedQueue ends a transaction whose DEL or EVAL was refused at queue time:
// a Redis refusal sends DISCARD and is a definite refusal, and only a DISCARD
// answered OK closes the transaction (open stays set otherwise); any other
// error is returned as it is.
func refusedQueue(ctx context.Context, conn *driver.Conn, err error, open *bool) (any, error) {
	if !isRedisReply(err) {
		*open = false // go-redis has already removed a connection that failed with anything but a Redis reply
		return nil, err
	}
	if conn.Do(ctx, "discard").Err() == nil {
		*open = false
	}
	return scriptLoadRefused{err}, nil
}

// discardConnection removes the sticky connection from the pool: go-redis keeps
// a connection after a Redis error reply but removes it after a timeout, and a
// write past its deadline fails at once, so the PING is never sent.
func discardConnection(conn *driver.Conn) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	_ = conn.Do(ctx, "ping").Err()
}

// execReplies reads the replies of an executed block: element 0 is the DEL's
// integer, element 1 the script's reply or its error element.
func execReplies(replies []any) (any, error) {
	if len(replies) != 2 {
		return nil, loadUnknown
	}
	if _, ok := replies[0].(int64); !ok {
		return nil, loadUnknown // the rotation's DEL did not run as expected: element 1 is not used
	}
	if failure, ok := replies[1].(error); ok {
		return nil, failure
	}
	return replies[1], nil
}

// refusal marks an error as a definite refusal when the operation appends: the
// call was decided before any write.
func refusal(op string, err error) error {
	if op == "append" {
		return websocket.NotApplied(err)
	}
	return err
}

func (b *WebSocketBackend) command(ctx context.Context, key websocket.ClusterKey, request websocketRequest, extra ...any) (websocketReply, error) {
	if err := websocket.ValidateClusterOperation(ctx, key); err != nil {
		return websocketReply{}, err
	}
	if b == nil || b.client == nil {
		return websocketReply{}, safeerror.NewFault(fault.Invalid, "WebSocket Redis backend is not initialized")
	}
	limits := key.Limits()
	bounds, err := websocketBounds(limits)
	if err != nil {
		return websocketReply{}, err
	}
	data, err := json.Marshal(request)
	if err != nil {
		return websocketReply{}, err
	}
	program := b.program(key.String(), key.History())
	keys := []string{key.String() + ":metadata", key.String() + ":connections"}
	args := websocketArguments(key, program, string(bounds), string(data), extra)
	raw, err := b.client.execute(ctx, func(ctx context.Context, client *driver.Client) (any, error) {
		return b.run(ctx, client, program, keys, args)
	})
	if err != nil {
		return websocketReply{}, err
	}
	if refused, ok := raw.(scriptLoadRefused); ok {
		return websocketReply{}, refusal(request.Op, safeerror.WrapFault(fault.Conflict, "Redis refused to load the WebSocket script; nothing ran", refused.cause))
	}
	parts, ok := raw.([]any)
	if !ok || len(parts) < 1 || len(parts) > 2 {
		return websocketReply{}, safeerror.NewFault(fault.Internal, "invalid Redis WebSocket reply")
	}
	status, ok := parts[0].(int64)
	if !ok {
		return websocketReply{}, safeerror.NewFault(fault.Internal, "invalid Redis WebSocket status")
	}
	if status != 0 {
		return websocketReply{}, refusal(request.Op, websocketStatus(status))
	}
	if len(parts) == 1 {
		return websocketReply{}, nil
	}
	encoded, ok := parts[1].(string)
	// Application JSON remains an opaque string through cjson. Escaping can
	// expand each byte sixfold; both member and replay budgets are explicit. A
	// history reply holds up to two scopes' frames (a merged room replay), each
	// escaped up to sixfold, and up to 1024 entry headers.
	maximum := max(limits.PresenceMembers*(6*limits.MemberBytes+256), 6*request.ReplayBytes) + 16384
	if request.Op == "history" {
		maximum = 12*request.ReplayBytes + 128<<10
	} else if request.Op == "append" {
		maximum = 1 << 10
	}
	if !ok || len(encoded) > maximum {
		return websocketReply{}, safeerror.NewFault(fault.Invalid, "Redis WebSocket result exceeds its bound")
	}
	if _, err := jsonwire.Decode([]byte(encoded), jsonwire.Limits{Bytes: maximum, Depth: 8, Nodes: 65536}); err != nil {
		return websocketReply{}, err
	}
	var result websocketReply
	if err := json.Unmarshal([]byte(encoded), &result); err != nil {
		return websocketReply{}, safeerror.NewFault(fault.Invalid, "invalid Redis WebSocket data")
	}
	if len(result.Members) > limits.PresenceMembers || len(result.Entries) > request.ReplayMessages {
		return websocketReply{}, safeerror.NewFault(fault.Invalid, "Redis WebSocket result exceeds its collection bound")
	}
	return result, nil
}

// websocketBounds is the pinned limits JSON, byte for byte the string the policy
// comparison of the script reads as ARGV[3].
func websocketBounds(limits websocket.ClusterLimits) ([]byte, error) {
	return json.Marshal(struct {
		Connections   int   `json:"connections"`
		Subjects      int   `json:"subjects"`
		Subscriptions int   `json:"subscriptions"`
		Members       int   `json:"members"`
		MemberBytes   int   `json:"member_bytes"`
		FrameBytes    int   `json:"frame_bytes"`
		TTL           int64 `json:"ttl"`
		Retention     int64 `json:"retention"`
	}{limits.Connections, limits.ConnectionsPerSubject, limits.Subscriptions, limits.PresenceMembers, limits.MemberBytes, limits.FrameBytes, limits.ConnectionTTL.Milliseconds(), limits.Retention.Milliseconds()})
}

// websocketArguments builds the argument list of one call, in the order the
// script reads it: base, policy, limits, request, the history gate and, for
// the operations that need them, the extra arguments (topic; for an append also
// candidate epoch, envelope head and tail and the scope cap). The same slice is
// sent by EVALSHA and by the loading EVAL.
func websocketArguments(key websocket.ClusterKey, program websocketProgram, bounds, request string, extra []any) []any {
	args := []any{key.String(), key.Policy(), bounds, request, historyGate(program.history)}
	return append(args, extra...)
}

// websocketStatus maps a refusing status of the script. Every status the
// script can return is mapped here.
func websocketStatus(status int64) error {
	switch status {
	case -1:
		return safeerror.NewFault(fault.Invalid, "stored Redis WebSocket state is corrupt")
	case -2:
		return websocket.PolicyConflict
	case -3:
		return safeerror.Owned(string(websocket.CapacityExceeded), websocket.CapacityExceeded)
	case -4:
		return safeerror.Owned(string(websocket.Stopping), websocket.Stopping)
	case -5:
		return safeerror.NewFault(fault.Conflict, "Redis WebSocket clock or revision is outside its bound")
	case -6:
		// A per-connection record left by a failed leave; never a namespace policy.
		return websocket.MembershipConflict
	case -7:
		return safeerror.NewFault(fault.Conflict, "the Redis user lacks a permission the WebSocket history script needs (publish on the fan-out topic or a history write), or the server lacks script permission checks (Redis 7)")
	case -8:
		return safeerror.NewFault(fault.Conflict, "the WebSocket history already retains this message id")
	case -9:
		return safeerror.Owned("the realtime namespace holds metadata of another layout: stop every hub and publisher of the previous release and wait for its metadata to expire (limits.retention), or use a new realtime namespace", websocket.PolicyConflict)
	default:
		return safeerror.NewFault(fault.Internal, "unknown Redis WebSocket status")
	}
}
func (b *WebSocketBackend) connection(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID, op string) (websocketReply, error) {
	if err := websocket.ValidateClusterConnection(ctx, key, instance, connection); err != nil {
		return websocketReply{}, err
	}
	return b.command(ctx, key, websocketRequest{Op: op, Instance: instance.String(), Connection: connection.String()})
}

// WebSocketCheck validates or establishes the cluster policy under Redis authority. Without history every
// call, also one of a publisher, replaces the state of another policy when no connection holds a lease and
// no hub is subscribed. A hub therefore checks again after its first subscription.
func (b *WebSocketBackend) WebSocketCheck(ctx context.Context, key websocket.ClusterKey) error {
	_, err := b.command(ctx, key, websocketRequest{Op: "check"}, key.Topic().String())
	return err
}

// WebSocketOpen registers a connection owned by instance within cluster capacity.
func (b *WebSocketBackend) WebSocketOpen(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID) error {
	_, err := b.connection(ctx, key, instance, connection, "open")
	return err
}

// WebSocketTouch renews the owned connection and its membership leases.
func (b *WebSocketBackend) WebSocketTouch(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID) error {
	_, err := b.connection(ctx, key, instance, connection, "touch")
	return err
}

// WebSocketClose releases an owned connection and its memberships; an absent connection is a no-op.
func (b *WebSocketBackend) WebSocketClose(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID) error {
	_, err := b.connection(ctx, key, instance, connection, "close")
	return err
}

// WebSocketJoin registers membership for an owned live connection and returns its presence snapshot.
func (b *WebSocketBackend) WebSocketJoin(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID, membership websocket.ClusterMembership) (websocket.PresenceSnapshot, error) {
	if err := websocket.ValidateClusterConnection(ctx, key, instance, connection); err != nil {
		return websocket.PresenceSnapshot{}, err
	}
	if err := membership.Validate(key.Limits()); err != nil {
		return websocket.PresenceSnapshot{}, err
	}
	result, err := b.command(ctx, key, websocketRequest{Op: "join", Instance: instance.String(), Connection: connection.String(), Scope: membership.Scope.Hash(), Subject: string(membership.Subject), Presence: membership.Presence, Data: string(membership.Data)})
	if err != nil {
		return websocket.PresenceSnapshot{}, err
	}
	return websocketPresence(result, key)
}

// WebSocketLeave removes a scope membership for the owned connection; an absent connection is a no-op.
func (b *WebSocketBackend) WebSocketLeave(ctx context.Context, key websocket.ClusterKey, instance websocket.InstanceID, connection websocket.ConnectionID, scope websocket.Scope) error {
	if err := websocket.ValidateClusterConnection(ctx, key, instance, connection); err != nil {
		return err
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	_, err := b.command(ctx, key, websocketRequest{Op: "leave", Instance: instance.String(), Connection: connection.String(), Scope: scope.Hash()})
	return err
}

// WebSocketMembers returns an owned presence snapshot ordered by member identity.
func (b *WebSocketBackend) WebSocketMembers(ctx context.Context, key websocket.ClusterKey, scope websocket.Scope) (websocket.PresenceSnapshot, error) {
	if err := scope.Validate(); err != nil {
		return websocket.PresenceSnapshot{}, err
	}
	result, err := b.command(ctx, key, websocketRequest{Op: "members", Scope: scope.Hash()})
	if err != nil {
		return websocket.PresenceSnapshot{}, err
	}
	return websocketPresence(result, key)
}
func websocketPresence(result websocketReply, key websocket.ClusterKey) (websocket.PresenceSnapshot, error) {
	snapshot := websocket.PresenceSnapshot{Revision: result.Revision, Members: make([]websocket.MemberFrame, 0, len(result.Members))}
	if result.Revision > 1<<53-1 {
		return websocket.PresenceSnapshot{}, safeerror.NewFault(fault.Invalid, "Redis presence revision exceeds its bound")
	}
	for _, member := range result.Members {
		if member.Connections < 1 || member.Connections > key.Limits().Connections || len(member.Data) > key.Limits().MemberBytes {
			return websocket.PresenceSnapshot{}, safeerror.NewFault(fault.Invalid, "Redis presence member exceeds its bound")
		}
		snapshot.Members = append(snapshot.Members, websocket.MemberFrame{ID: member.ID, Data: json.RawMessage(member.Data), Connections: member.Connections})
	}
	// The script returns members unordered (Lua comparison follows the server
	// locale); byte order here is stable on every Redis.
	slices.SortFunc(snapshot.Members, func(a, b websocket.MemberFrame) int { return strings.Compare(string(a.ID), string(b.ID)) })
	for i := 1; i < len(snapshot.Members); i++ {
		if snapshot.Members[i].ID == snapshot.Members[i-1].ID {
			return websocket.PresenceSnapshot{}, safeerror.NewFault(fault.Invalid, "Redis presence repeated a member")
		}
	}
	return snapshot, nil
}

// validEpochText reports a namespace epoch: 32 lowercase hexadecimal digits that
// are not all zero.
func validEpochText(epoch string) bool {
	if len(epoch) != 32 || strings.Trim(epoch, "0") == "" {
		return false
	}
	return strings.Trim(epoch, "0123456789abcdef") == ""
}

// historyPolicy checks the replay policy of a history call against the key.
func historyPolicy(key websocket.ClusterKey, scope websocket.Scope, policy websocket.ReplayConfig) error {
	if !key.History() {
		return safeerror.NewFault(fault.Invalid, "WebSocket history requires a namespace with a history channel")
	}
	if err := scope.Validate(); err != nil {
		return err
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	if policy.Messages < 1 {
		return safeerror.NewFault(fault.Invalid, "WebSocket history requires a replay policy")
	}
	if policy.TTL > key.Limits().Retention {
		return safeerror.NewFault(fault.Invalid, "replay retention exceeds cluster policy")
	}
	return nil
}

// WebSocketPublish appends a validated publication to its scope's bounded
// history and publishes its fan-out envelope in one atomic script call: both
// happened or neither did. A refusal decided before any write, here or in the
// script, is wrapped by NotApplied; a transport error, a timeout and any other
// error reply return the plain error, an unknown outcome that did both or neither.
func (b *WebSocketBackend) WebSocketPublish(ctx context.Context, key websocket.ClusterKey, request websocket.PublishRequest) (websocket.PublishResult, error) {
	fail := func(err error) (websocket.PublishResult, error) {
		return websocket.PublishResult{}, websocket.NotApplied(err)
	}
	if err := websocket.ValidateClusterOperation(ctx, key); err != nil {
		return fail(err)
	}
	if b == nil || b.client == nil {
		return fail(safeerror.NewFault(fault.Invalid, "WebSocket Redis backend is not initialized"))
	}
	if err := historyPolicy(key, request.Scope, request.Policy); err != nil {
		return fail(err)
	}
	limits := key.Limits()
	if request.MessageID.IsZero() || len(request.Frame) < 1 || len(request.Frame) > request.Policy.Bytes || len(request.Frame) > limits.FrameBytes || request.MaxScopes < 1 || request.MaxScopes > 262144 {
		return fail(safeerror.NewFault(fault.Invalid, "invalid WebSocket history publication"))
	}
	response, err := websocket.DecodePublication(request.Frame, limits.FrameBytes)
	if err != nil {
		return fail(err)
	}
	if response.Channel != request.Scope.Channel || response.MessageID != request.MessageID {
		return fail(safeerror.NewFault(fault.Invalid, "invalid WebSocket history publication"))
	}
	envelope := request.Envelope
	if !strings.HasPrefix(envelope.Head, "{") || strings.Count(envelope.Tail, "%s") != 3 || strings.Count(envelope.Tail, "%") != 3 {
		return fail(safeerror.NewFault(fault.Invalid, "invalid WebSocket envelope template"))
	}
	// The largest envelope the template can produce must be publishable.
	if err := b.client.validatePublication(ctx, key.Topic(), envelope.Fill(strings.Repeat("f", 32), maxRedisRevision, maxRedisRevision)); err != nil {
		return fail(err)
	}
	var random [16]byte
	for strings.Trim(hex.EncodeToString(random[:]), "0") == "" {
		if _, err := rand.Read(random[:]); err != nil {
			return fail(safeerror.NewFault(fault.Internal, "WebSocket epoch candidate could not be generated"))
		}
	}
	reply, err := b.command(ctx, key, appendRequest(request), publishArguments(key, request, hex.EncodeToString(random[:]))...)
	if err != nil {
		return websocket.PublishResult{}, err
	}
	if !validEpochText(reply.Epoch) || reply.Rev < 1 || reply.Rev > maxRedisRevision || reply.PrevRev >= reply.Rev || reply.Evicted < 0 || reply.Evicted > 1 {
		return websocket.PublishResult{}, safeerror.NewFault(fault.Invalid, "Redis WebSocket publication returned an invalid position")
	}
	return websocket.PublishResult{Epoch: reply.Epoch, Revision: reply.Rev, PrevRevision: reply.PrevRev, Evicted: reply.Evicted, Repaired: reply.Repaired}, nil
}

// appendRequest is the request JSON of one publication.
func appendRequest(request websocket.PublishRequest) websocketRequest {
	return websocketRequest{
		Op: "append", Scope: request.Scope.Hash(), HasRoom: request.Scope.HasRoom, Channel: string(request.Scope.Channel),
		Frame: string(request.Frame), Message: request.MessageID.String(),
		ReplayMessages: request.Policy.Messages, ReplayBytes: request.Policy.Bytes, ReplayTTL: request.Policy.TTL.Milliseconds(),
	}
}

// publishArguments are ARGV[6..10] of an append: the fan-out topic, the
// candidate epoch (used only when no valid epoch exists), the envelope head and
// tail, and the per-channel scope cap.
func publishArguments(key websocket.ClusterKey, request websocket.PublishRequest, candidate string) []any {
	return []any{key.Topic().String(), candidate, request.Envelope.Head, request.Envelope.Tail, strconv.Itoa(request.MaxScopes)}
}

// WebSocketHistory reads one scope: a fresh replay of its newest events, or the
// events after a resume position. A fresh replay of a room also merges in the
// channel's broadcasts. The answer is validated against its request.
func (b *WebSocketBackend) WebSocketHistory(ctx context.Context, key websocket.ClusterKey, request websocket.HistoryRequest) (websocket.HistoryResult, error) {
	if err := websocket.ValidateClusterOperation(ctx, key); err != nil {
		return websocket.HistoryResult{}, err
	}
	if err := historyPolicy(key, request.Scope, request.Policy); err != nil {
		return websocket.HistoryResult{}, err
	}
	if request.Count < 0 || request.Count > request.Policy.Messages {
		return websocket.HistoryResult{}, safeerror.NewFault(fault.Invalid, "invalid WebSocket history count")
	}
	wire := websocketRequest{
		Op: "history", Scope: request.Scope.Hash(), HasRoom: request.Scope.HasRoom, Channel: string(request.Scope.Channel), Count: request.Count,
		ReplayMessages: request.Policy.Messages, ReplayBytes: request.Policy.Bytes, ReplayTTL: request.Policy.TTL.Milliseconds(),
	}
	if request.Scope.HasRoom {
		wire.WholeScope = websocket.Scope{Channel: request.Scope.Channel}.Hash()
	}
	if !request.Resume.IsZero() {
		wire.Resume = request.Resume.String()
	}
	reply, err := b.command(ctx, key, wire)
	if err != nil {
		return websocket.HistoryResult{}, err
	}
	return historyResult(key, request, reply)
}

// historyResult checks a history answer's invariants and converts it. The
// answer comes from Redis and is never trusted beyond these bounds.
func historyResult(key websocket.ClusterKey, request websocket.HistoryRequest, reply websocketReply) (websocket.HistoryResult, error) {
	invalid := func(message string) (websocket.HistoryResult, error) {
		return websocket.HistoryResult{}, safeerror.NewFault(fault.Invalid, message)
	}
	empty := reply.Head == "" && reply.ScopeRev == 0 && reply.WholeRev == 0 && len(reply.Entries) == 0
	switch {
	case reply.Epoch != "" && !validEpochText(reply.Epoch), reply.Epoch == "" && !empty:
		return invalid("Redis WebSocket history has an invalid epoch")
	case reply.Verdict < int(websocket.ResumeNotRequested) || reply.Verdict > int(websocket.ResumeAfterBroadcast), (reply.Verdict == int(websocket.ResumeNotRequested)) != request.Resume.IsZero():
		return invalid("Redis WebSocket history verdict does not match its request")
	case (reply.Head == "") != (reply.ScopeRev == 0), reply.ScopeRev > maxRedisRevision, reply.WholeRev > maxRedisRevision:
		return invalid("Redis WebSocket history head or revision is invalid")
	case len(reply.Entries) > request.Policy.Messages:
		return invalid("Redis WebSocket history exceeds its count bound")
	}
	verdict := websocket.ResumeVerdict(reply.Verdict)
	result := websocket.HistoryResult{Epoch: reply.Epoch, Verdict: verdict, ScopeRevision: reply.ScopeRev, WholeRevision: reply.WholeRev}
	if reply.Head != "" {
		head, err := model.ParseID[websocket.Publication](reply.Head)
		if err != nil || head.String() != reply.Head {
			return invalid("Redis WebSocket history head is not a canonical id")
		}
		result.Head = head
	}
	frameBytes, previous := 0, uint64(0)
	for _, entry := range reply.Entries {
		id, err := model.ParseID[websocket.Publication](entry.ID)
		if err != nil || id.String() != entry.ID {
			return invalid("Redis WebSocket history entry is not a canonical id")
		}
		frameBytes += len(entry.Frame)
		if entry.Rev < 1 || entry.Rev > maxRedisRevision || entry.Rev <= previous || len(entry.Frame) < 1 || len(entry.Frame) > key.Limits().FrameBytes || frameBytes > 2*request.Policy.Bytes {
			return invalid("Redis WebSocket history entries exceed their bounds")
		}
		previous = entry.Rev
		result.Entries = append(result.Entries, websocket.HistoryEntry{MessageID: id, Revision: entry.Rev, Frame: []byte(entry.Frame)})
	}
	if last := len(result.Entries) - 1; last >= 0 {
		newest := result.Entries[last]
		if newest.Revision > max(reply.ScopeRev, reply.WholeRev) {
			return invalid("Redis WebSocket history entry is newer than the scope revisions")
		}
		if (!request.Scope.HasRoom || verdict == websocket.ResumeAccepted) && (newest.MessageID != result.Head || newest.Revision != reply.ScopeRev) {
			return invalid("Redis WebSocket history head contradicts its newest entry")
		}
	}
	return result, nil
}
