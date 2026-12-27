distinct_node(Y,Z) :- different(Y,Z), Y != Z.
distinct_node(Z,Y) :- different(Y,Z), Y != Z.
current(E,X,R,Y) :- live(E), edge(E,X,R,Y).
clash(X,R,E,F) :- current(E,X,R,Y), functional(R), current(F,X,R,Z), overlap(E,F), distinct_node(Y,Z).
violation(X,R,E,F) :- current(E,X,R,Y), forbidden(F,X,R,Y), overlap(E,F).
deviation(X,R,E) :- current(E,X,R,Y), stable(X,R,Z), unseen(E), Y != Z.
influx(Y,R,E) :- high_in(Y,R), current(E,X,R,Y).
spread(X,R,E) :- high_out(X,R), current(E,X,R,Y).
gap(X,R,C) :- stable(X,R,Y), missing(C,X,R,Y).
unmet(X,R,C) :- expected(F,X,R,Y), elapsed(C,F), unfilled(C,F).
shared(X,Y,R,Z,E,F) :- small_in(Z,R), current(E,X,R,Z), current(F,Y,R,Z), X != Y, X != Z, Y != Z.
hint(X,Y,R,S,Z,U,E,F,G,H) :- shared(X,Y,R,Z,E,F), shared(X,Y,S,U,G,H), R != S, Z != U, X != U, Y != U.
lead(X,"conflict",R,E) :- clash(X,R,E,F).
lead(X,"constraint",R,E) :- violation(X,R,E,F).
lead(X,"change",R,E) :- deviation(X,R,E).
lead(X,"volume",R,E) :- influx(X,R,E).
lead(X,"volume",R,E) :- spread(X,R,E).
lead(X,"absence",R,C) :- gap(X,R,C).
lead(X,"absence",R,C) :- unmet(X,R,C).
candidate(X,A,R,E,B,S,F) :- lead(X,A,R,E), lead(X,B,S,F), A != B, R != S, E != F.
bridge(X,Y,T,A,R,E,B,S,F) :- bond(X,T,Y), lead(X,A,R,E), lead(Y,B,S,F), A != B, R != S, R != T, S != T, E != F.
