package engine

// opLock is a mutex for the operations that wait while they hold it (a share
// that stops tells the server more than once, with pauses between). It is a
// channel rather than a sync.Mutex because testing/synctest can see that a
// goroutine waiting for a channel is blocked, and so lets virtual time go on; a
// goroutine waiting for a sync.Mutex stops it (docs/13-testing.md).
type opLock chan struct{}

func newOpLock() opLock { return make(opLock, 1) }

// Lock takes the lock, waiting for it if somebody has it.
func (l opLock) Lock() { l <- struct{}{} }

// Unlock gives the lock back.
func (l opLock) Unlock() { <-l }
