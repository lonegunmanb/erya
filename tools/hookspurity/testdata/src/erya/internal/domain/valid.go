package domain

import (
	"errors"
	"log/slog"
	"net/url"
	"time"
)

type EntityState struct {
	Attrs   map[string]string
	Aliases []string
}

func (e EntityState) Clone() EntityState {
	clone := EntityState{
		Attrs:   make(map[string]string, len(e.Attrs)),
		Aliases: append([]string(nil), e.Aliases...),
	}
	for k, v := range e.Attrs {
		clone.Attrs[k] = v
	}
	return clone
}

var ErrSample = errors.New("sample")

var _ interface{ Clone() EntityState } = EntityState{}

type ScalarService struct {
	Label string
	Count int
	Log   *slog.Logger
}

func (s *ScalarService) Describe(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if s.Log != nil {
		s.Log.Debug("parsed", "host", parsed.Host)
	}
	return parsed.Host, nil
}

func (s *ScalarService) Window(t time.Time) (time.Time, bool) {
	start := time.Date(t.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	return t.Add(24 * time.Hour), start.Before(t)
}
