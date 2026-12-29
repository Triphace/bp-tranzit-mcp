// Package crash describes a crash without what the program was working on. Go's
// own stack traces hold the arguments of each function, so also the position
// that someone asked about.
package crash

import (
	"fmt"
	"runtime"
	"strings"
)

// Stack returns the functions and lines that led to the crash, the last one
// first. Call it in the deferred function that recovers.
func Stack() string {
	calls := make([]uintptr, 64)
	frames := runtime.CallersFrames(calls[:runtime.Callers(2, calls)])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s %s:%d\n", f.Function, f.File, f.Line)
		if !more {
			return b.String()
		}
	}
}

// Error returns an error for what recover returned. The value can hold what was
// asked, so only its type is told.
func Error(p any) error {
	return fmt.Errorf("crashed with a %T\n%s", p, Stack())
}

// Catch runs f and returns a crash of it as an error. A crash in a goroutine
// would end the program otherwise, and print Go's stack trace.
func Catch(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = Error(p)
		}
	}()
	return f()
}
