package actorhost

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	daprclient "github.com/dapr/go-sdk/client"
)

// encodeActorID maps a canonical actor ID to a single URL-safe path segment.
// Dapr's HTTP actor transport routes on actors/{type}/{id}/method/{method} and
// accepts only one actor ID segment, while canonical space IDs contain slashes
// such as /china/pudong.
func encodeActorID(id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(id))
}

func decodeActorID(id string) string {
	raw, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil {
		return id
	}
	return string(raw)
}

type daprClientProvider interface {
	Client() daprclient.Client
}

type daprClientInvoker struct {
	provider daprClientProvider
}

func (i *daprClientInvoker) InvokeActor(
	ctx context.Context,
	actorType, actorID, method string,
	jsonPayload []byte,
) ([]byte, error) {
	client := i.provider.Client()
	if client == nil {
		return nil, errors.New("actorhost: dapr client is not started")
	}
	resp, err := client.InvokeActor(ctx, &daprclient.InvokeActorRequest{
		ActorType: actorType,
		ActorID:   encodeActorID(actorID),
		Method:    method,
		Data:      jsonPayload,
	})
	if err != nil {
		return nil, fmt.Errorf("actorhost: invoke %s/%s.%s: %w", actorType, actorID, method, err)
	}
	if resp == nil {
		return nil, nil
	}
	return resp.Data, nil
}

type daprReminderScheduler struct {
	provider daprClientProvider
}

func (s daprReminderScheduler) RegisterReminder(
	ctx context.Context,
	actorType, actorID, reminderName string,
	dueTime, period time.Duration,
) error {
	client := s.provider.Client()
	if client == nil {
		return errors.New("actorhost: dapr client is not started")
	}
	err := client.RegisterActorReminder(ctx, &daprclient.RegisterActorReminderRequest{
		ActorType: actorType,
		ActorID:   encodeActorID(actorID),
		Name:      reminderName,
		DueTime:   reminderDuration(dueTime),
		Period:    reminderDuration(period),
	})
	if err != nil {
		return fmt.Errorf("actorhost: register reminder %s/%s/%s: %w", actorType, actorID, reminderName, err)
	}
	return nil
}

func (s daprReminderScheduler) UnregisterReminder(
	ctx context.Context,
	actorType, actorID, reminderName string,
) error {
	client := s.provider.Client()
	if client == nil {
		return errors.New("actorhost: dapr client is not started")
	}
	err := client.UnregisterActorReminder(ctx, &daprclient.UnregisterActorReminderRequest{
		ActorType: actorType,
		ActorID:   encodeActorID(actorID),
		Name:      reminderName,
	})
	if err != nil {
		return fmt.Errorf("actorhost: unregister reminder %s/%s/%s: %w", actorType, actorID, reminderName, err)
	}
	return nil
}

func reminderDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.String()
}
