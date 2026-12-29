package node

import (
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

const badgerLogRepeatPeriod = time.Minute

// badgerLog passes the warnings and errors of a Badger database to the node log, not its info lines.
// Badger retries a failed compaction many times a second, so a message is logged once in a period.
type badgerLog struct {
	log    *zap.SugaredLogger
	dbName string
	mutex  sync.Mutex
	last   map[string]time.Time // by message format
}

func newBadgerLog(log *zap.SugaredLogger, dbName string) *badgerLog {
	return &badgerLog{log: log, dbName: dbName, last: make(map[string]time.Time)}
}

func (b *badgerLog) isRepeating(format string) bool {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	if time.Since(b.last[format]) < badgerLogRepeatPeriod {
		return true
	}
	b.last[format] = time.Now()
	return false
}

func (b *badgerLog) Errorf(format string, args ...any) {
	if !b.isRepeating(format) {
		b.log.Errorf("[badger "+b.dbName+"] "+strings.TrimSpace(format), args...)
	}
}

func (b *badgerLog) Warningf(format string, args ...any) {
	// hints about the size of the caches, which the node keeps small on purpose
	if strings.HasPrefix(format, "%s might be too small. Metrics:") || strings.HasPrefix(format, "Cache life expectancy") {
		return
	}
	if !b.isRepeating(format) {
		b.log.Warnf("[badger "+b.dbName+"] "+strings.TrimSpace(format), args...)
	}
}

func (b *badgerLog) Infof(string, ...any)  {}
func (b *badgerLog) Debugf(string, ...any) {}
