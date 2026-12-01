package websockettest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/weiloon1234/Foundry-Go/pubsub"
)

// flow keeps the books of the fake authority's fan-out: how many envelopes were
// put on each topic and, per stream a hub holds, how many that stream returned
// and whether the hub has asked for the next one (which it does only after it
// finished the previous). awaitProcessed compares them.
type flow struct {
	mu      sync.Mutex
	sent    map[pubsub.Channel]int
	streams []*flowStream
}

type flowStream struct {
	pubsub.Stream
	channels        []pubsub.Channel
	base            map[pubsub.Channel]int // envelopes sent before the stream existed
	asked, returned atomic.Int64
	dead            atomic.Bool
}

func (s *flowStream) Next(ctx context.Context) (pubsub.Message, error) {
	s.asked.Add(1)
	message, err := s.Stream.Next(ctx)
	if err != nil {
		s.dead.Store(true)
		return message, err
	}
	s.returned.Add(1)
	return message, nil
}

// track wraps a hub's stream so its progress is counted.
func (fl *flow) track(stream pubsub.Stream, channels []pubsub.Channel) pubsub.Stream {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	counted := &flowStream{Stream: stream, channels: channels, base: make(map[pubsub.Channel]int)}
	for _, channel := range channels {
		counted.base[channel] = fl.sent[channel]
	}
	fl.streams = append(fl.streams, counted)
	return counted
}

// send puts an envelope on the topic and counts it. Every history publication,
// held envelope released by deliverHeld and injected envelope goes through it.
func (f *fakeCluster) send(ctx context.Context, topic pubsub.Channel, data []byte) (uint64, error) {
	n, err := f.Backend.Publish(ctx, topic, data)
	if err == nil {
		f.flow.mu.Lock()
		if f.flow.sent == nil {
			f.flow.sent = make(map[pubsub.Channel]int)
		}
		f.flow.sent[topic]++
		f.flow.mu.Unlock()
	}
	return n, err
}

// awaitProcessed returns once every hub that holds a stream has processed every
// envelope delivered so far. It is what rig.publish and rig.broadcast do after
// the authority accepted the event, so a test never races an envelope that is
// still on its way to a hub. An envelope that must arrive late is made so on
// purpose: holdEnvelopes keeps it back (it was never sent, so nothing waits for
// it), deliverHeld and injectEnvelope send it without waiting.
func (f *fakeCluster) awaitProcessed(t *testing.T) {
	t.Helper()
	eventually(t, func() bool {
		f.flow.mu.Lock()
		defer f.flow.mu.Unlock()
		for _, s := range f.flow.streams {
			if s.dead.Load() {
				continue
			}
			expected := 0
			for _, channel := range s.channels {
				expected += f.flow.sent[channel] - s.base[channel]
			}
			if int(s.returned.Load()) < expected || s.asked.Load() <= s.returned.Load() {
				return false
			}
		}
		return true
	})
}
