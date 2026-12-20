package domain

import "github.com/lonegunmanb/erya/internal/actor/space"

// writeThroughFenceRejected rejects an in-flight write-through mutation after
// the catalog unlink fence has tombstoned the link or advanced its epoch.
func writeThroughFenceRejected(base space.SpaceDomain, req space.ApplyMutationReq) bool {
	if req.ViaSymlinkLinkID == "" || req.ExpectedLinkEpoch == 0 {
		return false
	}
	if unlinkedEpoch, ok := base.UnlinkedLinks[req.ViaSymlinkLinkID]; ok {
		if unlinkedEpoch == 0 || unlinkedEpoch >= req.ExpectedLinkEpoch {
			return true
		}
	}
	if observed, ok := base.LinkEpochs[req.ViaSymlinkLinkID]; ok && observed > req.ExpectedLinkEpoch {
		return true
	}
	return false
}
