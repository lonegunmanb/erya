distinct_node(Y,Z) :- different(Y,Z), Y != Z.
distinct_node(Z,Y) :- different(Y,Z), Y != Z.
current(E,X,R,Y) :- live(E), edge(E,X,R,Y).
recent_edge(E,X,R,Y) :- recent(E), edge(E,X,R,Y).
actor_current(E,X,R,Y) :- current(E,X,R,Y).
actor_current(E,X,R,Y) :- exclusive_proxy(X,D), current(E,D,R,Y), X != Y.
actor_recent(E,X,R,Y) :- recent_edge(E,X,R,Y).
actor_recent(E,X,R,Y) :- exclusive_proxy(X,D), recent_edge(E,D,R,Y), X != Y.
target_of(Y,Y,E) :- recent_edge(E,U,R,Y).
target_of(Y,D,E) :- exclusive_proxy(Y,D), recent_edge(E,U,R,D).
clash(X,R,Y,E,F) :- recent_edge(E,X,R,Y), functional(R), recent_edge(F,X,R,Z), overlap(E,F), distinct_node(Y,Z).
violation(X,R,Y,E,F) :- recent_edge(E,X,R,Y), forbidden(F,X,R,Y), overlap(E,F).
deviation_1hop(X,R,Y,E) :- current(E,X,R,Y), stable(X,R,Z), unseen(E), Y != Z, !expected_now(X,R,Y).
influx(Y,R,E) :- high_in(Y,R), current(E,X,R,Y).
spread(X,R,E) :- high_out(X,R), actor_current(E,X,R,Y).
gap(X,R,Y,C) :- stable(X,R,Y), missing(C,X,R,Y).
unmet(X,R,Y,C,F) :- expected(F,X,R,Y), elapsed(C,F), unfilled(C,F).
shared(X,Y,R,Z,E,F) :- small_in(Z,R), current(E,X,R,Z), current(F,Y,R,Z), X != Y, X != Z, Y != Z.
hint(X,Y,R,S,Z,U,E,F,G,H) :- shared(X,Y,R,Z,E,F), shared(X,Y,S,U,G,H), R != S, Z != U, X != U, Y != U.
ephemeral_state_live(X,R,M,V,E1,E2) :- actor_current(E1,X,R,M), ephemeral(M), current(E2,M,"state",V), overlap(E1,E2), X != M, M != V.
ephemeral_state_recent(X,R,M,V,E1,E2) :- actor_recent(E1,X,R,M), ephemeral(M), recent_edge(E2,M,"state",V), overlap(E1,E2), X != M, M != V.
deviation_2hop(X,R,M,E1,E2) :- ephemeral_state_live(X,R,M,V,E1,E2), stable_2hop(X,R,Z), unseen_2hop(X,R,V), V != Z.
rare_action(X,R,M,E1,E2) :- ephemeral_state_recent(X,R,M,V,E1,E2), rare_2hop_state(R,V).
rare_direct(X,V,E) :- actor_recent(E,X,"state",V), rare_1hop_state(V).
unauthorized_touch(U,Owner,D,"accesses",E) :- recent_edge(E,U,"accesses",D), exclusive_proxy(Owner,D), U != Owner, unseen(E), !expected_now(U,"accesses",D).
unauthorized_touch(U,Owner,D,"controls",E) :- recent_edge(E,U,"controls",D), exclusive_proxy(Owner,D), U != Owner, unseen(E), !expected_now(U,"controls",D).
acute_incident(Inc,L,El,Es) :- recent_edge(Es,Inc,"state",V), rare_1hop_state(V), recent_edge(El,Inc,"at",L), overlap(Es,El), Inc != L.
acute_incident(Inc,L,El,Es) :- recent_edge(Es,Inc,"state",V), rare_1hop_state(V), recent_edge(El,Inc,"affects",L), overlap(Es,El), Inc != L.
co_exposure(X,L,El,Ex) :- acute_incident(Inc,L,El,Es), recent_edge(Ex,X,"at",L), overlap(Ex,El), X != Inc, X != L.
probe_emit_edge(E1,X,"accesses",M) :- actor_recent(E1,X,"accesses",M), ephemeral(M), X != M.
probe_emit_edge(E1,X,"sends",M) :- actor_recent(E1,X,"sends",M), ephemeral(M), X != M.
probe_emit_edge(E1,X,"uses",M) :- actor_recent(E1,X,"uses",M), ephemeral(M), X != M.
probe_target_edge(E2,M,T) :- recent_edge(E2,M,"affects",T), M != T.
probe_target_edge(E2,M,T) :- recent_edge(E2,M,"related",T), M != T.
probe_target_edge(E2,M,T) :- recent_edge(E2,M,"receives",T), M != T.
stranger_probe(X,Y,"accesses",E,E) :- actor_recent(E,X,"accesses",T), target_of(Y,T,E), X != Y, unseen(E), !prior_link(X,Y).
stranger_probe(X,Y,"affects",E,E) :- actor_recent(E,X,"affects",T), target_of(Y,T,E), X != Y, unseen(E), !prior_link(X,Y).
stranger_probe(X,Y,R,E1,E2) :- probe_emit_edge(E1,X,R,M), probe_target_edge(E2,M,T), overlap(E1,E2), target_of(Y,T,E2), X != Y, !prior_link(X,Y).
stalking_meet(X,Y,L,Ep,Em) :- stranger_probe(X,Y,R,Ep,Wp), small_in(L,"at"), current(Em,X,"at",L), current(Ey,Y,"at",L), overlap(Em,Ey), Ep != Em.
lead(X,"salient","conflict",R,Y,E,F) :- clash(X,R,Y,E,F).
lead(X,"salient","constraint",R,Y,E,F) :- violation(X,R,Y,E,F).
lead(Y,"salient","volume",R,Y,E,E) :- influx(Y,R,E).
lead(X,"salient","volume",R,X,E,E) :- spread(X,R,E).
lead(X,"salient","rarity",R,M,E1,E2) :- rare_action(X,R,M,E1,E2).
lead(X,"salient","rarity","state",V,E,E) :- rare_direct(X,V,E).
lead(U,"salient","intrusion",R,D,E,E) :- unauthorized_touch(U,Owner,D,R,E).
lead(Owner,"salient","intrusion",R,D,E,E) :- unauthorized_touch(U,Owner,D,R,E).
lead(X,"salient","exposure","at",L,El,Ex) :- co_exposure(X,L,El,Ex).
lead(Y,"salient","targeting",R,X,E1,E2) :- stranger_probe(X,Y,R,E1,E2).
lead(X,"salient","stalking","at",L,Ep,Em) :- stalking_meet(X,Y,L,Ep,Em).
lead(X,"context","change",R,Y,E,E) :- deviation_1hop(X,R,Y,E).
lead(X,"context","change",R,M,E1,E2) :- deviation_2hop(X,R,M,E1,E2).
lead(X,"context","absence",R,Y,C,F) :- unmet(X,R,Y,C,F).
active_locus(L) :- lead(X,Tier,Cat,R,L,E1,E2).
same_scene_echo("exposure",L,"change",L) :- active_locus(L).
same_scene_echo("change",L,"exposure",L) :- active_locus(L).
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,Tier2,B,S,L2,E2,W2), live(E1), A != B, E1 != E2, !same_scene_echo(A,L1,B,L2).
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,Tier2,B,S,L2,E2,W2), live(E2), A != B, E1 != E2, !same_scene_echo(A,L1,B,L2).
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,"salient",B,S,L2,E2,W2), live(E1), L1 != L2, E1 != E2.
candidate(X,A,R,E1,W1,B,S,E2,W2) :- lead(X,"salient",A,R,L1,E1,W1), lead(X,"salient",B,S,L2,E2,W2), live(E2), L1 != L2, E1 != E2.
bridge(X,Y,T,A,R,E1,W1,B,S,E2,W2) :- bond(X,T,Y), lead(X,"salient",A,R,L1,E1,W1), lead(Y,"salient",B,S,L2,E2,W2), live(E1), A != B, R != T, S != T, E1 != E2.
bridge(X,Y,T,A,R,E1,W1,B,S,E2,W2) :- bond(X,T,Y), lead(X,"salient",A,R,L1,E1,W1), lead(Y,"salient",B,S,L2,E2,W2), live(E2), A != B, R != T, S != T, E1 != E2.
