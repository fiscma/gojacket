package winsvc

import (
	"fmt"
	"io"
	"log"

	"golang.org/x/sys/windows/svc/eventlog"
)

// Logger receives wrapper diagnostics.
type Logger interface {
	Infof(format string, args ...any)
	Errorf(format string, args ...any)
}

// Event IDs are fixed; the message text carries the detail.
const (
	eventInfo  = 1
	eventError = 2
)

type eventLogger struct{ l *eventlog.Log }

// OpenEventLog opens the event log source. If that fails it returns a logger
// that discards everything instead of an error, so logging problems never
// stop the service. (Windows itself doesn't fail for an unregistered source;
// events then land in the Application log with a generic message.)
func OpenEventLog(source string) (Logger, func()) {
	if source == "" {
		return nopLogger{}, func() {}
	}
	l, err := eventlog.Open(source)
	if err != nil {
		return nopLogger{}, func() {}
	}
	return eventLogger{l}, func() { l.Close() }
}

func (e eventLogger) Infof(format string, args ...any) {
	e.l.Info(eventInfo, fmt.Sprintf(format, args...))
}

func (e eventLogger) Errorf(format string, args ...any) {
	e.l.Error(eventError, fmt.Sprintf(format, args...))
}

type nopLogger struct{}

func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Errorf(string, ...any) {}

// StderrLogger writes timestamped lines to w.
func StderrLogger(w io.Writer) Logger {
	return stdLogger{log.New(w, "", log.LstdFlags|log.Lmicroseconds)}
}

type stdLogger struct{ l *log.Logger }

func (s stdLogger) Infof(format string, args ...any)  { s.l.Printf(format, args...) }
func (s stdLogger) Errorf(format string, args ...any) { s.l.Printf("error: "+format, args...) }
