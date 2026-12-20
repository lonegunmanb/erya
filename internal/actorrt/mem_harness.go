package actorrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"
)

var _ actor.StateManagerContext = (*MemStateManager)(nil)
var _ ReminderScheduler = (*MemReminderScheduler)(nil)

type MemStateManager struct {
	mu        sync.Mutex
	committed map[string][]byte
	staged    map[string][]byte
	deleted   map[string]bool
	failNext  error
	saveCount int
	version   uint64
}

func newMemStateManager() *MemStateManager {
	return &MemStateManager{
		committed: make(map[string][]byte),
		staged:    make(map[string][]byte),
		deleted:   make(map[string]bool),
	}
}

func (m *MemStateManager) ensureLocked() {
	if m.committed == nil {
		m.committed = make(map[string][]byte)
	}
	if m.staged == nil {
		m.staged = make(map[string][]byte)
	}
	if m.deleted == nil {
		m.deleted = make(map[string]bool)
	}
}

func (m *MemStateManager) Add(_ context.Context, stateName string, value any) error {
	if stateName == "" {
		return errors.New("actorrt: state name can't be empty")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if _, ok := m.staged[stateName]; ok {
		return fmt.Errorf("actorrt: duplicate cached state: %s", stateName)
	}
	if m.deleted[stateName] {
		delete(m.deleted, stateName)
		m.staged[stateName] = raw
		m.version++
		return nil
	}
	if _, ok := m.committed[stateName]; ok {
		return fmt.Errorf("actorrt: duplicate state: %s", stateName)
	}
	m.staged[stateName] = raw
	m.version++
	return nil
}

func (m *MemStateManager) Get(_ context.Context, stateName string, reply any) error {
	if stateName == "" {
		return errors.New("actorrt: state name can't be empty")
	}
	m.mu.Lock()
	m.ensureLocked()
	if m.deleted[stateName] {
		m.mu.Unlock()
		return fmt.Errorf("actorrt: state is marked for removal: %s", stateName)
	}
	raw, ok := m.staged[stateName]
	if !ok {
		raw, ok = m.committed[stateName]
	}
	var copied []byte
	if ok {
		copied = slices.Clone(raw)
	}
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("actorrt: state not found: %s", stateName)
	}
	return json.Unmarshal(copied, reply)
}

