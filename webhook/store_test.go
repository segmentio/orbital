package webhook

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// registry is a bare owner lookup, deliberately with no logic of its own
// about whether a forward should happen -- these tests must exercise
// RouteLogger's real wiring, not a fake's.
type registry struct {
	mu     sync.Mutex
	owners map[string]*RouteLogger

	forwardCalls int
	forwardMiss  int
}

func newRegistry() *registry {
	return &registry{owners: make(map[string]*RouteLogger)}
}

// routeStore is a Store bound to one RouteLogger, its owner. owner is set
// after construction since NewRouteLogger needs the Store first.
type routeStore struct {
	*registry
	owner *RouteLogger
}

func (s *routeStore) Publish(key string) error {
	s.mu.Lock()
	s.owners[key] = s.owner
	s.mu.Unlock()
	return nil
}

func (s *routeStore) Unpublish(key string) {
	s.mu.Lock()
	delete(s.owners, key)
	s.mu.Unlock()
}

func (s *routeStore) Forward(key string, req Request) error {
	s.mu.Lock()
	s.forwardCalls++
	owner, ok := s.owners[key]
	if !ok {
		s.forwardMiss++
	}
	s.mu.Unlock()

	if !ok {
		return nil
	}
	owner.Record(req)
	return nil
}

func TestRouteLoggerStoreForwardsCrossPodDelivery(t *testing.T) {
	reg := newRegistry()

	bStore := &routeStore{registry: reg}
	b := NewRouteLogger(bodyMatch, WithStore(bStore))
	bStore.owner = b

	aStore := &routeStore{registry: reg}
	a := NewRouteLogger(bodyMatch, WithStore(aStore))
	aStore.owner = a

	require.NoError(t, b.Sent("key"))

	wr := Request{Method: "POST", Body: "key"}

	// a never called Sent, so this is a guaranteed local miss on a.
	a.Record(wr)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := b.Wait(ctx, "key")
	require.NoError(t, err, "b should receive the callback forwarded via the store")
	assert.Equal(t, wr, got)
	assert.Equal(t, 1, reg.forwardCalls)
	assert.Equal(t, 0, reg.forwardMiss)
}

func TestRouteLoggerStoreNotCalledOnLocalHit(t *testing.T) {
	reg := newRegistry()
	aStore := &routeStore{registry: reg}
	a := NewRouteLogger(bodyMatch, WithStore(aStore))
	aStore.owner = a

	require.NoError(t, a.Sent("key"))

	wr := Request{Method: "POST", Body: "key"}
	a.Record(wr)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, err := a.Wait(ctx, "key")
	require.NoError(t, err)
	assert.Equal(t, wr, got)

	assert.Equal(t, 0, reg.forwardCalls, "a local hit must never call Forward")
}

func TestRouteLoggerDeleteUnpublishesFromStore(t *testing.T) {
	reg := newRegistry()
	bStore := &routeStore{registry: reg}
	b := NewRouteLogger(bodyMatch, WithStore(bStore))
	bStore.owner = b

	require.NoError(t, b.Sent("key"))
	b.Delete("key")

	reg.mu.Lock()
	_, stillOwned := reg.owners["key"]
	reg.mu.Unlock()
	require.False(t, stillOwned, "Delete must release ownership in the store, not just locally")

	aStore := &routeStore{registry: reg}
	a := NewRouteLogger(bodyMatch, WithStore(aStore))
	aStore.owner = a
	a.Record(Request{Method: "POST", Body: "key"})

	assert.Equal(t, 1, reg.forwardCalls)
	assert.Equal(t, 1, reg.forwardMiss, "forward must miss once ownership has been released")
}
