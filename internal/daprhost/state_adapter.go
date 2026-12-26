package daprhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dapr/go-sdk/actor"
	daprclient "github.com/dapr/go-sdk/client"
)

const (
	actorStateOpUpsert = "upsert"
	actorStateOpDelete = "delete"
)

var errActorStateNotFound = errors.New("daprhost: actor state key not found")

type stagedChange struct {
	operation  string
	value      []byte
	ttlSeconds *int64
}

type actorStateManager struct {
	mu        sync.Mutex
	client    daprclient.Client
	actorType string
	actorID   string
	staged    map[string]*stagedChange
}

var _ actor.StateManagerContext = (*actorStateManager)(nil)

func NewActorStateManager(c daprclient.Client, actorType, actorID string) actor.StateManagerContext {
	return &actorStateManager{
		client:    c,
		actorType: actorType,
		actorID:   actorID,
		staged:    make(map[string]*stagedChange),
	}
}

func (m *actorStateManager) validateIdentity() error {
	if m.client == nil {
		return errors.New("daprhost: actor state manager requires a non-nil dapr client")
	}
	if strings.TrimSpace(m.actorType) == "" {
		return errors.New("daprhost: actor type is required")
	}
	if strings.TrimSpace(m.actorID) == "" {
		return errors.New("daprhost: actor id is required")
	}
	return nil
}

func validateStateKey(stateName string) error {
	if strings.TrimSpace(stateName) == "" {
		return errors.New("daprhost: actor state key is required")
	}
	return nil
}

func marshalActorStateValue(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("daprhost: marshal actor state value: %w", err)
	}
	return data, nil
}

func unmarshalActorStateValue(data []byte, reply any) error {
	if err := json.Unmarshal(data, reply); err != nil {
		return fmt.Errorf("daprhost: unmarshal actor state value: %w", err)
	}
	return nil
}

func ttlSecondsFromDuration(ttl time.Duration) *int64 {
	if ttl <= 0 {
		return nil
	}
	seconds := int64(ttl / time.Second)
	if ttl%time.Second != 0 {
		seconds++
	}
	return &seconds
}

func (m *actorStateManager) Add(ctx context.Context, stateName string, value any) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if err := validateStateKey(stateName); err != nil {
		return err
	}
	data, err := marshalActorStateValue(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if change, ok := m.staged[stateName]; ok {
		if change.operation == actorStateOpUpsert {
			return fmt.Errorf("daprhost: actor state key %q already exists in staged cache", stateName)
		}
		m.staged[stateName] = &stagedChange{operation: actorStateOpUpsert, value: data}
		return nil
	}
	response, err := m.client.GetActorState(ctx, &daprclient.GetActorStateRequest{ //nolint:tmgocheck // state manager mu serializes staged check-and-insert per actor instance
		ActorType: m.actorType,
		ActorID:   m.actorID,
		KeyName:   stateName,
	})
	if err != nil {
		return fmt.Errorf("daprhost: check actor state key %q: %w", stateName, err)
	}
	if response != nil && len(response.Data) > 0 {
		return fmt.Errorf("daprhost: actor state key %q already exists", stateName)
	}
	m.staged[stateName] = &stagedChange{operation: actorStateOpUpsert, value: data}
	return nil
}

func (m *actorStateManager) Get(ctx context.Context, stateName string, reply any) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if err := validateStateKey(stateName); err != nil {
		return err
	}
	if reply == nil {
		return errors.New("daprhost: actor state reply target is required")
	}
	m.mu.Lock()
	change, staged := m.staged[stateName]
	if staged {
		if change.operation == actorStateOpDelete {
			m.mu.Unlock()
			return fmt.Errorf("daprhost: actor state key %q: %w", stateName, errActorStateNotFound)
		}
		data := append([]byte(nil), change.value...)
		m.mu.Unlock()
		return unmarshalActorStateValue(data, reply)
	}
	m.mu.Unlock()
	response, err := m.client.GetActorState(ctx, &daprclient.GetActorStateRequest{
		ActorType: m.actorType,
		ActorID:   m.actorID,
		KeyName:   stateName,
	})
	if err != nil {
		return fmt.Errorf("daprhost: get actor state key %q: %w", stateName, err)
	}
	if response == nil || len(response.Data) == 0 {
		return fmt.Errorf("daprhost: actor state key %q: %w", stateName, errActorStateNotFound)
	}
	return unmarshalActorStateValue(response.Data, reply)
}

func (m *actorStateManager) Set(_ context.Context, stateName string, value any) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if err := validateStateKey(stateName); err != nil {
		return err
	}
	data, err := marshalActorStateValue(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staged[stateName] = &stagedChange{operation: actorStateOpUpsert, value: data}
	return nil
}

func (m *actorStateManager) SetWithTTL(_ context.Context, stateName string, value any, ttl time.Duration) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if err := validateStateKey(stateName); err != nil {
		return err
	}
	if ttl < 0 {
		return fmt.Errorf("daprhost: actor state ttl must be >= 0, got %s", ttl)
	}
	data, err := marshalActorStateValue(value)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staged[stateName] = &stagedChange{
		operation:  actorStateOpUpsert,
		value:      data,
		ttlSeconds: ttlSecondsFromDuration(ttl),
	}
	return nil
}

func (m *actorStateManager) Remove(_ context.Context, stateName string) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	if err := validateStateKey(stateName); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staged[stateName] = &stagedChange{operation: actorStateOpDelete}
	return nil
}

func (m *actorStateManager) Contains(ctx context.Context, stateName string) (bool, error) {
	if err := m.validateIdentity(); err != nil {
		return false, err
	}
	if err := validateStateKey(stateName); err != nil {
		return false, err
	}
	m.mu.Lock()
	if change, ok := m.staged[stateName]; ok {
		exists := change.operation == actorStateOpUpsert
		m.mu.Unlock()
		return exists, nil
	}
	m.mu.Unlock()
	response, err := m.client.GetActorState(ctx, &daprclient.GetActorStateRequest{
		ActorType: m.actorType,
		ActorID:   m.actorID,
		KeyName:   stateName,
	})
	if err != nil {
		return false, fmt.Errorf("daprhost: contains actor state key %q: %w", stateName, err)
	}
	return response != nil && len(response.Data) > 0, nil
}

func (m *actorStateManager) Save(ctx context.Context) error {
	if err := m.validateIdentity(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.staged) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m.staged))
	for key := range m.staged {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	operations := make([]*daprclient.ActorStateOperation, 0, len(keys))
	for _, key := range keys {
		change := m.staged[key]
		operation := &daprclient.ActorStateOperation{
			OperationType: change.operation,
			Key:           key,
		}
		if change.operation == actorStateOpUpsert {
			operation.Value = append([]byte(nil), change.value...)
			if change.ttlSeconds != nil {
				ttl := *change.ttlSeconds
				operation.TTLInSeconds = &ttl
			}
		}
		operations = append(operations, operation)
	}
	if err := m.client.SaveStateTransactionally(ctx, m.actorType, m.actorID, operations); err != nil { //nolint:tmgocheck // state manager mu serializes transactional flush and staged-map reset
		return fmt.Errorf("daprhost: save actor state transaction: %w", err)
	}
	m.staged = make(map[string]*stagedChange)
	return nil
}

func (m *actorStateManager) Flush(_ context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staged = make(map[string]*stagedChange)
}
