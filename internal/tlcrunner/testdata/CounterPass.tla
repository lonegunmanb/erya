---- MODULE CounterPass ----
EXTENDS Naturals
VARIABLE count
vars == <<count>>
Init == count = 0
Next ==
    \/ count < 3 /\ count' = count + 1
    \/ count > 0 /\ count' = count - 1
Spec == Init /\ [][Next]_vars
CountInRange == count >= 0 /\ count <= 3
Bounded == [](count <= 3)
====
