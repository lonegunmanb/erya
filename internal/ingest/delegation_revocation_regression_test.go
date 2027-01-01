package ingest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/lonegunmanb/sofa/nib/actor/task"
	"github.com/lonegunmanb/sofa/nib/model"
)

func waitForDelegationCondition(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(message)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func delegationTokenFromSpec(t *testing.T, spec model.TaskSpec) (string, string) {
	t.Helper()
	payload, err := DecodeIngestTaskPayload(spec.Payload)
	if err != nil {
		t.Fatalf("DecodeIngestTaskPayload: %v", err)
	}
	if payload.DelegationToken == "" {
		t.Fatal("submitted task payload has empty delegation token")
	}
	return payload.DelegationToken, spec.Owner.CorrelationID
}

func TestIngestDispatcher_DelegationRevokedOnEveryTerminalPath(t *testing.T) {
	outcomes := []struct {
		name   string
		status model.TaskStatus
	}{
		{name: "succeeded", status: model.TaskStatusSucceeded},
		{name: "failed", status: model.TaskStatusFailed},
		{name: "cancelled", status: model.TaskStatusCanceled},
	}
	paths := []string{
		"wait_task",
		"wait_task_reconnect",
		"cold_restart_terminal_notifier",
		"cold_restart_status_reconcile",
	}

	for _, outcome := range outcomes {
		for _, path := range paths {
			t.Run(outcome.name+"/"+path, func(t *testing.T) {
				store := newFakeDelegationStore()
				client := newFakeTaskClient()
				now := time.Now().UTC()
				opts := DispatcherOptions{
					Delegations: store,
					ServerURL:   testServerURL,
					Now:         func() time.Time { return now },
				}

				if path == "wait_task_reconnect" {
					client.waitHook = func(context.Context, string, uint64) (*task.GetTaskResp, error) {
						return nil, errors.New("simulated transient wait stream disconnect")
					}
				}

				first := newRemoteDispatcherWithClient(client, opts)
				firstClosed := false
				t.Cleanup(func() {
					if !firstClosed {
						_ = first.Close()
					}
				})
				handle, err := first.SubmitIngest(context.Background(), validRemoteSpec())
				if err != nil {
					t.Fatalf("SubmitIngest: %v", err)
				}
				submitted := client.submittedSpecs()
				if len(submitted) != 1 {
					t.Fatalf("submitted tasks = %d, want 1", len(submitted))
				}
				token, delegationID := delegationTokenFromSpec(t, submitted[0])
				owner := submitted[0].Owner
				if !store.tokenValid(token, now) {
					t.Fatal("delegation token was not valid before task completion")
				}

				switch path {
				case "wait_task":
					select {
					case <-client.waitStarted:
					case <-time.After(2 * time.Second):
						t.Fatal("WaitTask watcher did not start")
					}
					client.setStatus(handle.TaskID, model.TaskStatusRunning)
					if outcome.status == model.TaskStatusCanceled {
						if err := first.CancelIngest(context.Background(), handle.TaskID); err != nil {
							t.Fatalf("CancelIngest: %v", err)
						}
					} else {
						client.setTerminal(handle.TaskID, outcome.status, "test terminal outcome")
					}
				case "wait_task_reconnect":
					select {
					case <-client.waitStarted:
					case <-time.After(2 * time.Second):
						t.Fatal("WaitTask reconnect watcher did not start")
					}
					client.setStatus(handle.TaskID, model.TaskStatusRunning)
					baselineGets, _ := client.callCounts()
					waitForDelegationCondition(t, 2*time.Second, func() bool {
						gets, _ := client.callCounts()
						return gets > baselineGets
					}, "watcher did not fall back to GetTask polling after WaitTask disconnect")
					if !store.tokenValid(token, now) {
						t.Fatal("transient WaitTask reconnect revoked an active task delegation")
					}
					client.setTerminal(handle.TaskID, outcome.status, "observed after reconnect")
				case "cold_restart_terminal_notifier":
					firstClosed = true
					if err := first.Close(); err != nil {
						t.Fatalf("Close first dispatcher: %v", err)
					}
					fresh := newRemoteDispatcherWithClient(client, opts)
					t.Cleanup(func() { _ = fresh.Close() })
					client.setStatus(handle.TaskID, model.TaskStatusRunning)
					client.setTerminal(handle.TaskID, outcome.status, "post-restart terminal callback")
					fresh.notifyTerminal(task.TerminalReceipt{
						TaskID:     handle.TaskID,
						Generation: handle.Generation,
						Status:     outcome.status,
					}, owner)
				case "cold_restart_status_reconcile":
					firstClosed = true
					if err := first.Close(); err != nil {
						t.Fatalf("Close first dispatcher: %v", err)
					}
					fresh := newRemoteDispatcherWithClient(client, opts)
					t.Cleanup(func() { _ = fresh.Close() })
					client.setStatus(handle.TaskID, model.TaskStatusRunning)
					client.setTerminal(handle.TaskID, outcome.status, "post-restart snapshot reconcile")
					status, statusErr := fresh.GetIngestStatus(context.Background(), handle.TaskID)
					if statusErr != nil {
						t.Fatalf("fresh GetIngestStatus: %v", statusErr)
					}
					if status.Status != outcome.status {
						t.Fatalf("fresh status = %q, want %q", status.Status, outcome.status)
					}
				}

				store.waitRevoked(t, delegationID, 3*time.Second)
				if store.tokenValid(token, now) {
					t.Fatal("terminal outcome left erya_dlg_ token valid")
				}
				if got := store.revocationCount(delegationID); got < 1 {
					t.Fatalf("revocation count = %d, want at least 1", got)
				}
				if path != "wait_task" || outcome.status != model.TaskStatusCanceled {
					if cancels := client.cancelRequests(); len(cancels) != 0 {
						t.Fatalf("terminal revocation path invoked CancelTask %d time(s)", len(cancels))
					}
				}
			})
		}
	}

	t.Run("cancelled/cold_restart_explicit_cancel", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		opts := DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}
		first := newRemoteDispatcherWithClient(client, opts)
		handle, err := first.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		submitted := client.submittedSpecs()
		token, delegationID := delegationTokenFromSpec(t, submitted[0])
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		if err := first.Close(); err != nil {
			t.Fatalf("Close first dispatcher: %v", err)
		}

		fresh := newRemoteDispatcherWithClient(client, opts)
		t.Cleanup(func() { _ = fresh.Close() })
		if err := fresh.CancelIngest(context.Background(), handle.TaskID); err != nil {
			t.Fatalf("fresh CancelIngest: %v", err)
		}
		store.waitRevoked(t, delegationID, 3*time.Second)
		if store.tokenValid(token, now) {
			t.Fatal("explicit cancel after cold restart left erya_dlg_ token valid")
		}
		if cancels := client.cancelRequests(); len(cancels) != 1 {
			t.Fatalf("CancelTask calls = %d, want 1", len(cancels))
		}
	})
}

