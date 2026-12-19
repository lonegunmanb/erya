//go:build !with_tla

package actorrt

func EmitTransitionTrace(actorType, actorID, action string, control any, outboxLen int) {}
