package observability

import (
	"sync"
	"testing"
)

// An unrecovered panic in any goroutine ends the test binary, so reaching the
// assertions proves the recovery; the flag proves the deferred work still ran.
func TestRecoverGoroutineKeepsTheProcessAlive(t *testing.T) {
	var wg sync.WaitGroup
	ran := false

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { ran = true }()
		defer RecoverGoroutine("unit test task")
		panic("boom")
	}()
	wg.Wait()

	if !ran {
		t.Fatal("the deferred calls before the recovery did not run")
	}
}
