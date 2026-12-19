package domain

import (
	"context" // want "\\[HP002\\]"
	"errors"
	"log/slog"
	"math/rand"
	"net"  // want "\\[HP002\\]"
	"os"   // want "\\[HP002\\]"
	"sync" // want "\\[HP001\\]"
	"time"
)

var counter int // want "\\[HP003\\]"

var ErrBad = errors.New("bad")

var _ = counter

func BadConcurrency() {
	ch := make(chan int) // want "\\[HP001\\]"
	go func() {          // want "\\[HP001\\]"
		ch <- 1 // want "\\[HP001\\]"
	}()
	<-ch // want "\\[HP001\\]"
}

func UseForbiddenImports(ctx context.Context, path string) {
	_ = ctx
	_, _ = os.Open(path)
	_ = net.IPv4len
	_ = errors.New("inline")
	_ = sync.Mutex{}
}

func BadClock(t time.Time) time.Time {
	_ = time.Now()               // want "\\[HP004\\]"
	_ = time.Since(t)            // want "\\[HP004\\]"
	time.Sleep(time.Millisecond) // want "\\[HP004\\]"
	_ = rand.Int()               // want "\\[HP004\\]"
	return t.Add(time.Second)
}

type brokenService struct {
	items map[string]string // want "\\[HP005\\]"
	data  []byte            // want "\\[HP005\\]"
	ptr   *int              // want "\\[HP005\\]"
	log   *slog.Logger
	count int
}

func (s *brokenService) Mutate(k, v string) {
	s.items[k] = v // want "\\[HP005\\]"
	s.count++      // want "\\[HP005\\]"
}

func (s *brokenService) Addr() *int {
	return &s.count // want "\\[HP005\\]"
}
