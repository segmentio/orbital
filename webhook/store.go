package webhook

// Store lets a RouteLogger cooperate with the same RouteLogger running in
// other processes, so a Request that arrives on the wrong process can still
// reach the goroutine waiting for it. localStore, the default, preserves
// today's single-process, in-memory-only behavior.
type Store interface {
	// Publish is called by Sent, before a Record elsewhere could be expected
	// to deliver locally.
	Publish(key string) error

	// Unpublish is called by Delete.
	Unpublish(key string)

	// Forward is called when Record's local lookup misses.
	Forward(key string, r Request) error
}

type localStore struct{}

func (localStore) Publish(string) error          { return nil }
func (localStore) Unpublish(string)              {}
func (localStore) Forward(string, Request) error { return nil }
