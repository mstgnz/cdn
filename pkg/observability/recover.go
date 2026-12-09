package observability

import (
	"fmt"
	"runtime/debug"
)

// LogPanic records a panic recovered outside the HTTP middleware, with its
// stack. Call it with the value recover() returned.
func LogPanic(task string, rec any) {
	logger := Logger()
	logger.Error().
		Str("event", "goroutine.panic").
		Str("task", task).
		Str("panic", fmt.Sprintf("%v", rec)).
		Str("stack", string(debug.Stack())).
		Msg("background task panicked and was recovered")
}

// RecoverGoroutine stops a panic in a background goroutine from killing the
// process. Defer it directly, as the first defer: defer RecoverGoroutine("task").
func RecoverGoroutine(task string) {
	if rec := recover(); rec != nil {
		LogPanic(task, rec)
	}
}
