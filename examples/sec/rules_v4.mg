# Erya Universal Pure-Topology Ruleset v4 (Stage 2 Zero-Domain Evolution)
# Zero KINDS literals, zero hardcoded amounts/counts/days, zero domain strings.
# Strictly generalizes v3 (47 rules) with 2 domain-agnostic structural upgrades:
#   1. doc_target_anomaly: attributes rare ephemeral-document states not only to
#      the document sender (`X --sends--> C`), but also to the document target
#      (`C --at--> Target`), enabling independent senders across disjoint source
#      families to converge on a shared target entity.
#   2. Strict temporal ordering `before(E1, E2)` on `escalation_pair` so only
#      routine-then-rare escalations fire (eliminating reverse false alarms).

distinct_node(Y,Z) :- different(Y,Z), Y != Z.
distinct_node(Z,Y) :- different(Y,Z), Y != Z.
current(E,X,R,Y) :- live(E), edge(E,X,R,Y).
recent_edge(E,X,R,Y) :- recent(E), edge(E,X,R,Y).
actor_current(E,X,R,Y) :- current(E,X,R,Y).
actor_current(E,X,R,Y) :- exclusive_proxy(X,D), current(E,D,R,Y), X != Y.
actor_recent(E,X,R,Y) :- recent_edge(E,X,R,Y).
actor_recent(E,X,R,Y) :- exclusive_proxy(X,D), recent_edge(E,D,R,Y), X != Y.
policy_violation(X,R,Y,E,F) :- recent_edge(E,X,R,Y), forbidden(F,X,R,Y), overlap(E,F).
duplicate_clash(X,R,Y,E,F) :- recent_edge(E,X,R,Y), functional(R), recent_edge(F,X,R,Z), overlap(E,F), distinct_node(Y,Z).
claim_touch_clash(P,R,C,Es,Ec) :- actor_recent(Es,P,"sends",C), ephemeral(C), recent_edge(Ea,C,"affects",B), duplicate_clash(B,R,Y,Ec,Fc), P != C.
doc_actor(C,X,E) :- actor_recent(E,X,"sends",C), ephemeral(C), X != C.
is_doc(C) :- doc_actor(C,X,E).
shared_secret_anchor(X,Y,R,Z,E1,E2) :- private_hub(Z,R), actor_recent(E1,X,R,Z), actor_recent(E2,Y,R,Z), X != Y, X != Z, Y != Z, E1 != E2, !is_doc(X), !is_doc(Y), !prior_link(X,Y), !expected_now(X,"related",Y).
doc_shared_endpoint(X,Y,R,Z,Er1,Er2) :- private_hub(Z,R), recent_edge(Er1,C1,R,Z), recent_edge(Er2,C2,R,Z), doc_actor(C1,X,Ec1), doc_actor(C2,Y,Ec2), X != Y, C1 != C2, X != Z, Y != Z, !prior_link(X,Y), !expected_now(X,"related",Y).
collusion_pair(X,Y,C1,C2,Z,Esig,Ehub) :- doc_actor(C1,X,Ec1), doc_actor(C2,Y,Ec2), X != Y, C1 != C2, co_signature(C1,C2,Esig,Wsig), shared_secret_anchor(X,Y,R,Z,Ehub,Whub).
ephemeral_state(X,R,C,V,E1,E2) :- actor_recent(E1,X,R,C), ephemeral(C), recent_edge(E2,C,"state",V), overlap(E1,E2), X != C, C != V.
rare_doc_pattern(X,R,C,E1,E2) :- ephemeral_state(X,R,C,V,E1,E2), rare_2hop_state(R,V).
doc_state_anomaly(X,C,V,E2) :- doc_actor(C,X,E1), recent_edge(E2,C,"state",V), overlap(E1,E2), rare_2hop_state("sends",V), C != V.
doc_target_anomaly(T,C,V,Eat,Es) :- rare_2hop_state("sends",V), recent_edge(Es,C,"state",V), ephemeral(C), recent_edge(Eat,C,"at",T), overlap(Eat,Es), C != T, C != V.
escalation_pair(X,C1,C2,E1,Es2) :- rare_2hop_state("sends",V2), recent_edge(Es2,C2,"state",V2), doc_actor(C2,X,E2), doc_actor(C1,X,E1), before(E1,E2), C1 != C2, recent_edge(Es1,C1,"state",V1), !rare_2hop_state("sends",V1), V1 != V2.
deviation_2hop(X,R,C,E1,E2) :- ephemeral_state(X,R,C,V,E1,E2), stable_2hop(X,R,Z), unseen_2hop(X,R,V), V != Z.
burst_out(X,R,E) :- high_out(X,R), actor_recent(E,X,R,Y).
burst_in(H,R,E) :- high_in(H,R), current(E,X,R,H).
unusual_target(X,R,Y,E) :- current(E,X,R,Y), stable(X,R,Z), unseen(E), Y != Z, !expected_now(X,R,Y).
unmet_obligation(X,R,Y,C,F) :- expected(F,X,R,Y), elapsed(C,F), unfilled(C,F).
shared(X,Y,R,Z,E,F) :- small_in(Z,R), current(E,X,R,Z), current(F,Y,R,Z), X != Y, X != Z, Y != Z.
hint(X,Y,R,S,Z,U,E,F,G,H) :- shared(X,Y,R,Z,E,F), shared(X,Y,S,U,G,H), R != S, Z != U, X != U, Y != U.
lead(X,"salient","constraint",R,Y,E,F) :- policy_violation(X,R,Y,E,F).
lead(X,"salient","conflict",R,Y,E,F) :- duplicate_clash(X,R,Y,E,F).
lead(P,"salient","conflict",R,C,Es,Ec) :- claim_touch_clash(P,R,C,Es,Ec).
lead(X,"salient","shared_anchor",R,Z,E1,E2) :- shared_secret_anchor(X,Y,R,Z,E1,E2).
lead(X,"salient","shared_endpoint",R,Z,Er1,Er2) :- doc_shared_endpoint(X,Y,R,Z,Er1,Er2).
lead(X,"salient","ring","sends",C1,Esig,Ehub) :- collusion_pair(X,Y,C1,C2,Z,Esig,Ehub).
lead(X,"salient","rarity",R,C,E1,E2) :- rare_doc_pattern(X,R,C,E1,E2).
lead(X,"salient","doc_anomaly","state",V,E2,E2) :- doc_state_anomaly(X,C,V,E2).
lead(T,"salient","target_anomaly","at",C,Eat,Es) :- doc_target_anomaly(T,C,V,Eat,Es).
lead(X,"salient","escalation","sends",C2,E1,Es2) :- escalation_pair(X,C1,C2,E1,Es2).
lead(X,"salient","volume",R,X,E,E) :- burst_out(X,R,E).
lead(H,"salient","hub_anomaly",R,H,E,E) :- burst_in(H,R,E).
lead(X,"context","change",R,Y,E,E) :- unusual_target(X,R,Y,E).
lead(X,"context","change",R,C,E1,E2) :- deviation_2hop(X,R,C,E1,E2).
lead(X,"context","absence",R,Y,C,F) :- unmet_obligation(X,R,Y,C,F).
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,Tier2,B,S,L2,E2,W2), live(E1), A != B, E1 != E2.
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,Tier2,B,S,L2,E2,W2), live(E2), A != B, E1 != E2.
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,"salient",B,S,L2,E2,W2), live(E1), L1 != L2, E1 != E2.
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,"salient",B,S,L2,E2,W2), live(E2), L1 != L2, E1 != E2.
bridge(X,Y,T,A,R,E1,W1,B,S,E2,W2) :- bond(X,T,Y), lead(X,"salient",A,R,L1,E1,W1), lead(Y,"salient",B,S,L2,E2,W2), live(E1), A != B, R != T, S != T, E1 != E2.
bridge(X,Y,T,A,R,E1,W1,B,S,E2,W2) :- bond(X,T,Y), lead(X,"salient",A,R,L1,E1,W1), lead(Y,"salient",B,S,L2,E2,W2), live(E2), A != B, R != T, S != T, E1 != E2.
