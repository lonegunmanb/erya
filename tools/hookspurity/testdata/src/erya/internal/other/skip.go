package other

import (
	"sync"
	"time"
)

var mu sync.Mutex

func Now() time.Time {
	return time.Now()
}

func Lock() {
	mu.Lock()
}