// RawState returns the persisted JSON bytes for stateName without decoding them.
func (m *MemStateManager) RawState(_ context.Context, stateName string) ([]byte, bool, error) {
	if stateName == "" {
		return nil, false, errors.New("actorrt: state name can't be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if m.deleted[stateName] {
		return nil, false, nil
	}
	raw, ok := m.staged[stateName]
	if !ok {
		raw, ok = m.committed[stateName]
	}
	if !ok {
		return nil, false, nil
	}
	return slices.Clone(raw), true, nil
}

func (m *MemStateManager) Set(ctx context.Context, stateName string, value any) error {
	return m.SetWithTTL(ctx, stateName, value, 0)
}

func (m *MemStateManager) SetWithTTL(_ context.Context, stateName string, value any, ttl time.Duration) error {
	if stateName == "" {
		return errors.New("actorrt: state name can't be empty")
	}
	if ttl < 0 {
		return errors.New("actorrt: ttl can't be negative")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	m.staged[stateName] = raw
	delete(m.deleted, stateName)
	m.version++
	return nil
}

func (m *MemStateManager) Remove(_ context.Context, stateName string) error {
	if stateName == "" {
		return errors.New("actorrt: state name can't be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if _, staged := m.staged[stateName]; staged {
		delete(m.staged, stateName)
		m.version++
		if _, committed := m.committed[stateName]; !committed {
			return nil
		}
	}
	if _, committed := m.committed[stateName]; committed {
		m.deleted[stateName] = true
		m.version++
	}
	return nil
}

func (m *MemStateManager) Contains(_ context.Context, stateName string) (bool, error) {
	if stateName == "" {
		return false, errors.New("actorrt: state name can't be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if m.deleted[stateName] {
		return false, nil
	}
	if _, ok := m.staged[stateName]; ok {
		return true, nil
	}
	_, ok := m.committed[stateName]
	return ok, nil
}

func (m *MemStateManager) Save(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if m.failNext != nil {
		err := m.failNext
		m.failNext = nil
		return err
	}
	if len(m.staged) > 0 || len(m.deleted) > 0 {
		for key, raw := range m.staged {
			m.committed[key] = slices.Clone(raw)
		}
		for key := range m.deleted {
			delete(m.committed, key)
		}
		m.version++
	}
	m.staged = make(map[string][]byte)
	m.deleted = make(map[string]bool)
	m.saveCount++
	return nil
}

func (m *MemStateManager) Flush(_ context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.staged) > 0 || len(m.deleted) > 0 {
		m.version++
	}
	m.staged = make(map[string][]byte)
	m.deleted = make(map[string]bool)
}

func (m *MemStateManager) stateVersion(_ context.Context, stateName string) (uint64, bool, error) {
	if stateName == "" {
		return 0, false, errors.New("actorrt: state name can't be empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureLocked()
	if m.deleted[stateName] {
		return m.version, false, nil
	}
	if _, ok := m.staged[stateName]; ok {
		return m.version, true, nil
	}
	_, ok := m.committed[stateName]
	return m.version, ok, nil
}

func (m *MemStateManager) FailNextSave(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failNext = err
}

func (m *MemStateManager) SaveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saveCount
}

type MemReminderScheduler struct {
	mu               sync.Mutex
	reminders        map[string]map[string]struct{}
	failNextRegister error
}

func NewMemReminderScheduler() *MemReminderScheduler {
	return &MemReminderScheduler{reminders: make(map[string]map[string]struct{})}
}

func (s *MemReminderScheduler) FailNextRegister(err error) {
	s.mu.Lock()
	s.failNextRegister = err
	s.mu.Unlock()
}

func reminderActorKey(actorType, actorID string) string {
	return actorType + "\x00" + actorID
}

func (s *MemReminderScheduler) RegisterReminder(_ context.Context, actorType, actorID, reminderName string, _, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failNextRegister != nil {
		err := s.failNextRegister
		s.failNextRegister = nil
		return err
	}
	if s.reminders == nil {
		s.reminders = make(map[string]map[string]struct{})
	}
	key := reminderActorKey(actorType, actorID)
	names := s.reminders[key]
	if names == nil {
		names = make(map[string]struct{})
		s.reminders[key] = names
	}
	names[reminderName] = struct{}{}
	return nil
}

func (s *MemReminderScheduler) UnregisterReminder(_ context.Context, actorType, actorID, reminderName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := reminderActorKey(actorType, actorID)
	names := s.reminders[key]
	if names == nil {
		return nil
	}
	delete(names, reminderName)
	if len(names) == 0 {
		delete(s.reminders, key)
	}
	return nil
}

func (s *MemReminderScheduler) HasReminder(actorType, actorID, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.reminders[reminderActorKey(actorType, actorID)]
	if names == nil {
		return false
	}
	_, ok := names[name]
	return ok
}

func (s *MemReminderScheduler) ListReminders(actorType, actorID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.reminders[reminderActorKey(actorType, actorID)]
	if len(names) == 0 {
		return nil
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

type MemHarness[TActor actor.ServerContext] struct {
	mu            sync.Mutex
	factory       func() TActor
	actors        map[string]TActor
	stateManagers map[string]*MemStateManager
	reminders     *MemReminderScheduler
}

func NewMemHarness[TActor actor.ServerContext](factory func() TActor) *MemHarness[TActor] {
	return &MemHarness[TActor]{
		factory:       factory,
		actors:        make(map[string]TActor),
		stateManagers: make(map[string]*MemStateManager),
		reminders:     NewMemReminderScheduler(),
	}
}

func (h *MemHarness[TActor]) Reminders() *MemReminderScheduler {
	return h.reminders
}

func (h *MemHarness[TActor]) managerLocked(actorID string) *MemStateManager {
	sm, ok := h.stateManagers[actorID]
	if !ok {
		sm = newMemStateManager()
		h.stateManagers[actorID] = sm
	}
	return sm
}

func (h *MemHarness[TActor]) GetOrActivate(actorID string) TActor {
	h.mu.Lock()
	defer h.mu.Unlock()
	if inst, ok := h.actors[actorID]; ok {
		return inst
	}
	sm := h.managerLocked(actorID)
	inst := h.factory()
	inst.SetID(actorID)
	inst.SetStateManager(sm)
	h.actors[actorID] = inst
	return inst
}

func (h *MemHarness[TActor]) StateManager(actorID string) *MemStateManager {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.managerLocked(actorID)
}

func (h *MemHarness[TActor]) SimulateDeactivate(actorID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.actors, actorID)
	if sm, ok := h.stateManagers[actorID]; ok {
		sm.Flush(context.Background())
	}
}

func (h *MemHarness[TActor]) FireReminder(actorID, reminderName string) error {
	inst := h.GetOrActivate(actorID)
	actorType := inst.Type()
	if !h.reminders.HasReminder(actorType, actorID, reminderName) {
		return fmt.Errorf("actorrt: reminder %q is not registered for %s/%s", reminderName, actorType, actorID)
	}
	callee, ok := any(inst).(actor.ReminderCallee)
	if !ok {
		return fmt.Errorf("actorrt: actor %s/%s does not implement actor.ReminderCallee", actorType, actorID)
	}
	callee.ReminderCall(reminderName, nil, "", "")
	return nil
}
