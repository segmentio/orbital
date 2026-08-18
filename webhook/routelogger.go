package webhook

import (
	"context"
	"reflect"
	"sync"

	"github.com/pkg/errors"
	"github.com/segmentio/events"
)

// RouteLogger is a struct to enable being notified when an request identified
// by a key has been received by the   It satisfies the Logger
// interface
type RouteLogger struct {
	key func(Request) string

	rc    map[string]chan Request
	mu    sync.Mutex
	store Store
}

// RouteLoggerOption configures optional behavior on a RouteLogger constructed
// via NewRouteLogger.
type RouteLoggerOption func(*RouteLogger)

// WithStore configures a RouteLogger to cooperate with the same RouteLogger
// running in other processes through s. Without this option, a RouteLogger
// behaves exactly as it always has: single-process, in-memory only.
func WithStore(s Store) RouteLoggerOption {
	return func(rl *RouteLogger) {
		rl.store = s
	}
}

// NewRouteLogger takes a key function which can generate a string key based
// upon the given Request.  This key will be used to notify goroutines blocked
// on RouteLogger.Wait.
func NewRouteLogger(key func(Request) string, opts ...RouteLoggerOption) *RouteLogger {
	rl := &RouteLogger{
		rc:    make(map[string]chan Request),
		key:   key,
		store: localStore{},
	}
	for _, o := range opts {
		o(rl)
	}
	return rl
}

func (s *RouteLogger) Record(r Request) {
	events.Debug("%+v", r)
	k, c, ok := s.lookup(r)

	if !ok {
		if err := s.store.Forward(k, r); err != nil {
			events.Debug("store forward failed: %+v", err)
		}
		return
	}

	// Requests are dropped if writing chan would block
	select {
	case c <- r:
	default:
		events.Debug("chan full, dropping request")
	}
}

// lookup finds the channel registered for the request's key, if any. It
// holds s.mu via defer so a panic in s.key (caller-supplied) can't leave
// the mutex locked.
func (s *RouteLogger) lookup(r Request) (string, chan Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.key(r)
	c, ok := s.rc[k]
	return k, c, ok
}

// Sent prepares RouteLogger to be able to handle the incoming request Sent
// returns an error if the key already exists in the map. Keys must be unique
func (s *RouteLogger) Sent(key string) error {
	s.mu.Lock()
	if _, ok := s.rc[key]; ok {
		s.mu.Unlock()
		return errors.Errorf("key %s already sent", key)
	}
	// Channel buffer 1 prevents the race between receiving an event on the
	// webhook and calling `Wait`.  Otherwise, the event would be dropped in
	// the select statement for Record
	s.rc[key] = make(chan Request, 1)
	s.mu.Unlock()

	if err := s.store.Publish(key); err != nil {
		s.mu.Lock()
		delete(s.rc, key)
		s.mu.Unlock()
		return err
	}
	return nil
}

// Wait blocks until it's received a message on the webhook matching the key,
// or ctx.Done() is triggered.  If Wait is called before Sent, an error is
// returned.
func (s *RouteLogger) Wait(ctx context.Context, key string) (Request, error) {
	s.mu.Lock()
	c, ok := s.rc[key]
	if !ok {
		return Request{}, errors.New("Wait called before Sent")
	}
	s.mu.Unlock()
	select {
	case r := <-c:
		return r, nil
	case <-ctx.Done():
		return Request{}, ctx.Err()
	}
}

// WaitN waits for n events within the given keys.
// If WaitFor is called before one the the given keys has been sent, an error
// is returned.
func (s *RouteLogger) WaitN(ctx context.Context, n int, keys ...string) ([]Request, error) {
	requests := make([]Request, 0, len(keys))

	cases := []reflect.SelectCase{
		{
			Dir:  reflect.SelectRecv,
			Chan: reflect.ValueOf(ctx.Done()),
		},
	}

	s.mu.Lock()
	for _, key := range keys {
		c, ok := s.rc[key]
		if !ok {
			return nil, errors.Errorf("WaitAll called before key %s was sent", key)
		}

		cases = append(cases, reflect.SelectCase{
			Dir:  reflect.SelectRecv,
			Chan: reflect.ValueOf(c),
		})
	}
	s.mu.Unlock()

	for n > 0 {
		chosen, value, ok := reflect.Select(cases)

		switch chosen {
		case 0:
			// ctx.Done().
			return nil, ctx.Err()

		default:
			// The chan is closed so we stop to listen on this channel.
			if !ok {
				cases[chosen].Chan = reflect.ValueOf(nil)
				continue
			}

			req := Request{}
			if req, ok = value.Interface().(Request); !ok {
				return nil, errors.Errorf("WaitAll did not get a Request: %T", value.Type())
			}

			requests = append(requests, req)
			n--
		}
	}
	return requests, nil
}

// Delete must be called after any successful call to Sent to free allocated
// resources. Not doing so results in a leak.
func (s *RouteLogger) Delete(key string) {
	s.mu.Lock()
	_, ok := s.rc[key]
	delete(s.rc, key)
	s.mu.Unlock()

	if ok {
		s.store.Unpublish(key)
	}
}