func TestIngestDispatcher_RunningTaskNeverPrematurelyRevoked(t *testing.T) {
	t.Run("v1_to_v2_self_repair", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		select {
		case <-client.waitStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("WaitTask watcher did not start")
		}
		token, delegationID := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		client.setLease(handle.TaskID, fakeLease{leaseID: "lease-v1", appID: "worker-a", processID: "proc-a", attempt: 1})

		v1Baseline, _ := client.callCounts()
		waitForDelegationCondition(t, 2*time.Second, func() bool {
			gets, _ := client.callCounts()
			return gets > v1Baseline
		}, "watcher did not observe the v1 execution snapshot")
		if !store.tokenValid(token, now) || store.revocationCount(delegationID) != 0 {
			t.Fatal("v1 execution prematurely revoked the active task delegation")
		}

		client.setLease(handle.TaskID, fakeLease{leaseID: "lease-v2", appID: "worker-b", processID: "proc-b", attempt: 2})
		v2Baseline, _ := client.callCounts()
		waitForDelegationCondition(t, 2*time.Second, func() bool {
			gets, _ := client.callCounts()
			return gets > v2Baseline
		}, "watcher did not observe the v2 self-repair snapshot")
		if !store.tokenValid(token, now) || store.revocationCount(delegationID) != 0 {
			t.Fatal("v1 -> v2 self-repair prematurely revoked the active task delegation")
		}

		client.setTerminal(handle.TaskID, model.TaskStatusSucceeded, "v2 repair completed")
		store.waitRevoked(t, delegationID, 3*time.Second)
		if store.tokenValid(token, now) {
			t.Fatal("terminal completion after v2 self-repair left delegation valid")
		}
	})

	t.Run("transient_wait_task_reconnect", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		client.waitHook = func(context.Context, string, uint64) (*task.GetTaskResp, error) {
			return nil, errors.New("simulated wait stream reconnect")
		}
		now := time.Now().UTC()
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		select {
		case <-client.waitStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("WaitTask watcher did not start")
		}
		token, delegationID := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		client.setStatus(handle.TaskID, model.TaskStatusRunning)

		baselineGets, _ := client.callCounts()
		waitForDelegationCondition(t, 2*time.Second, func() bool {
			gets, _ := client.callCounts()
			return gets > baselineGets
		}, "watcher did not observe the active task after transient reconnect")
		if !store.tokenValid(token, now) || store.revocationCount(delegationID) != 0 {
			t.Fatal("transient reconnect prematurely revoked the active task delegation")
		}

		client.setTerminal(handle.TaskID, model.TaskStatusFailed, "failed after reconnect")
		store.waitRevoked(t, delegationID, 3*time.Second)
		if store.tokenValid(token, now) {
			t.Fatal("reconnected terminal failure left delegation valid")
		}
	})

	t.Run("explicit_cancel_allowed", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		select {
		case <-client.waitStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("WaitTask watcher did not start")
		}
		token, delegationID := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		if !store.tokenValid(token, now) {
			t.Fatal("delegation was invalid before explicit cancel")
		}
		if err := dispatcher.CancelIngest(context.Background(), handle.TaskID); err != nil {
			t.Fatalf("CancelIngest: %v", err)
		}
		store.waitRevoked(t, delegationID, 3*time.Second)
		if store.tokenValid(token, now) {
			t.Fatal("explicit cancel did not revoke the active task delegation")
		}
	})

	t.Run("ttl_expiry_allowed", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

		handle, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("SubmitIngest: %v", err)
		}
		select {
		case <-client.waitStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("WaitTask watcher did not start")
		}
		token, delegationID := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		client.setStatus(handle.TaskID, model.TaskStatusRunning)
		if !store.tokenValid(token, now) {
			t.Fatal("delegation was invalid before TTL expiry")
		}
		if store.tokenValid(token, now.Add(IngestDelegationTTL)) {
			t.Fatal("delegation remained valid at its TTL boundary")
		}
		if store.revocationCount(delegationID) != 0 {
			t.Fatal("TTL expiry path unexpectedly triggered an early explicit revocation")
		}
	})
}

