package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/actor/space"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	hoistOperationTimeout      = 25 * time.Second
	coordinationCleanupTimeout = 5 * time.Second
	coordinationRetryDelay     = 25 * time.Millisecond
)

var writeThroughOpSeq atomic.Uint64

func detachedOperationContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}

func (s *spaceServer) acquireWriteThroughLease(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
	req applyMutationRequest,
) (func(), bool) {
	if req.ViaSymlinkLinkID == "" {
		return nil, true
	}
	opID := fmt.Sprintf("wt-%d", writeThroughOpSeq.Add(1))
	begin, err := s.client.BeginCoordination(r.Context(), catalog.BeginCoordReq{
		OpID: opID, Actor: principal, SpacePath: req.SpacePath,
	})
	if err != nil {
		writeInternalError(w)
		return nil, false
	}
	if !begin.Started {
		WriteError(w, http.StatusConflict, "COORDINATION_BUSY", "coordination is busy")
		return nil, false
	}
	release := func() {
		ctx, cancel := detachedOperationContext(r.Context(), coordinationCleanupTimeout)
		defer cancel()
		_, _ = s.client.FinishCoordination(ctx, catalog.FinishCoordReq{OpID: opID, Abort: true})
	}
	return release, true
}

func (s *spaceServer) pendingNotificationAndHoist(
	ctx context.Context,
	spacePath, pendingID string,
) (string, *domain.PendingHoistIntent) {
	raw, err := s.rawState(ctx, spacePath)
	if err != nil {
		return "", nil
	}
	for _, pending := range raw.PendingQueue {
		if pending.ID != pendingID {
			continue
		}
		var hoist *domain.PendingHoistIntent
		if pending.Hoist != nil {
			copied := *pending.Hoist
			hoist = &copied
		}
		return pending.NotifyViaSpace, hoist
	}
	return "", nil
}

func (s *spaceServer) completeHoistRedirect(
	ctx context.Context,
	pendingID string,
	principal protocol.CallerPrincipal,
	fromSpace, ancestor, entityID, anchorID string,
) error {
	opCtx, cancel := detachedOperationContext(ctx, hoistOperationTimeout)
	defer cancel()
	opID := "hoist-review:" + pendingID
	if err := s.beginCoordinationRetry(opCtx, opID, principal, ancestor); err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			_, _ = s.client.FinishCoordination(opCtx, catalog.FinishCoordReq{OpID: opID, Abort: true})
		}
	}()
	finish, err := s.client.FinishCoordination(opCtx, catalog.FinishCoordReq{
		OpID: opID, OldHostPath: fromSpace, NewHostPath: ancestor,
		OldEntityID: entityID, NewAnchorID: anchorID,
	})
	if err != nil || finish == nil || !finish.Finished {
		return errors.New("server: hoist redirect failed")
	}
	finished = true
	return nil
}

func (s *spaceServer) beginCoordinationRetry(
	ctx context.Context,
	opID string,
	principal protocol.CallerPrincipal,
	spacePath string,
) error {
	for {
		begin, err := s.client.BeginCoordination(ctx, catalog.BeginCoordReq{
			OpID: opID, Actor: principal, SpacePath: spacePath,
		})
		if err != nil {
			return err
		}
		if begin.Started {
			return nil
		}
		timer := time.NewTimer(coordinationRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *spaceServer) recoverHoistOutcome(
	ctx context.Context,
	ancestor string,
	before domain.SpaceState,
	summary string,
	mutation domain.WriteMutation,
) (*space.ApplyMutationResp, bool) {
	after, err := s.rawState(ctx, ancestor)
	if err != nil {
		return nil, false
	}
	if pending, ok := recoverPendingHoist(before, after, summary, mutation); ok {
		return &space.ApplyMutationResp{
			Accepted: true,
			Result: domain.ApplyResult{
				Outcome: domain.OutcomeQueuedForReview,
				Pending: &pending,
			},
		}, true
	}
	if revision, ok := recoverCommittedHoist(before, after, mutation); ok {
		copied := revision
		return &space.ApplyMutationResp{
			Accepted: true,
			Result: domain.ApplyResult{
				Outcome:  domain.OutcomeCommitted,
				Revision: &copied,
			},
		}, true
	}
	return nil, false
}

func mutationFingerprint(m domain.WriteMutation) string {
	var b strings.Builder
	writeFingerprintID(&b, "o", idsOf(m.Observations, func(o domain.Observation) string { return o.ID }))
	writeFingerprintID(&b, "c", idsOf(m.Claims, func(c domain.Claim) string { return c.ID }))
	writeFingerprintID(&b, "t", idsOf(m.Tombstones, func(t domain.Tombstone) string { return t.ID }))
	writeFingerprintID(&b, "m", idsOf(m.Terms, func(t domain.TermDef) string { return t.Name }))
	writeFingerprintID(&b, "r", idsOf(m.Rules, func(r domain.RuleDef) string { return r.ID }))
	return b.String()
}

func idsOf[T any](items []T, id func(T) string) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, id(item))
	}
	return out
}

func writeFingerprintID(b *strings.Builder, kind string, ids []string) {
	for _, id := range ids {
		b.WriteString(kind)
		b.WriteByte(':')
		b.WriteString(id)
		b.WriteByte(';')
	}
}

func recoverPendingHoist(
	before, after domain.SpaceState,
	summary string,
	mutation domain.WriteMutation,
) (domain.PendingRevision, bool) {
	beforeIDs := make(map[string]struct{}, len(before.PendingQueue))
	for _, pending := range before.PendingQueue {
		beforeIDs[pending.ID] = struct{}{}
	}
	want := mutationFingerprint(mutation)
	for _, pending := range after.PendingQueue {
		if _, existed := beforeIDs[pending.ID]; existed {
			continue
		}
		if pending.Summary == summary && mutationFingerprint(pending.Mutation) == want {
			return pending, true
		}
	}
	return domain.PendingRevision{}, false
}

func recoverCommittedHoist(
	before, after domain.SpaceState,
	mutation domain.WriteMutation,
) (domain.Revision, bool) {
	if len(after.Revisions) <= len(before.Revisions) {
		return domain.Revision{}, false
	}
	for _, rev := range after.Revisions[len(before.Revisions):] {
		if revisionAddsMutation(rev, mutation) {
			return rev, true
		}
	}
	return domain.Revision{}, false
}

func revisionAddsMutation(rev domain.Revision, mutation domain.WriteMutation) bool {
	matched := false
	obs := toIDSet(rev.AddedObsIDs)
	for _, o := range mutation.Observations {
		if _, ok := obs[o.ID]; !ok {
			return false
		}
		matched = true
	}
	claims := toIDSet(rev.AddedClaimIDs)
	for _, c := range mutation.Claims {
		if _, ok := claims[c.ID]; !ok {
			return false
		}
		matched = true
	}
	tombs := toIDSet(rev.AddedTombstoneIDs)
	for _, t := range mutation.Tombstones {
		if _, ok := tombs[t.ID]; !ok {
			return false
		}
		matched = true
	}
	return matched
}

func toIDSet(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}