func TestIngestDispatcher_IdempotentRetryWithKeyKeepsActiveAndRevokesUnusedTentative(t *testing.T) {
	t.Run("active_task_warm_retry", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		dispatcher := newRemoteTestDispatcher(t, client, store, now, nil)

		first, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("first SubmitIngest: %v", err)
		}
		select {
		case <-client.waitStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("WaitTask watcher did not start")
		}
		client.setStatus(first.TaskID, model.TaskStatusRunning)
		firstToken, firstDelegation := delegationTokenFromSpec(t, client.submittedSpecs()[0])

		retry, err := dispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("retry SubmitIngest: %v", err)
		}
		if retry.TaskID != first.TaskID {
			t.Fatalf("retry handle = %q, want canonical %q", retry.TaskID, first.TaskID)
		}
		submitted := client.submittedSpecs()
		if len(submitted) != 2 {
			t.Fatalf("submitted tasks = %d, want 2", len(submitted))
		}
		tentativeToken, tentativeDelegation := delegationTokenFromSpec(t, submitted[1])
		if tentativeDelegation == firstDelegation || tentativeToken == firstToken {
			t.Fatal("idempotent retry re-used canonical delegation instead of issuing a tentative one")
		}
		if !store.tokenValid(firstToken, now) {
			t.Fatal("idempotent retry revoked the active canonical delegation")
		}
		if store.tokenValid(tentativeToken, now) {
			t.Fatal("idempotent retry left the unused tentative delegation valid")
		}
		if store.revocationCount(firstDelegation) != 0 {
			t.Fatal("idempotent retry recorded revocation against the active canonical delegation")
		}

		client.setTerminal(first.TaskID, model.TaskStatusFailed, "retry canonical completion")
		store.waitRevoked(t, firstDelegation, 3*time.Second)
		if store.tokenValid(firstToken, now) {
			t.Fatal("terminal completion left the retried canonical delegation valid")
		}
	})

	t.Run("cold_restart_active_retry", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		opts := DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}
		firstDispatcher := newRemoteDispatcherWithClient(client, opts)
		first, err := firstDispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("first SubmitIngest: %v", err)
		}
		client.setStatus(first.TaskID, model.TaskStatusRunning)
		firstToken, firstDelegation := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		if err := firstDispatcher.Close(); err != nil {
			t.Fatalf("Close first dispatcher: %v", err)
		}

		fresh := newRemoteDispatcherWithClient(client, opts)
		t.Cleanup(func() { _ = fresh.Close() })
		retry, err := fresh.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("fresh retry SubmitIngest: %v", err)
		}
		if retry.TaskID != first.TaskID {
			t.Fatalf("fresh retry handle = %q, want canonical %q", retry.TaskID, first.TaskID)
		}
		submitted := client.submittedSpecs()
		if len(submitted) != 2 {
			t.Fatalf("submitted tasks = %d, want 2", len(submitted))
		}
		tentativeToken, tentativeDelegation := delegationTokenFromSpec(t, submitted[1])
		if tentativeDelegation == firstDelegation {
			t.Fatal("cold retry re-used canonical delegation instead of issuing a tentative one")
		}
		if !store.tokenValid(firstToken, now) {
			t.Fatal("cold restart retry revoked the active canonical delegation")
		}
		if store.tokenValid(tentativeToken, now) {
			t.Fatal("cold restart retry left the unused tentative delegation valid")
		}
		if store.revocationCount(firstDelegation) != 0 {
			t.Fatal("cold restart retry revoked the active canonical delegation")
		}

		client.setTerminal(first.TaskID, model.TaskStatusFailed, "failed after cold retry")
		store.waitRevoked(t, firstDelegation, 3*time.Second)
		if store.tokenValid(firstToken, now) {
			t.Fatal("terminal completion after cold retry left canonical delegation valid")
		}
	})

	t.Run("cold_restart_terminal_retry", func(t *testing.T) {
		store := newFakeDelegationStore()
		client := newFakeTaskClient()
		now := time.Now().UTC()
		opts := DispatcherOptions{
			Delegations: store,
			ServerURL:   testServerURL,
			Now:         func() time.Time { return now },
		}
		firstDispatcher := newRemoteDispatcherWithClient(client, opts)
		first, err := firstDispatcher.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("first SubmitIngest: %v", err)
		}
		client.setStatus(first.TaskID, model.TaskStatusRunning)
		firstToken, firstDelegation := delegationTokenFromSpec(t, client.submittedSpecs()[0])
		if err := firstDispatcher.Close(); err != nil {
			t.Fatalf("Close first dispatcher: %v", err)
		}
		client.setTerminal(first.TaskID, model.TaskStatusSucceeded, "completed before restart")

		fresh := newRemoteDispatcherWithClient(client, opts)
		t.Cleanup(func() { _ = fresh.Close() })
		retry, err := fresh.SubmitIngest(context.Background(), validRemoteSpec())
		if err != nil {
			t.Fatalf("fresh terminal retry SubmitIngest: %v", err)
		}
		if retry.TaskID != first.TaskID || retry.Status != model.TaskStatusSucceeded {
			t.Fatalf("fresh terminal retry handle = %+v, want succeeded %q", retry, first.TaskID)
		}
		submitted := client.submittedSpecs()
		if len(submitted) != 2 {
			t.Fatalf("submitted tasks = %d, want 2", len(submitted))
		}
		tentativeToken, tentativeDelegation := delegationTokenFromSpec(t, submitted[1])
		store.waitRevoked(t, firstDelegation, 3*time.Second)
		store.waitRevoked(t, tentativeDelegation, 3*time.Second)
		if store.tokenValid(firstToken, now) {
			t.Fatal("cold terminal retry left the canonical delegation valid")
		}
		if store.tokenValid(tentativeToken, now) {
			t.Fatal("cold terminal retry left the unused tentative delegation valid")
		}
	})
}
