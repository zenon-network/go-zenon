import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 15 Phase 0 laws in test/bend/arith_abi/LAWS.bend.
# Zero @unsafe, zero ?TODO, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators
# =============================================================================

law eq_dup:
  for -A: Type
  for -a: A
  for -b: A
  for  e: {a == b : A}
  {a == b : A} & {a == b : A}

def eq_dup(A, a, b, e):
  %e : {a == _ : A} & {a == _ : A}
  ({==}, {==})

law bool_and_split:
  for a: Bool
  for b: Bool
  for h: {Bool.and(a, b) == True{} : Bool}
  {a == True{} : Bool} & {b == True{} : Bool}

def bool_and_split(a, b, h):
  match a:
    case True{}:
      ({==}, h)
    case False{}:
      Arith.absurd({False{} == True{} : Bool} & {b == True{} : Bool}, Arith.bool_false_ne_true(h))

law u4_cong:
  for -a0: Nat
  for -a1: Nat
  for -a2: Nat
  for -a3: Nat
  for -b0: Nat
  for -b1: Nat
  for -b2: Nat
  for -b3: Nat
  for e0: {a0 == b0 : Nat}
  for e1: {a1 == b1 : Nat}
  for e2: {a2 == b2 : Nat}
  for e3: {a3 == b3 : Nat}
  {M.U4{a0, a1, a2, a3} == M.U4{b0, b1, b2, b3} : M.U256}

def u4_cong(a0, a1, a2, a3, b0, b1, b2, b3, e0, e1, e2, e3):
  %e0 : {M.U4{a0, a1, a2, a3} == M.U4{_, b1, b2, b3} : M.U256}
  %e1 : {M.U4{a0, a1, a2, a3} == M.U4{a0, _, b2, b3} : M.U256}
  %e2 : {M.U4{a0, a1, a2, a3} == M.U4{a0, a1, _, b3} : M.U256}
  %e3 : {M.U4{a0, a1, a2, a3} == M.U4{a0, a1, a2, _} : M.U256}
  {==}

law sub_out_cong:
  for -a: M.U256
  for -b: M.U256
  for -x: Nat
  for -y: Nat
  for ev: {a == b : M.U256}
  for eb: {x == y : Nat}
  {M.SubOut{a, x} == M.SubOut{b, y} : M.SubRes}

def sub_out_cong(a, b, x, y, ev, eb):
  %ev : {M.SubOut{a, x} == M.SubOut{_, y} : M.SubRes}
  %eb : {M.SubOut{a, x} == M.SubOut{a, _} : M.SubRes}
  {==}

law add_out_cong:
  for -a: M.U256
  for -b: M.U256
  for -x: Nat
  for -y: Nat
  for ev: {a == b : M.U256}
  for ec: {x == y : Nat}
  {M.AddOut{a, x} == M.AddOut{b, y} : M.AddRes}

def add_out_cong(a, b, x, y, ev, ec):
  %ev : {M.AddOut{a, x} == M.AddOut{_, y} : M.AddRes}
  %ec : {M.AddOut{a, x} == M.AddOut{a, _} : M.AddRes}
  {==}

law nat_sub_le_self:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(Nat.sub(a, b), a) == True{} : Bool}

def nat_sub_le_self(a, b):
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.nat_le_refl(1n+ap)
    case 1n+ap 1n+bp:
      Arith.nat_le_trans(Nat.sub(ap, bp), ap, 1n+ap,
        nat_sub_le_self(ap, bp),
        Arith.nat_lt_implies_le(ap, 1n+ap, Arith.nat_lt_succ_self(ap)))

law nat_sub_add_lt_bm:
  for  a: Nat
  for  sub: Nat
  for +bm: Nat
  for hlt: {Nat.is_lt(a, sub) == True{} : Bool}
  {Nat.is_le(Nat.sub(Nat.add(a, 1n+bm), sub), bm) == True{} : Bool}

def nat_sub_add_lt_bm(a, sub, bm, hlt):
  match a sub:
    case 0n 0n:
      Arith.absurd({Nat.is_le(Nat.sub(1n+bm, 0n), bm) == True{} : Bool}, Arith.bool_false_ne_true(hlt))
    case 0n 1n+sp:
      nat_sub_le_self(bm, sp)
    case 1n+ap 0n:
      Arith.absurd({Nat.is_le(Nat.sub(1n+Nat.add(ap, 1n+bm), 0n), bm) == True{} : Bool}, Arith.bool_false_ne_true(hlt))
    case 1n+ap 1n+sp:
      nat_sub_add_lt_bm(ap, sp, bm, hlt)

law list_append_nil:
  for xs: List<&2, Nat>
  {List.append(&2, Nat, xs, Nil{}) == xs : List<&2, Nat>}

def list_append_nil(xs):
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      Equal.cong(List<&2, Nat>, List<&2, Nat>, r => h <> r, List.append(&2, Nat, t, Nil{}), t, list_append_nil(t))

law list_append_assoc:
  for xs: List<&2, Nat>
  for ys: List<&2, Nat>
  for zs: List<&2, Nat>
  {List.append(&2, Nat, List.append(&2, Nat, xs, ys), zs) ==
   List.append(&2, Nat, xs, List.append(&2, Nat, ys, zs)) : List<&2, Nat>}

def list_append_assoc(xs, ys, zs):
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      Equal.cong(List<&2, Nat>, List<&2, Nat>, r => h <> r,
        List.append(&2, Nat, List.append(&2, Nat, t, ys), zs),
        List.append(&2, Nat, t, List.append(&2, Nat, ys, zs)),
        list_append_assoc(t, ys, zs))

law list_rev_go_app:
  for +xs: List<&2, Nat>
  for +acc: List<&2, Nat>
  {List.reverse.go(&2, Nat, xs, acc) ==
   List.append(&2, Nat, List.reverse(&2, Nat, xs), acc) : List<&2, Nat>}

def list_rev_go_app(xs, acc):
  match xs:
    case Nil{}:
      {==}
    case +h <> t:
      e1 = list_rev_go_app(t, h <> acc)
      e2 = Equal.cong(List<&2, Nat>, List<&2, Nat>, r => List.append(&2, Nat, r, acc),
             List.reverse.go(&2, Nat, t, [h]),
             List.append(&2, Nat, List.reverse(&2, Nat, t), [h]),
             list_rev_go_app(t, [h]))
      e3 = list_append_assoc(List.reverse(&2, Nat, t), [h], acc)
      Equal.trans(List<&2, Nat>,
        List.reverse.go(&2, Nat, t, h <> acc),
        List.append(&2, Nat, List.reverse(&2, Nat, t), h <> acc),
        List.append(&2, Nat, List.reverse.go(&2, Nat, t, [h]), acc),
        e1,
        Equal.trans(List<&2, Nat>,
          List.append(&2, Nat, List.reverse(&2, Nat, t), h <> acc),
          List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), acc),
          List.append(&2, Nat, List.reverse.go(&2, Nat, t, [h]), acc),
          Equal.sym(List<&2, Nat>,
            List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), acc),
            List.append(&2, Nat, List.reverse(&2, Nat, t), h <> acc), e3),
          Equal.sym(List<&2, Nat>,
            List.append(&2, Nat, List.reverse.go(&2, Nat, t, [h]), acc),
            List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), acc), e2)))

law list_rev_app:
  for +xs: List<&2, Nat>
  for +ys: List<&2, Nat>
  {List.reverse(&2, Nat, List.append(&2, Nat, xs, ys)) ==
   List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse(&2, Nat, xs)) : List<&2, Nat>}

def list_rev_app(xs, ys):
  match xs:
    case Nil{}:
      Equal.sym(List<&2, Nat>, List.append(&2, Nat, List.reverse(&2, Nat, ys), Nil{}), List.reverse(&2, Nat, ys),
        list_append_nil(List.reverse(&2, Nat, ys)))
    case +h <> t:
      e1 = list_rev_go_app(List.append(&2, Nat, t, ys), [h])
      e2 = Equal.cong(List<&2, Nat>, List<&2, Nat>, r => List.append(&2, Nat, r, [h]),
             List.reverse(&2, Nat, List.append(&2, Nat, t, ys)),
             List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse(&2, Nat, t)),
             list_rev_app(t, ys))
      e3 = list_append_assoc(List.reverse(&2, Nat, ys), List.reverse(&2, Nat, t), [h])
      e4 = Equal.cong(List<&2, Nat>, List<&2, Nat>, r => List.append(&2, Nat, List.reverse(&2, Nat, ys), r),
             List.append(&2, Nat, List.reverse(&2, Nat, t), [h]),
             List.reverse.go(&2, Nat, t, [h]),
             Equal.sym(List<&2, Nat>, List.reverse.go(&2, Nat, t, [h]), List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), list_rev_go_app(t, [h])))
      Equal.trans(List<&2, Nat>,
        List.reverse.go(&2, Nat, List.append(&2, Nat, t, ys), [h]),
        List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse(&2, Nat, t)), [h]),
        List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse.go(&2, Nat, t, [h])),
        Equal.trans(List<&2, Nat>,
          List.reverse.go(&2, Nat, List.append(&2, Nat, t, ys), [h]),
          List.append(&2, Nat, List.reverse(&2, Nat, List.append(&2, Nat, t, ys)), [h]),
          List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse(&2, Nat, t)), [h]),
          e1, e2),
        Equal.trans(List<&2, Nat>,
          List.append(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse(&2, Nat, t)), [h]),
          List.append(&2, Nat, List.reverse(&2, Nat, ys), List.append(&2, Nat, List.reverse(&2, Nat, t), [h])),
          List.append(&2, Nat, List.reverse(&2, Nat, ys), List.reverse.go(&2, Nat, t, [h])),
          e3, e4))

law list_rev_rev:
  for +xs: List<&2, Nat>
  {List.reverse(&2, Nat, List.reverse(&2, Nat, xs)) == xs : List<&2, Nat>}

def list_rev_rev(xs):
  match xs:
    case Nil{}:
      {==}
    case +h <> t:
      e1 = Equal.cong(List<&2, Nat>, List<&2, Nat>, r => List.reverse(&2, Nat, r),
             List.reverse.go(&2, Nat, t, [h]),
             List.append(&2, Nat, List.reverse(&2, Nat, t), [h]),
             list_rev_go_app(t, [h]))
      e2 = list_rev_app(List.reverse(&2, Nat, t), [h])
      e3 = Equal.cong(List<&2, Nat>, List<&2, Nat>, r => h <> r, List.reverse(&2, Nat, List.reverse(&2, Nat, t)), t, list_rev_rev(t))
      Equal.trans(List<&2, Nat>,
        List.reverse(&2, Nat, List.reverse.go(&2, Nat, t, [h])),
        h <> List.reverse(&2, Nat, List.reverse(&2, Nat, t)),
        h <> t,
        Equal.trans(List<&2, Nat>,
          List.reverse(&2, Nat, List.reverse.go(&2, Nat, t, [h])),
          List.reverse(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, t), [h])),
          h <> List.reverse(&2, Nat, List.reverse(&2, Nat, t)),
          e1, e2),
        e3)

law list_length_app:
  for xs: List<&2, Nat>
  for ys: List<&2, Nat>
  {List.length(&2, Nat, List.append(&2, Nat, xs, ys)) ==
   Nat.add(List.length(&2, Nat, xs), List.length(&2, Nat, ys)) : Nat}

def list_length_app(xs, ys):
  match xs:
    case Nil{}:
      {==}
    case _ <> t:
      Equal.cong(Nat, Nat, v => 1n+v,
        List.length(&2, Nat, List.append(&2, Nat, t, ys)),
        Nat.add(List.length(&2, Nat, t), List.length(&2, Nat, ys)),
        list_length_app(t, ys))

law list_length_rev:
  for +xs: List<&2, Nat>
  {List.length(&2, Nat, List.reverse(&2, Nat, xs)) == List.length(&2, Nat, xs) : Nat}

def list_length_rev(xs):
  match xs:
    case Nil{}:
      {==}
    case +h <> t:
      e1 = Equal.cong(List<&2, Nat>, Nat, r => List.length(&2, Nat, r),
             List.reverse.go(&2, Nat, t, [h]),
             List.append(&2, Nat, List.reverse(&2, Nat, t), [h]),
             list_rev_go_app(t, [h]))
      e2 = list_length_app(List.reverse(&2, Nat, t), [h])
      e3 = Equal.cong(Nat, Nat, v => Nat.add(v, 1n), List.length(&2, Nat, List.reverse(&2, Nat, t)), List.length(&2, Nat, t), list_length_rev(t))
      e4 = Arith.add_comm(List.length(&2, Nat, t), 1n)
      Equal.trans(Nat,
        List.length(&2, Nat, List.reverse.go(&2, Nat, t, [h])),
        Nat.add(List.length(&2, Nat, t), 1n),
        1n+List.length(&2, Nat, t),
        Equal.trans(Nat,
          List.length(&2, Nat, List.reverse.go(&2, Nat, t, [h])),
          Nat.add(List.length(&2, Nat, List.reverse(&2, Nat, t)), 1n),
          Nat.add(List.length(&2, Nat, t), 1n),
          Equal.trans(Nat,
            List.length(&2, Nat, List.reverse.go(&2, Nat, t, [h])),
            List.length(&2, Nat, List.append(&2, Nat, List.reverse(&2, Nat, t), [h])),
            Nat.add(List.length(&2, Nat, List.reverse(&2, Nat, t)), 1n), e1, e2),
          e3),
        e4)

# =============================================================================
# Section 1: Laws 1 & 2 — Euclidean DivMod & FloorDiv vs TruncDiv
# =============================================================================

def Laws.divmod_euclid_exact(a, bp):
  (Arith.divmod_euclid(a, bp), Arith.divmod_rem_lt(a, bp))

law trunc_vs_floor_neg_go:
  for +p: Nat
  for +bp: Nat
  for +rem: Nat
  for hr: {Nat.mod(1n+p, 1n+bp) == rem : Nat}
  {M.model_floor_div(Arith.Neg{p}, 1n+bp) == M.expected_neg_floor_from_trunc_go(p, bp, rem) : Arith.Int}

def trunc_vs_floor_neg_go(p, bp, rem, hr):
  match rem:
    case 0n:
      Arith.floor_vs_trunc_neg_divisible(p, bp, hr)
    case 1n+rp:
      Arith.floor_vs_trunc_neg_indivisible(p, bp, rp, hr)

def Laws.trunc_vs_floor_negative_exact(p, bp):
  trunc_vs_floor_neg_go(p, bp, Nat.mod(1n+p, 1n+bp), {==})

# =============================================================================
# Section 2: Laws 3 & 4 — Multi-Limb U256 Addition & Subtraction
# =============================================================================

law horner4_tail:
  for +b: Nat
  for +l0: Nat
  for +l1: Nat
  for +l2: Nat
  for +l3: Nat
  for +hi: Nat
  {Nat.add(l0, Nat.mul(b, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))))))))
   == Nat.add(M.u256_val(b, M.U4{l0, l1, l2, l3}), Nat.mul(M.u256_radix4(b), hi)) : Nat}

def horner4_tail(b, l0, l1, l2, l3, hi):
  e3 = Arith.mul_add_distr_l(b, l3, Nat.mul(b, hi))
  e2a = Equal.sym(Nat, Nat.add(Nat.add(l2, Nat.mul(b, l3)), Nat.mul(b, Nat.mul(b, hi))),
          Nat.add(l2, Nat.add(Nat.mul(b, l3), Nat.mul(b, Nat.mul(b, hi)))),
          Arith.add_assoc(l2, Nat.mul(b, l3), Nat.mul(b, Nat.mul(b, hi))))
  +v2 = Nat.add(l2, Nat.mul(b, l3))
  +b2 = Nat.mul(b, b)
  e2b = Equal.trans(Nat, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))),
          Nat.add(l2, Nat.add(Nat.mul(b, l3), Nat.mul(b, Nat.mul(b, hi)))),
          Nat.add(v2, Nat.mul(b, Nat.mul(b, hi))),
          Equal.cong(Nat, Nat, x => Nat.add(l2, x), Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))), Nat.add(Nat.mul(b, l3), Nat.mul(b, Nat.mul(b, hi))), e3),
          e2a)
  e1_mul = Arith.mul_add_distr_l(b, v2, Nat.mul(b, Nat.mul(b, hi)))
  e1_in = Equal.trans(Nat,
            Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))))),
            Nat.mul(b, Nat.add(v2, Nat.mul(b, Nat.mul(b, hi)))),
            Nat.add(Nat.mul(b, v2), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))),
            Equal.cong(Nat, Nat, x => Nat.mul(b, x), Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))), Nat.add(v2, Nat.mul(b, Nat.mul(b, hi))), e2b),
            e1_mul)
  +v1 = Nat.add(l1, Nat.mul(b, v2))
  e1a = Equal.sym(Nat, Nat.add(v1, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))),
          Nat.add(l1, Nat.add(Nat.mul(b, v2), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
          Arith.add_assoc(l1, Nat.mul(b, v2), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))))
  e1b = Equal.trans(Nat,
          Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))))),
          Nat.add(l1, Nat.add(Nat.mul(b, v2), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
          Nat.add(v1, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))),
          Equal.cong(Nat, Nat, x => Nat.add(l1, x), Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))))), Nat.add(Nat.mul(b, v2), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))), e1_in),
          e1a)
  e0_mul = Arith.mul_add_distr_l(b, v1, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))
  e0_in = Equal.trans(Nat,
            Nat.mul(b, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))))))),
            Nat.mul(b, Nat.add(v1, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
            Nat.add(Nat.mul(b, v1), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
            Equal.cong(Nat, Nat, x => Nat.mul(b, x), Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))))), Nat.add(v1, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))), e1b),
            e0_mul)
  +v0 = Nat.add(l0, Nat.mul(b, v1))
  e0a = Equal.sym(Nat, Nat.add(v0, Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
          Nat.add(l0, Nat.add(Nat.mul(b, v1), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))))),
          Arith.add_assoc(l0, Nat.mul(b, v1), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))))
  e0b = Equal.trans(Nat,
          Nat.add(l0, Nat.mul(b, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))))))),
          Nat.add(l0, Nat.add(Nat.mul(b, v1), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))))),
          Nat.add(v0, Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
          Equal.cong(Nat, Nat, x => Nat.add(l0, x), Nat.mul(b, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi))))))), Nat.add(Nat.mul(b, v1), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))), e0_in),
          e0a)
  er1 = Equal.sym(Nat, Nat.mul(b2, hi), Nat.mul(b, Nat.mul(b, hi)), Arith.mul_assoc(b, b, hi))
  er2 = Equal.trans(Nat, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))), Nat.mul(b, Nat.mul(b2, hi)), Nat.mul(Nat.mul(b, b2), hi),
          Equal.cong(Nat, Nat, x => Nat.mul(b, x), Nat.mul(b, Nat.mul(b, hi)), Nat.mul(b2, hi), er1),
          Equal.sym(Nat, Nat.mul(Nat.mul(b, b2), hi), Nat.mul(b, Nat.mul(b2, hi)), Arith.mul_assoc(b, b2, hi)))
  er3 = Equal.trans(Nat, Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))), Nat.mul(b, Nat.mul(Nat.mul(b, b2), hi)), Nat.mul(Nat.mul(b, Nat.mul(b, b2)), hi),
          Equal.cong(Nat, Nat, x => Nat.mul(b, x), Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))), Nat.mul(Nat.mul(b, b2), hi), er2),
          Equal.sym(Nat, Nat.mul(Nat.mul(b, Nat.mul(b, b2)), hi), Nat.mul(b, Nat.mul(Nat.mul(b, b2), hi)), Arith.mul_assoc(b, Nat.mul(b, b2), hi)))
  Equal.trans(Nat,
    Nat.add(l0, Nat.mul(b, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, Nat.add(l3, Nat.mul(b, hi)))))))),
    Nat.add(v0, Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi))))),
    Nat.add(v0, Nat.mul(M.u256_radix4(b), hi)),
    e0b,
    Equal.cong(Nat, Nat, x => Nat.add(v0, x), Nat.mul(b, Nat.mul(b, Nat.mul(b, Nat.mul(b, hi)))), Nat.mul(M.u256_radix4(b), hi), er3))

law u256_valid_unpack_3:
  for +b: Nat
  for +l1: Nat
  for +l2: Nat
  for +l3: Nat
  for h: {Bool.and(Nat.is_lt(l1, b), Bool.and(Nat.is_lt(l2, b), Nat.is_lt(l3, b))) == True{} : Bool}
  {Nat.is_lt(l1, b) == True{} : Bool}
  & ({Nat.is_lt(l2, b) == True{} : Bool} & {Nat.is_lt(l3, b) == True{} : Bool})

def u256_valid_unpack_3_go(
  +b: Nat, +l1: Nat, +l2: Nat, +l3: Nat,
  p: {Nat.is_lt(l1, b) == True{} : Bool} & {Bool.and(Nat.is_lt(l2, b), Nat.is_lt(l3, b)) == True{} : Bool}
) -> {Nat.is_lt(l1, b) == True{} : Bool} & ({Nat.is_lt(l2, b) == True{} : Bool} & {Nat.is_lt(l3, b) == True{} : Bool}):
  (h1, h23) = p
  (h1, bool_and_split(Nat.is_lt(l2, b), Nat.is_lt(l3, b), h23))

def u256_valid_unpack_3(b, l1, l2, l3, h):
  u256_valid_unpack_3_go(b, l1, l2, l3, bool_and_split(Nat.is_lt(l1, b), Bool.and(Nat.is_lt(l2, b), Nat.is_lt(l3, b)), h))

law u256_valid_unpack:
  for +b: Nat
  for +l0: Nat
  for +l1: Nat
  for +l2: Nat
  for +l3: Nat
  for h: {M.u256_valid(b, M.U4{l0, l1, l2, l3}) == True{} : Bool}
  {Nat.is_lt(l0, b) == True{} : Bool}
  & ({Nat.is_lt(l1, b) == True{} : Bool}
     & ({Nat.is_lt(l2, b) == True{} : Bool} & {Nat.is_lt(l3, b) == True{} : Bool}))

def u256_valid_unpack_go(
  +b: Nat, +l0: Nat, +l1: Nat, +l2: Nat, +l3: Nat,
  p: {Nat.is_lt(l0, b) == True{} : Bool} & {Bool.and(Nat.is_lt(l1, b), Bool.and(Nat.is_lt(l2, b), Nat.is_lt(l3, b))) == True{} : Bool}
) -> {Nat.is_lt(l0, b) == True{} : Bool}
     & ({Nat.is_lt(l1, b) == True{} : Bool}
        & ({Nat.is_lt(l2, b) == True{} : Bool} & {Nat.is_lt(l3, b) == True{} : Bool})):
  (h0, h123) = p
  (h0, u256_valid_unpack_3(b, l1, l2, l3, h123))

def u256_valid_unpack(b, l0, l1, l2, l3, h):
  u256_valid_unpack_go(b, l0, l1, l2, l3,
    bool_and_split(Nat.is_lt(l0, b), Bool.and(Nat.is_lt(l1, b), Bool.and(Nat.is_lt(l2, b), Nat.is_lt(l3, b))), h))

law u256_val_lt_radix4:
  for +bm: Nat
  for +x: M.U256
  for hx: {M.u256_valid(1n+bm, x) == True{} : Bool}
  {Nat.is_lt(M.u256_val(1n+bm, x), M.u256_radix4(1n+bm)) == True{} : Bool}

def u256_val_lt_radix4_go(
  +bm: Nat, +l0: Nat, +l1: Nat, +l2: Nat, +l3: Nat,
  hs: {Nat.is_lt(l0, 1n+bm) == True{} : Bool}
      & ({Nat.is_lt(l1, 1n+bm) == True{} : Bool}
         & ({Nat.is_lt(l2, 1n+bm) == True{} : Bool} & {Nat.is_lt(l3, 1n+bm) == True{} : Bool}))
) -> {Nat.is_lt(M.u256_val(1n+bm, M.U4{l0, l1, l2, l3}), M.u256_radix4(1n+bm)) == True{} : Bool}:
  (h0, (h1, (h2, h3))) = hs
  +b = {1n+bm : Nat}
  hv2 = Arith.nat_horner_lt(l2, l3, bm, b, h2, h3)
  hv1 = Arith.nat_horner_lt(l1, Nat.add(l2, Nat.mul(b, l3)), bm, Nat.mul(b, b), h1, hv2)
  Arith.nat_horner_lt(l0, Nat.add(l1, Nat.mul(b, Nat.add(l2, Nat.mul(b, l3)))), bm, Nat.mul(b, Nat.mul(b, b)), h0, hv1)

def u256_val_lt_radix4(bm, x, hx):
  match x:
    case M.U4{+l0, +l1, +l2, +l3}:
      u256_val_lt_radix4_go(bm, l0, l1, l2, l3, u256_valid_unpack(1n+bm, l0, l1, l2, l3, hx))

law horner_pair_lift:
  for -d1: Nat
  for -d2: Nat
  for -r1p: Nat
  for -r2p: Nat
  for p: {d1 == d2 : Nat} & {r1p == r2p : Nat}
  {d1 == d2 : Nat} & {1n+r1p == 1n+r2p : Nat}

def horner_pair_lift(d1, d2, r1p, r2p, p):
  (ed, er) = p
  (ed, Equal.cong(Nat, Nat, v => 1n+v, r1p, r2p, er))

law euclid_step_both:
  for +r1: Nat
  for +r2: Nat
  for +bm: Nat
  for +d1: Nat
  for +d2: Nat
  for hd1: {Nat.is_lt(d1, 1n+bm) == True{} : Bool}
  for hd2: {Nat.is_lt(d2, 1n+bm) == True{} : Bool}
  for eq: {Nat.add(Nat.mul(r1, 1n+bm), d1) == Nat.add(Nat.mul(r2, 1n+bm), d2) : Nat}
  {d1 == d2 : Nat} & {r1 == r2 : Nat}

def euclid_step_both(r1, r2, bm, d1, d2, hd1, hd2, eq):
  match r1 r2:
    case 0n 0n:
      (eq, {==})
    case 0n 1n+r2p:
      Arith.absurd({d1 == d2 : Nat} & {0n == 1n+r2p : Nat}, Arith.euclid_not_zero_succ(d1, r2p, d2, bm, eq, hd1))
    case 1n+r1p 0n:
      Arith.absurd({d1 == d2 : Nat} & {1n+r1p == 0n : Nat},
        Arith.euclid_not_zero_succ(d2, r1p, d1, bm,
          Equal.sym(Nat, Nat.add(Nat.mul(1n+r1p, 1n+bm), d1), d2, eq), hd2))
    case 1n+r1p 1n+r2p:
      e_l = Arith.add_assoc(1n+bm, Nat.mul(r1p, 1n+bm), d1)
      e_r = Arith.add_assoc(1n+bm, Nat.mul(r2p, 1n+bm), d2)
      e_mid = Equal.trans(Nat,
        Nat.add(1n+bm, Nat.add(Nat.mul(r1p, 1n+bm), d1)),
        Nat.add(Nat.add(1n+bm, Nat.mul(r1p, 1n+bm)), d1),
        Nat.add(Nat.add(1n+bm, Nat.mul(r2p, 1n+bm)), d2),
        Equal.sym(Nat, Nat.add(Nat.add(1n+bm, Nat.mul(r1p, 1n+bm)), d1), Nat.add(1n+bm, Nat.add(Nat.mul(r1p, 1n+bm), d1)), e_l),
        eq)
      e_both = Equal.trans(Nat,
        Nat.add(1n+bm, Nat.add(Nat.mul(r1p, 1n+bm), d1)),
        Nat.add(Nat.add(1n+bm, Nat.mul(r2p, 1n+bm)), d2),
        Nat.add(1n+bm, Nat.add(Nat.mul(r2p, 1n+bm), d2)),
        e_mid, e_r)
      e_sub = Arith.add_cancel_l(1n+bm, Nat.add(Nat.mul(r1p, 1n+bm), d1), Nat.add(Nat.mul(r2p, 1n+bm), d2), e_both)
      horner_pair_lift(d1, d2, r1p, r2p, euclid_step_both(r1p, r2p, bm, d1, d2, hd1, hd2, e_sub))

law horner_step_both:
  for +bm: Nat
  for +d1: Nat
  for +r1: Nat
  for +d2: Nat
  for +r2: Nat
  for hd1: {Nat.is_lt(d1, 1n+bm) == True{} : Bool}
  for hd2: {Nat.is_lt(d2, 1n+bm) == True{} : Bool}
  for eq: {Nat.add(d1, Nat.mul(1n+bm, r1)) == Nat.add(d2, Nat.mul(1n+bm, r2)) : Nat}
  {d1 == d2 : Nat} & {r1 == r2 : Nat}

def horner_step_both(bm, d1, r1, d2, r2, hd1, hd2, eq):
  +b = {1n+bm : Nat}
  e_l = Equal.trans(Nat, Nat.add(Nat.mul(r1, b), d1), Nat.add(Nat.mul(b, r1), d1), Nat.add(d1, Nat.mul(b, r1)),
          Equal.cong(Nat, Nat, v => Nat.add(v, d1), Nat.mul(r1, b), Nat.mul(b, r1), Arith.mul_comm(r1, b)),
          Arith.add_comm(Nat.mul(b, r1), d1))
  e_r = Equal.trans(Nat, Nat.add(d2, Nat.mul(b, r2)), Nat.add(Nat.mul(b, r2), d2), Nat.add(Nat.mul(r2, b), d2),
          Arith.add_comm(d2, Nat.mul(b, r2)),
          Equal.cong(Nat, Nat, v => Nat.add(v, d2), Nat.mul(b, r2), Nat.mul(r2, b), Arith.mul_comm(b, r2)))
  eq_euc = Equal.trans(Nat, Nat.add(Nat.mul(r1, b), d1), Nat.add(d2, Nat.mul(b, r2)), Nat.add(Nat.mul(r2, b), d2),
             Equal.trans(Nat, Nat.add(Nat.mul(r1, b), d1), Nat.add(d1, Nat.mul(b, r1)), Nat.add(d2, Nat.mul(b, r2)), e_l, eq),
             e_r)
  euclid_step_both(r1, r2, bm, d1, d2, hd1, hd2, eq_euc)

def u256_val_inj_s3(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  e0: {a0 == b0 : Nat}, e1: {a1 == b1 : Nat},
  p23: {a2 == b2 : Nat} & {a3 == b3 : Nat}
) -> {M.U4{a0, a1, a2, a3} == M.U4{b0, b1, b2, b3} : M.U256}:
  (e2, e3) = p23
  u4_cong(a0, a1, a2, a3, b0, b1, b2, b3, e0, e1, e2, e3)

def u256_val_inj_s2(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool},
  hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool},
  e0: {a0 == b0 : Nat},
  p1: {a1 == b1 : Nat} & {Nat.add(a2, Nat.mul(1n+bm, a3)) == Nat.add(b2, Nat.mul(1n+bm, b3)) : Nat}
) -> {M.U4{a0, a1, a2, a3} == M.U4{b0, b1, b2, b3} : M.U256}:
  (e1, eq23) = p1
  u256_val_inj_s3(a0, a1, a2, a3, b0, b1, b2, b3, e0, e1,
    horner_step_both(bm, a2, a3, b2, b3, ha2, hb2, eq23))

def u256_val_inj_s1(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha1: {Nat.is_lt(a1, 1n+bm) == True{} : Bool},
  ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool},
  hb1: {Nat.is_lt(b1, 1n+bm) == True{} : Bool},
  hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool},
  p0: {a0 == b0 : Nat}
      & {Nat.add(a1, Nat.mul(1n+bm, Nat.add(a2, Nat.mul(1n+bm, a3))))
         == Nat.add(b1, Nat.mul(1n+bm, Nat.add(b2, Nat.mul(1n+bm, b3)))) : Nat}
) -> {M.U4{a0, a1, a2, a3} == M.U4{b0, b1, b2, b3} : M.U256}:
  (e0, eq123) = p0
  u256_val_inj_s2(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha2, hb2, e0,
    horner_step_both(bm, a1, Nat.add(a2, Nat.mul(1n+bm, a3)), b1, Nat.add(b2, Nat.mul(1n+bm, b3)), ha1, hb1, eq123))

def u256_val_inj_go(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  has: {Nat.is_lt(a0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(a1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(a2, 1n+bm) == True{} : Bool} & {Nat.is_lt(a3, 1n+bm) == True{} : Bool})),
  hbs: {Nat.is_lt(b0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(b1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(b2, 1n+bm) == True{} : Bool} & {Nat.is_lt(b3, 1n+bm) == True{} : Bool})),
  eq: {M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}) == M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}) : Nat}
) -> {M.U4{a0, a1, a2, a3} == M.U4{b0, b1, b2, b3} : M.U256}:
  (ha0, (ha1, (ha2, _))) = has
  (hb0, (hb1, (hb2, _))) = hbs
  +b = {1n+bm : Nat}
  u256_val_inj_s1(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha1, ha2, hb1, hb2,
    horner_step_both(bm,
      a0, Nat.add(a1, Nat.mul(b, Nat.add(a2, Nat.mul(b, a3)))),
      b0, Nat.add(b1, Nat.mul(b, Nat.add(b2, Nat.mul(b, b3)))),
      ha0, hb0, eq))

law u256_val_inj:
  for +bm: Nat
  for +x: M.U256
  for +y: M.U256
  for hx: {M.u256_valid(1n+bm, x) == True{} : Bool}
  for hy: {M.u256_valid(1n+bm, y) == True{} : Bool}
  for eq: {M.u256_val(1n+bm, x) == M.u256_val(1n+bm, y) : Nat}
  {x == y : M.U256}

def u256_val_inj(bm, x, y, hx, hy, eq):
  match x y:
    case M.U4{+a0, +a1, +a2, +a3} M.U4{+b0, +b1, +b2, +b3}:
      u256_val_inj_go(bm, a0, a1, a2, a3, b0, b1, b2, b3,
        u256_valid_unpack(1n+bm, a0, a1, a2, a3, hx),
        u256_valid_unpack(1n+bm, b0, b1, b2, b3, hy), eq)

# Single-limb addition spec
law add_limb_overflow_pair:
  for +bm: Nat
  for +d: Nat
  for +s: Nat
  for e: {Nat.add(1n+bm, d) == s : Nat}
  {Nat.is_le(s, Nat.add(bm, 1n+bm)) == True{} : Bool} ->
  {Nat.add(d, Nat.mul(1n+bm, 1n)) == s : Nat} & {Nat.is_lt(d, 1n+bm) == True{} : Bool}

def add_limb_overflow_pair(bm, d, s, e):
  %e : {Nat.is_le(_, Nat.add(bm, 1n+bm)) == True{} : Bool} -> {Nat.add(d, Nat.mul(1n+bm, 1n)) == _ : Nat} & {Nat.is_lt(d, 1n+bm) == True{} : Bool}
  h_up =>
    eq_val = Equal.trans(Nat, Nat.add(d, Nat.mul(1n+bm, 1n)), Nat.add(d, 1n+bm), Nat.add(1n+bm, d),
               Equal.cong(Nat, Nat, v => Nat.add(d, v), Nat.mul(1n+bm, 1n), 1n+bm, Arith.mul_one_r(1n+bm)),
               Arith.add_comm(d, 1n+bm))
    h_le_comm = Equal.trans(Bool,
                  Nat.is_le(Nat.add(1n+bm, d), Nat.add(1n+bm, bm)),
                  Nat.is_le(Nat.add(1n+bm, d), Nat.add(bm, 1n+bm)),
                  True{},
                  Equal.cong(Nat, Bool, v => Nat.is_le(Nat.add(1n+bm, d), v), Nat.add(1n+bm, bm), Nat.add(bm, 1n+bm), Arith.add_comm(1n+bm, bm)),
                  h_up)
    h_d_le_bm = Arith.nat_add_le_cancel_l(1n+bm, d, bm, h_le_comm)
    h_d_lt = Equal.trans(Bool, Nat.is_lt(d, 1n+bm), Nat.is_le(d, bm), True{}, Arith.nat_lt_succ_le(d, bm), h_d_le_bm)
    (eq_val, h_d_lt)

def add_limb_spec_go_false_pack(
  +bm: Nat, +s: Nat,
  p: {Nat.add(Nat.sub(s, 1n+bm), Nat.mul(1n+bm, 1n)) == s : Nat} & {Nat.is_lt(Nat.sub(s, 1n+bm), 1n+bm) == True{} : Bool}
) -> {Nat.add(Nat.sub(s, 1n+bm), Nat.mul(1n+bm, 1n)) == s : Nat}
     & ({Nat.is_lt(Nat.sub(s, 1n+bm), 1n+bm) == True{} : Bool} & {Nat.is_le(1n, 1n) == True{} : Bool}):
  (eq_v, h_lt) = p
  (eq_v, (h_lt, {==}))

law add_limb_spec_go:
  for +bm: Nat
  for +s: Nat
  for +fits: Bool
  for h_up: {Nat.is_le(s, Nat.add(bm, 1n+bm)) == True{} : Bool}
  for efits: {Nat.is_lt(s, 1n+bm) == fits : Bool}
  {Nat.add(M.step_digit(M.add_limb_branch(1n+bm, s, fits)),
           Nat.mul(1n+bm, M.step_carry(M.add_limb_branch(1n+bm, s, fits)))) == s : Nat}
  & ({Nat.is_lt(M.step_digit(M.add_limb_branch(1n+bm, s, fits)), 1n+bm) == True{} : Bool}
     & {Nat.is_le(M.step_carry(M.add_limb_branch(1n+bm, s, fits)), 1n) == True{} : Bool})

def add_limb_spec_go(bm, s, fits, h_up, efits):
  match fits:
    case True{}:
      eq_v = Equal.trans(Nat, Nat.add(s, Nat.mul(1n+bm, 0n)), Nat.add(s, 0n), s,
               Equal.cong(Nat, Nat, v => Nat.add(s, v), Nat.mul(1n+bm, 0n), 0n, Arith.mul_zero_r(1n+bm)),
               Arith.add_zero_r(s))
      (eq_v, (efits, {==}))
    case False{}:
      h_base_le = Arith.nat_lt_false_implies_le(s, 1n+bm, efits)
      add_limb_spec_go_false_pack(bm, s,
        add_limb_overflow_pair(bm, Nat.sub(s, 1n+bm), s, Arith.nat_le_add_sub(s, 1n+bm, h_base_le), h_up))

law add_limb_spec:
  for +bm: Nat
  for +a: Nat
  for +b: Nat
  for +cin: Nat
  for ha: {Nat.is_lt(a, 1n+bm) == True{} : Bool}
  for hb: {Nat.is_lt(b, 1n+bm) == True{} : Bool}
  for hc: {Nat.is_le(cin, 1n) == True{} : Bool}
  {Nat.add(M.step_digit(M.add_limb(1n+bm, a, b, cin)),
           Nat.mul(1n+bm, M.step_carry(M.add_limb(1n+bm, a, b, cin)))) == Nat.add(Nat.add(a, b), cin) : Nat}
  & ({Nat.is_lt(M.step_digit(M.add_limb(1n+bm, a, b, cin)), 1n+bm) == True{} : Bool}
     & {Nat.is_le(M.step_carry(M.add_limb(1n+bm, a, b, cin)), 1n) == True{} : Bool})

def add_limb_spec(bm, a, b, cin, ha, hb, hc):
  ha_le = Equal.trans(Bool, Nat.is_le(a, bm), Nat.is_lt(a, 1n+bm), True{},
            Equal.sym(Bool, Nat.is_lt(a, 1n+bm), Nat.is_le(a, bm), Arith.nat_lt_succ_le(a, bm)), ha)
  hb_le = Equal.trans(Bool, Nat.is_le(b, bm), Nat.is_lt(b, 1n+bm), True{},
            Equal.sym(Bool, Nat.is_lt(b, 1n+bm), Nat.is_le(b, bm), Arith.nat_lt_succ_le(b, bm)), hb)
  h_ab = Arith.nat_add_le_compat(a, bm, b, bm, ha_le, hb_le)
  h_abc = Arith.nat_add_le_compat(Nat.add(a, b), Nat.add(bm, bm), cin, 1n, h_ab, hc)
  e_rhs = Equal.trans(Nat, Nat.add(Nat.add(bm, bm), 1n), Nat.add(bm, Nat.add(bm, 1n)), Nat.add(bm, 1n+bm),
            Arith.add_assoc(bm, bm, 1n),
            Equal.cong(Nat, Nat, v => Nat.add(bm, v), Nat.add(bm, 1n), 1n+bm, Arith.add_comm(bm, 1n)))
  h_up = Equal.trans(Bool,
           Nat.is_le(Nat.add(Nat.add(a, b), cin), Nat.add(bm, 1n+bm)),
           Nat.is_le(Nat.add(Nat.add(a, b), cin), Nat.add(Nat.add(bm, bm), 1n)),
           True{},
           Equal.cong(Nat, Bool, v => Nat.is_le(Nat.add(Nat.add(a, b), cin), v), Nat.add(bm, 1n+bm), Nat.add(Nat.add(bm, bm), 1n), Equal.sym(Nat, Nat.add(Nat.add(bm, bm), 1n), Nat.add(bm, 1n+bm), e_rhs)),
           h_abc)
  +s = Nat.add(Nat.add(a, b), cin)
  add_limb_spec_go(bm, s, Nat.is_lt(s, 1n+bm), h_up, {==})

# 4-limb addition Horner step
law add_horner_step:
  for +b: Nat
  for +d: Nat
  for +c: Nat
  for +a: Nat
  for +y: Nat
  for +cin: Nat
  for +rest_s: Nat
  for +rest_a: Nat
  for +rest_y: Nat
  for eq_d: {Nat.add(d, Nat.mul(b, c)) == Nat.add(Nat.add(a, y), cin) : Nat}
  for eq_r: {rest_s == Nat.add(Nat.add(rest_a, rest_y), c) : Nat}
  {Nat.add(d, Nat.mul(b, rest_s)) ==
   Nat.add(Nat.add(Nat.add(a, Nat.mul(b, rest_a)), Nat.add(y, Nat.mul(b, rest_y))), cin) : Nat}

def add_horner_step(b, d, c, a, y, cin, rest_s, rest_a, rest_y, eq_d, eq_r):
  +bra = Nat.mul(b, rest_a)
  +bry = Nat.mul(b, rest_y)
  +bc = Nat.mul(b, c)
  s1 = Equal.cong(Nat, Nat, v => Nat.add(d, Nat.mul(b, v)), rest_s, Nat.add(Nat.add(rest_a, rest_y), c), eq_r)
  s2 = Equal.cong(Nat, Nat, v => Nat.add(d, v),
         Nat.mul(b, Nat.add(Nat.add(rest_a, rest_y), c)),
         Nat.add(Nat.mul(b, Nat.add(rest_a, rest_y)), bc),
         Arith.mul_add_distr_l(b, Nat.add(rest_a, rest_y), c))
  s3 = Equal.cong(Nat, Nat, v => Nat.add(d, Nat.add(v, bc)),
         Nat.mul(b, Nat.add(rest_a, rest_y)), Nat.add(bra, bry),
         Arith.mul_add_distr_l(b, rest_a, rest_y))
  s4 = Equal.cong(Nat, Nat, v => Nat.add(d, v), Nat.add(Nat.add(bra, bry), bc), Nat.add(bc, Nat.add(bra, bry)),
         Arith.add_comm(Nat.add(bra, bry), bc))
  s5 = Equal.sym(Nat, Nat.add(Nat.add(d, bc), Nat.add(bra, bry)), Nat.add(d, Nat.add(bc, Nat.add(bra, bry))),
         Arith.add_assoc(d, bc, Nat.add(bra, bry)))
  s6 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.add(bra, bry)), Nat.add(d, bc), Nat.add(Nat.add(a, y), cin), eq_d)
  t1 = Arith.add_assoc(Nat.add(a, y), cin, Nat.add(bra, bry))
  t2 = Equal.cong(Nat, Nat, v => Nat.add(Nat.add(a, y), v), Nat.add(cin, Nat.add(bra, bry)), Nat.add(Nat.add(bra, bry), cin),
         Arith.add_comm(cin, Nat.add(bra, bry)))
  t3 = Equal.sym(Nat, Nat.add(Nat.add(Nat.add(a, y), Nat.add(bra, bry)), cin), Nat.add(Nat.add(a, y), Nat.add(Nat.add(bra, bry), cin)),
         Arith.add_assoc(Nat.add(a, y), Nat.add(bra, bry), cin))
  u1 = Arith.add_assoc(a, y, Nat.add(bra, bry))
  u2 = Equal.cong(Nat, Nat, v => Nat.add(a, v), Nat.add(y, Nat.add(bra, bry)), Nat.add(Nat.add(y, bra), bry),
         Equal.sym(Nat, Nat.add(Nat.add(y, bra), bry), Nat.add(y, Nat.add(bra, bry)), Arith.add_assoc(y, bra, bry)))
  u3 = Equal.cong(Nat, Nat, v => Nat.add(a, Nat.add(v, bry)), Nat.add(y, bra), Nat.add(bra, y), Arith.add_comm(y, bra))
  u4 = Equal.cong(Nat, Nat, v => Nat.add(a, v), Nat.add(Nat.add(bra, y), bry), Nat.add(bra, Nat.add(y, bry)), Arith.add_assoc(bra, y, bry))
  u5 = Equal.sym(Nat, Nat.add(Nat.add(a, bra), Nat.add(y, bry)), Nat.add(a, Nat.add(bra, Nat.add(y, bry))), Arith.add_assoc(a, bra, Nat.add(y, bry)))
  u15 = Equal.trans(Nat, Nat.add(Nat.add(a, y), Nat.add(bra, bry)), Nat.add(a, Nat.add(Nat.add(bra, y), bry)), Nat.add(Nat.add(a, bra), Nat.add(y, bry)),
          Equal.trans(Nat, Nat.add(Nat.add(a, y), Nat.add(bra, bry)), Nat.add(a, Nat.add(Nat.add(y, bra), bry)), Nat.add(a, Nat.add(Nat.add(bra, y), bry)),
            Equal.trans(Nat, Nat.add(Nat.add(a, y), Nat.add(bra, bry)), Nat.add(a, Nat.add(y, Nat.add(bra, bry))), Nat.add(a, Nat.add(Nat.add(y, bra), bry)), u1, u2), u3),
          Equal.trans(Nat, Nat.add(a, Nat.add(Nat.add(bra, y), bry)), Nat.add(a, Nat.add(bra, Nat.add(y, bry))), Nat.add(Nat.add(a, bra), Nat.add(y, bry)), u4, u5))
  t4 = Equal.cong(Nat, Nat, v => Nat.add(v, cin), Nat.add(Nat.add(a, y), Nat.add(bra, bry)), Nat.add(Nat.add(a, bra), Nat.add(y, bry)), u15)
  s123 = Equal.trans(Nat, Nat.add(d, Nat.mul(b, rest_s)), Nat.add(d, Nat.add(Nat.mul(b, Nat.add(rest_a, rest_y)), bc)), Nat.add(d, Nat.add(Nat.add(bra, bry), bc)),
           Equal.trans(Nat, Nat.add(d, Nat.mul(b, rest_s)), Nat.add(d, Nat.mul(b, Nat.add(Nat.add(rest_a, rest_y), c))), Nat.add(d, Nat.add(Nat.mul(b, Nat.add(rest_a, rest_y)), bc)), s1, s2), s3)
  s456 = Equal.trans(Nat, Nat.add(d, Nat.add(Nat.add(bra, bry), bc)), Nat.add(Nat.add(d, bc), Nat.add(bra, bry)), Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)),
           Equal.trans(Nat, Nat.add(d, Nat.add(Nat.add(bra, bry), bc)), Nat.add(d, Nat.add(bc, Nat.add(bra, bry))), Nat.add(Nat.add(d, bc), Nat.add(bra, bry)), s4, s5), s6)
  t14 = Equal.trans(Nat, Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)), Nat.add(Nat.add(Nat.add(a, y), Nat.add(bra, bry)), cin), Nat.add(Nat.add(Nat.add(a, bra), Nat.add(y, bry)), cin),
          Equal.trans(Nat, Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)), Nat.add(Nat.add(a, y), Nat.add(Nat.add(bra, bry), cin)), Nat.add(Nat.add(Nat.add(a, y), Nat.add(bra, bry)), cin),
            Equal.trans(Nat, Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)), Nat.add(Nat.add(a, y), Nat.add(cin, Nat.add(bra, bry))), Nat.add(Nat.add(a, y), Nat.add(Nat.add(bra, bry), cin)), t1, t2), t3), t4)
  Equal.trans(Nat, Nat.add(d, Nat.mul(b, rest_s)), Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)), Nat.add(Nat.add(Nat.add(a, bra), Nat.add(y, bry)), cin),
    Equal.trans(Nat, Nat.add(d, Nat.mul(b, rest_s)), Nat.add(d, Nat.add(Nat.add(bra, bry), bc)), Nat.add(Nat.add(Nat.add(a, y), cin), Nat.add(bra, bry)), s123, s456), t14)

def u256_add_spec_l3(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  +st0: M.LimbStep, +st1: M.LimbStep, +st2: M.LimbStep, +st3: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.mul(1n+bm, M.step_carry(st0))) == Nat.add(Nat.add(a0, b0), 0n) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  e1: {Nat.add(M.step_digit(st1), Nat.mul(1n+bm, M.step_carry(st1))) == Nat.add(Nat.add(a1, b1), M.step_carry(st0)) : Nat},
  h1: {Nat.is_lt(M.step_digit(st1), 1n+bm) == True{} : Bool},
  e2: {Nat.add(M.step_digit(st2), Nat.mul(1n+bm, M.step_carry(st2))) == Nat.add(Nat.add(a2, b2), M.step_carry(st1)) : Nat},
  h2: {Nat.is_lt(M.step_digit(st2), 1n+bm) == True{} : Bool},
  p3: {Nat.add(M.step_digit(st3), Nat.mul(1n+bm, M.step_carry(st3))) == Nat.add(Nat.add(a3, b3), M.step_carry(st2)) : Nat}
      & ({Nat.is_lt(M.step_digit(st3), 1n+bm) == True{} : Bool} & {Nat.is_le(M.step_carry(st3), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(st2), M.step_digit(st3)}),
              Nat.mul(M.u256_radix4(1n+bm), M.step_carry(st3)))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(st2), M.step_digit(st3)}) == True{} : Bool}:
  (e3, (h3, _)) = p3
  +b = {1n+bm : Nat}
  +s0 = M.step_digit(st0)
  +s1 = M.step_digit(st1)
  +s2 = M.step_digit(st2)
  +s3 = M.step_digit(st3)
  +c1 = M.step_carry(st0)
  +c2 = M.step_carry(st1)
  +c3 = M.step_carry(st2)
  +c4 = M.step_carry(st3)
  eq2 = add_horner_step(b, s2, c3, a2, b2, c2, Nat.add(s3, Nat.mul(b, c4)), a3, b3, e2, e3)
  eq1 = add_horner_step(b, s1, c2, a1, b1, c1, Nat.add(s2, Nat.mul(b, Nat.add(s3, Nat.mul(b, c4)))), Nat.add(a2, Nat.mul(b, a3)), Nat.add(b2, Nat.mul(b, b3)), e1, eq2)
  eq0 = add_horner_step(b, s0, c1, a0, b0, 0n,
          Nat.add(s1, Nat.mul(b, Nat.add(s2, Nat.mul(b, Nat.add(s3, Nat.mul(b, c4)))))),
          Nat.add(a1, Nat.mul(b, Nat.add(a2, Nat.mul(b, a3)))),
          Nat.add(b1, Nat.mul(b, Nat.add(b2, Nat.mul(b, b3)))), e0, eq1)
  e_ht = horner4_tail(b, s0, s1, s2, s3, c4)
  eq_val = Equal.trans(Nat,
             Nat.add(M.u256_val(b, M.U4{s0, s1, s2, s3}), Nat.mul(M.u256_radix4(b), c4)),
             Nat.add(Nat.add(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3})), 0n),
             Nat.add(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3})),
             Equal.trans(Nat,
               Nat.add(M.u256_val(b, M.U4{s0, s1, s2, s3}), Nat.mul(M.u256_radix4(b), c4)),
               Nat.add(s0, Nat.mul(b, Nat.add(s1, Nat.mul(b, Nat.add(s2, Nat.mul(b, Nat.add(s3, Nat.mul(b, c4)))))))),
               Nat.add(Nat.add(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3})), 0n),
               Equal.sym(Nat,
                 Nat.add(s0, Nat.mul(b, Nat.add(s1, Nat.mul(b, Nat.add(s2, Nat.mul(b, Nat.add(s3, Nat.mul(b, c4)))))))),
                 Nat.add(M.u256_val(b, M.U4{s0, s1, s2, s3}), Nat.mul(M.u256_radix4(b), c4)), e_ht),
               eq0),
             Arith.add_zero_r(Nat.add(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3}))))
  h_val = Arith.bool_and_intro(Nat.is_lt(s0, b), Bool.and(Nat.is_lt(s1, b), Bool.and(Nat.is_lt(s2, b), Nat.is_lt(s3, b))), h0,
            Arith.bool_and_intro(Nat.is_lt(s1, b), Bool.and(Nat.is_lt(s2, b), Nat.is_lt(s3, b)), h1,
              Arith.bool_and_intro(Nat.is_lt(s2, b), Nat.is_lt(s3, b), h2, h3)))
  (eq_val, h_val)

def u256_add_spec_l2(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  +st0: M.LimbStep, +st1: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.mul(1n+bm, M.step_carry(st0))) == Nat.add(Nat.add(a0, b0), 0n) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  e1: {Nat.add(M.step_digit(st1), Nat.mul(1n+bm, M.step_carry(st1))) == Nat.add(Nat.add(a1, b1), M.step_carry(st0)) : Nat},
  h1: {Nat.is_lt(M.step_digit(st1), 1n+bm) == True{} : Bool},
  p2: {Nat.add(M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))), Nat.mul(1n+bm, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))))) == Nat.add(Nat.add(a2, b2), M.step_carry(st1)) : Nat}
      & ({Nat.is_lt(M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))), M.step_digit(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(st1)))))}),
              Nat.mul(M.u256_radix4(1n+bm), M.step_carry(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(st1)))))))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(st1))), M.step_digit(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(st1)))))}) == True{} : Bool}:
  (e2, (h2, hc3)) = p2
  +st2 = M.add_limb(1n+bm, a2, b2, M.step_carry(st1))
  +st3 = M.add_limb(1n+bm, a3, b3, M.step_carry(st2))
  u256_add_spec_l3(bm, a0, a1, a2, a3, b0, b1, b2, b3, st0, st1, st2, st3, e0, h0, e1, h1, e2, h2,
    add_limb_spec(bm, a3, b3, M.step_carry(st2), ha3, hb3, hc3))

def u256_add_spec_l1(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool}, ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool}, hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  +st0: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.mul(1n+bm, M.step_carry(st0))) == Nat.add(Nat.add(a0, b0), 0n) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  p1: {Nat.add(M.step_digit(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))), Nat.mul(1n+bm, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))))) == Nat.add(Nat.add(a1, b1), M.step_carry(st0)) : Nat}
      & ({Nat.is_lt(M.step_digit(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))), M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))))), M.step_digit(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0)))))))}),
              Nat.mul(M.u256_radix4(1n+bm), M.step_carry(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0)))))))))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))), M.step_digit(M.add_limb(1n+bm, a2, b2, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0))))), M.step_digit(M.add_limb(1n+bm, a3, b3, M.step_carry(M.add_limb(1n+bm, a2, b2, M.step_carry(M.add_limb(1n+bm, a1, b1, M.step_carry(st0)))))))}) == True{} : Bool}:
  (e1, (h1, hc2)) = p1
  +st1 = M.add_limb(1n+bm, a1, b1, M.step_carry(st0))
  u256_add_spec_l2(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha3, hb3, st0, st1, e0, h0, e1, h1,
    add_limb_spec(bm, a2, b2, M.step_carry(st1), ha2, hb2, hc2))

def u256_add_spec_l0(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha1: {Nat.is_lt(a1, 1n+bm) == True{} : Bool}, ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool}, ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb1: {Nat.is_lt(b1, 1n+bm) == True{} : Bool}, hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool}, hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  p0: {Nat.add(M.step_digit(M.add_limb(1n+bm, a0, b0, 0n)), Nat.mul(1n+bm, M.step_carry(M.add_limb(1n+bm, a0, b0, 0n)))) == Nat.add(Nat.add(a0, b0), 0n) : Nat}
      & ({Nat.is_lt(M.step_digit(M.add_limb(1n+bm, a0, b0, 0n)), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.add_limb(1n+bm, a0, b0, 0n)), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))),
              Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}
     & {M.u256_valid(1n+bm, M.add_res_val(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))) == True{} : Bool}:
  (e0, (h0, hc1)) = p0
  +st0 = M.add_limb(1n+bm, a0, b0, 0n)
  u256_add_spec_l1(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha2, ha3, hb2, hb3, st0, e0, h0,
    add_limb_spec(bm, a1, b1, M.step_carry(st0), ha1, hb1, hc1))

def u256_add_spec_go(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  has: {Nat.is_lt(a0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(a1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(a2, 1n+bm) == True{} : Bool} & {Nat.is_lt(a3, 1n+bm) == True{} : Bool})),
  hbs: {Nat.is_lt(b0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(b1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(b2, 1n+bm) == True{} : Bool} & {Nat.is_lt(b3, 1n+bm) == True{} : Bool}))
) -> {Nat.add(M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))),
              Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}
     & {M.u256_valid(1n+bm, M.add_res_val(M.u256_add(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))) == True{} : Bool}:
  (ha0, (ha1, (ha2, ha3))) = has
  (hb0, (hb1, (hb2, hb3))) = hbs
  u256_add_spec_l0(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha1, ha2, ha3, hb1, hb2, hb3,
    add_limb_spec(bm, a0, b0, 0n, ha0, hb0, {==}))

law u256_add_spec:
  for +bm: Nat
  for +a: M.U256
  for +b: M.U256
  for ha: {M.u256_valid(1n+bm, a) == True{} : Bool}
  for hb: {M.u256_valid(1n+bm, b) == True{} : Bool}
  {Nat.add(M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))),
           Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))))
   == Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Nat}
  & {M.u256_valid(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))) == True{} : Bool}

def u256_add_spec(bm, a, b, ha, hb):
  match a b:
    case M.U4{+a0, +a1, +a2, +a3} M.U4{+b0, +b1, +b2, +b3}:
      u256_add_spec_go(bm, a0, a1, a2, a3, b0, b1, b2, b3,
        u256_valid_unpack(1n+bm, a0, a1, a2, a3, ha),
        u256_valid_unpack(1n+bm, b0, b1, b2, b3, hb))

# Single-limb subtraction spec (disjoint affine uses!)
law sub_limb_spec_go:
  for +bm: Nat
  for +a: Nat
  for +sub: Nat
  for +fits: Bool
  for ha: {Nat.is_lt(a, 1n+bm) == True{} : Bool}
  for hsub: {Nat.is_le(sub, 1n+bm) == True{} : Bool}
  for efits: {Nat.is_le(sub, a) == fits : Bool}
  {Nat.add(M.step_digit(M.sub_limb_branch(1n+bm, a, sub, fits)), sub)
   == Nat.add(a, Nat.mul(1n+bm, M.step_carry(M.sub_limb_branch(1n+bm, a, sub, fits)))) : Nat}
  & ({Nat.is_lt(M.step_digit(M.sub_limb_branch(1n+bm, a, sub, fits)), 1n+bm) == True{} : Bool}
     & {Nat.is_le(M.step_carry(M.sub_limb_branch(1n+bm, a, sub, fits)), 1n) == True{} : Bool})

def sub_limb_spec_go(bm, a, sub, fits, ha, hsub, efits):
  match fits:
    case True{}:
      e1 = Equal.trans(Nat, Nat.add(Nat.sub(a, sub), sub), Nat.add(sub, Nat.sub(a, sub)), a,
             Arith.add_comm(Nat.sub(a, sub), sub), Arith.nat_le_add_sub(a, sub, efits))
      eq_val = Equal.trans(Nat, Nat.add(Nat.sub(a, sub), sub), a, Nat.add(a, Nat.mul(1n+bm, 0n)),
                 e1,
                 Equal.trans(Nat, a, Nat.add(a, 0n), Nat.add(a, Nat.mul(1n+bm, 0n)),
                   Equal.sym(Nat, Nat.add(a, 0n), a, Arith.add_zero_r(a)),
                   Equal.cong(Nat, Nat, v => Nat.add(a, v), 0n, Nat.mul(1n+bm, 0n), Equal.sym(Nat, Nat.mul(1n+bm, 0n), 0n, Arith.mul_zero_r(1n+bm)))))
      h_lt = Arith.nat_le_trans_lt(Nat.sub(a, sub), a, 1n+bm, nat_sub_le_self(a, sub), ha)
      (eq_val, (h_lt, {==}))
    case False{}:
      h_le_ab = Arith.nat_le_trans(sub, 1n+bm, Nat.add(a, 1n+bm), hsub,
                  Equal.trans(Bool, Nat.is_le(1n+bm, Nat.add(a, 1n+bm)), Nat.is_le(1n+bm, Nat.add(1n+bm, a)), True{},
                    Equal.cong(Nat, Bool, v => Nat.is_le(1n+bm, v), Nat.add(a, 1n+bm), Nat.add(1n+bm, a), Arith.add_comm(a, 1n+bm)),
                    Arith.nat_le_add_r(1n+bm, a)))
      e_ab = Equal.trans(Nat, Nat.add(Nat.sub(Nat.add(a, 1n+bm), sub), sub), Nat.add(sub, Nat.sub(Nat.add(a, 1n+bm), sub)), Nat.add(a, 1n+bm),
               Arith.add_comm(Nat.sub(Nat.add(a, 1n+bm), sub), sub),
               Arith.nat_le_add_sub(Nat.add(a, 1n+bm), sub, h_le_ab))
      eq_val = Equal.trans(Nat, Nat.add(Nat.sub(Nat.add(a, 1n+bm), sub), sub), Nat.add(a, 1n+bm), Nat.add(a, Nat.mul(1n+bm, 1n)),
                 e_ab,
                 Equal.cong(Nat, Nat, v => Nat.add(a, v), 1n+bm, Nat.mul(1n+bm, 1n), Equal.sym(Nat, Nat.mul(1n+bm, 1n), 1n+bm, Arith.mul_one_r(1n+bm))))
      h_a_lt_sub = Arith.nat_le_false_implies_lt(sub, a, efits)
      h_d_le_bm = nat_sub_add_lt_bm(a, sub, bm, h_a_lt_sub)
      h_lt = Equal.trans(Bool, Nat.is_lt(Nat.sub(Nat.add(a, 1n+bm), sub), 1n+bm), Nat.is_le(Nat.sub(Nat.add(a, 1n+bm), sub), bm), True{},
               Arith.nat_lt_succ_le(Nat.sub(Nat.add(a, 1n+bm), sub), bm), h_d_le_bm)
      (eq_val, (h_lt, {==}))

law sub_limb_spec:
  for +bm: Nat
  for +a: Nat
  for +b: Nat
  for +bin: Nat
  for ha: {Nat.is_lt(a, 1n+bm) == True{} : Bool}
  for hb: {Nat.is_lt(b, 1n+bm) == True{} : Bool}
  for hbin: {Nat.is_le(bin, 1n) == True{} : Bool}
  {Nat.add(M.step_digit(M.sub_limb(1n+bm, a, b, bin)), Nat.add(b, bin))
   == Nat.add(a, Nat.mul(1n+bm, M.step_carry(M.sub_limb(1n+bm, a, b, bin)))) : Nat}
  & ({Nat.is_lt(M.step_digit(M.sub_limb(1n+bm, a, b, bin)), 1n+bm) == True{} : Bool}
     & {Nat.is_le(M.step_carry(M.sub_limb(1n+bm, a, b, bin)), 1n) == True{} : Bool})

def sub_limb_spec(bm, a, b, bin, ha, hb, hbin):
  hb_le = Equal.trans(Bool, Nat.is_le(b, bm), Nat.is_lt(b, 1n+bm), True{},
            Equal.sym(Bool, Nat.is_lt(b, 1n+bm), Nat.is_le(b, bm), Arith.nat_lt_succ_le(b, bm)), hb)
  h_sum = Arith.nat_add_le_compat(b, bm, bin, 1n, hb_le, hbin)
  h_sub = Equal.trans(Bool, Nat.is_le(Nat.add(b, bin), 1n+bm), Nat.is_le(Nat.add(b, bin), Nat.add(bm, 1n)), True{},
            Equal.cong(Nat, Bool, v => Nat.is_le(Nat.add(b, bin), v), 1n+bm, Nat.add(bm, 1n), Arith.add_comm(1n, bm)), h_sum)
  +sub = Nat.add(b, bin)
  sub_limb_spec_go(bm, a, sub, Nat.is_le(sub, a), ha, h_sub, {==})

# 4-limb subtraction Horner step
law sub_horner_step:
  for +b: Nat
  for +d: Nat
  for +br: Nat
  for +a: Nat
  for +y: Nat
  for +bin: Nat
  for +rest_d: Nat
  for +rest_a: Nat
  for +rest_y: Nat
  for eq_d: {Nat.add(d, Nat.add(y, bin)) == Nat.add(a, Nat.mul(b, br)) : Nat}
  for eq_r: {Nat.add(rest_d, Nat.add(rest_y, br)) == rest_a : Nat}
  {Nat.add(Nat.add(d, Nat.mul(b, rest_d)), Nat.add(Nat.add(y, Nat.mul(b, rest_y)), bin))
   == Nat.add(a, Nat.mul(b, rest_a)) : Nat}

def sub_horner_step(b, d, br, a, y, bin, rest_d, rest_a, rest_y, eq_d, eq_r):
  +brd = Nat.mul(b, rest_d)
  +bry = Nat.mul(b, rest_y)
  +bbr = Nat.mul(b, br)
  # LHS = (d + brd) + ((y + bry) + bin)
  #     = (d + (y + bin)) + (brd + bry)
  #     = (a + bbr) + (brd + bry)
  #     = a + ((brd + bry) + bbr)
  #     = a + b * (rest_d + (rest_y + br))
  #     = a + b * rest_a
  # First rearrange (y + bry) + bin == (y + bin) + bry
  ey1 = Arith.add_assoc(y, bry, bin)
  ey2 = Equal.cong(Nat, Nat, v => Nat.add(y, v), Nat.add(bry, bin), Nat.add(bin, bry), Arith.add_comm(bry, bin))
  ey3 = Equal.sym(Nat, Nat.add(Nat.add(y, bin), bry), Nat.add(y, Nat.add(bin, bry)), Arith.add_assoc(y, bin, bry))
  ey = Equal.trans(Nat, Nat.add(Nat.add(y, bry), bin), Nat.add(y, Nat.add(bin, bry)), Nat.add(Nat.add(y, bin), bry),
         Equal.trans(Nat, Nat.add(Nat.add(y, bry), bin), Nat.add(y, Nat.add(bry, bin)), Nat.add(y, Nat.add(bin, bry)), ey1, ey2), ey3)
  +yb = Nat.add(y, bin)
  # Now (d + brd) + (yb + bry) == (d + yb) + (brd + bry)
  s1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.add(d, brd), v), Nat.add(Nat.add(y, bry), bin), Nat.add(yb, bry), ey)
  u1 = Arith.add_assoc(d, brd, Nat.add(yb, bry))
  u2 = Equal.cong(Nat, Nat, v => Nat.add(d, v), Nat.add(brd, Nat.add(yb, bry)), Nat.add(Nat.add(brd, yb), bry),
         Equal.sym(Nat, Nat.add(Nat.add(brd, yb), bry), Nat.add(brd, Nat.add(yb, bry)), Arith.add_assoc(brd, yb, bry)))
  u3 = Equal.cong(Nat, Nat, v => Nat.add(d, Nat.add(v, bry)), Nat.add(brd, yb), Nat.add(yb, brd), Arith.add_comm(brd, yb))
  u4 = Equal.cong(Nat, Nat, v => Nat.add(d, v), Nat.add(Nat.add(yb, brd), bry), Nat.add(yb, Nat.add(brd, bry)), Arith.add_assoc(yb, brd, bry))
  u5 = Equal.sym(Nat, Nat.add(Nat.add(d, yb), Nat.add(brd, bry)), Nat.add(d, Nat.add(yb, Nat.add(brd, bry))), Arith.add_assoc(d, yb, Nat.add(brd, bry)))
  s2 = Equal.trans(Nat, Nat.add(Nat.add(d, brd), Nat.add(yb, bry)), Nat.add(d, Nat.add(Nat.add(yb, brd), bry)), Nat.add(Nat.add(d, yb), Nat.add(brd, bry)),
         Equal.trans(Nat, Nat.add(Nat.add(d, brd), Nat.add(yb, bry)), Nat.add(d, Nat.add(Nat.add(brd, yb), bry)), Nat.add(d, Nat.add(Nat.add(yb, brd), bry)),
           Equal.trans(Nat, Nat.add(Nat.add(d, brd), Nat.add(yb, bry)), Nat.add(d, Nat.add(brd, Nat.add(yb, bry))), Nat.add(d, Nat.add(Nat.add(brd, yb), bry)), u1, u2), u3),
         Equal.trans(Nat, Nat.add(d, Nat.add(Nat.add(yb, brd), bry)), Nat.add(d, Nat.add(yb, Nat.add(brd, bry))), Nat.add(Nat.add(d, yb), Nat.add(brd, bry)), u4, u5))
  s3 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.add(brd, bry)), Nat.add(d, yb), Nat.add(a, bbr), eq_d)
  # (a + bbr) + (brd + bry) == a + (brd + (bry + bbr))
  s4 = Arith.add_assoc(a, bbr, Nat.add(brd, bry))
  w1 = Arith.add_comm(bbr, Nat.add(brd, bry))
  w2 = Arith.add_assoc(brd, bry, bbr)
  s5 = Equal.cong(Nat, Nat, v => Nat.add(a, v), Nat.add(bbr, Nat.add(brd, bry)), Nat.add(brd, Nat.add(bry, bbr)),
         Equal.trans(Nat, Nat.add(bbr, Nat.add(brd, bry)), Nat.add(Nat.add(brd, bry), bbr), Nat.add(brd, Nat.add(bry, bbr)), w1, w2))
  # brd + (bry + bbr) == b*(rest_d + (rest_y + br)) == b*rest_a
  m1 = Equal.cong(Nat, Nat, v => Nat.add(brd, v), Nat.add(bry, bbr), Nat.mul(b, Nat.add(rest_y, br)),
         Equal.sym(Nat, Nat.mul(b, Nat.add(rest_y, br)), Nat.add(bry, bbr), Arith.mul_add_distr_l(b, rest_y, br)))
  m2 = Equal.sym(Nat, Nat.mul(b, Nat.add(rest_d, Nat.add(rest_y, br))), Nat.add(brd, Nat.mul(b, Nat.add(rest_y, br))),
         Arith.mul_add_distr_l(b, rest_d, Nat.add(rest_y, br)))
  m3 = Equal.cong(Nat, Nat, v => Nat.mul(b, v), Nat.add(rest_d, Nat.add(rest_y, br)), rest_a, eq_r)
  s6 = Equal.cong(Nat, Nat, v => Nat.add(a, v), Nat.add(brd, Nat.add(bry, bbr)), Nat.mul(b, rest_a),
         Equal.trans(Nat, Nat.add(brd, Nat.add(bry, bbr)), Nat.mul(b, Nat.add(rest_d, Nat.add(rest_y, br))), Nat.mul(b, rest_a),
           Equal.trans(Nat, Nat.add(brd, Nat.add(bry, bbr)), Nat.add(brd, Nat.mul(b, Nat.add(rest_y, br))), Nat.mul(b, Nat.add(rest_d, Nat.add(rest_y, br))), m1, m2), m3))
  Equal.trans(Nat,
    Nat.add(Nat.add(d, brd), Nat.add(Nat.add(y, bry), bin)),
    Nat.add(Nat.add(a, bbr), Nat.add(brd, bry)),
    Nat.add(a, Nat.mul(b, rest_a)),
    Equal.trans(Nat, Nat.add(Nat.add(d, brd), Nat.add(Nat.add(y, bry), bin)), Nat.add(Nat.add(d, yb), Nat.add(brd, bry)), Nat.add(Nat.add(a, bbr), Nat.add(brd, bry)),
      Equal.trans(Nat, Nat.add(Nat.add(d, brd), Nat.add(Nat.add(y, bry), bin)), Nat.add(Nat.add(d, brd), Nat.add(yb, bry)), Nat.add(Nat.add(d, yb), Nat.add(brd, bry)), s1, s2), s3),
    Equal.trans(Nat, Nat.add(Nat.add(a, bbr), Nat.add(brd, bry)), Nat.add(a, Nat.add(brd, Nat.add(bry, bbr))), Nat.add(a, Nat.mul(b, rest_a)),
      Equal.trans(Nat, Nat.add(Nat.add(a, bbr), Nat.add(brd, bry)), Nat.add(a, Nat.add(bbr, Nat.add(brd, bry))), Nat.add(a, Nat.add(brd, Nat.add(bry, bbr))), s4, s5), s6))

def u256_sub_spec_l3(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  +st0: M.LimbStep, +st1: M.LimbStep, +st2: M.LimbStep, +st3: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.add(b0, 0n)) == Nat.add(a0, Nat.mul(1n+bm, M.step_carry(st0))) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  e1: {Nat.add(M.step_digit(st1), Nat.add(b1, M.step_carry(st0))) == Nat.add(a1, Nat.mul(1n+bm, M.step_carry(st1))) : Nat},
  h1: {Nat.is_lt(M.step_digit(st1), 1n+bm) == True{} : Bool},
  e2: {Nat.add(M.step_digit(st2), Nat.add(b2, M.step_carry(st1))) == Nat.add(a2, Nat.mul(1n+bm, M.step_carry(st2))) : Nat},
  h2: {Nat.is_lt(M.step_digit(st2), 1n+bm) == True{} : Bool},
  p3: {Nat.add(M.step_digit(st3), Nat.add(b3, M.step_carry(st2))) == Nat.add(a3, Nat.mul(1n+bm, M.step_carry(st3))) : Nat}
      & ({Nat.is_lt(M.step_digit(st3), 1n+bm) == True{} : Bool} & {Nat.is_le(M.step_carry(st3), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(st2), M.step_digit(st3)}),
              M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(1n+bm), M.step_carry(st3))) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(st2), M.step_digit(st3)}) == True{} : Bool}:
  (e3, (h3, _)) = p3
  +b = {1n+bm : Nat}
  +d0 = M.step_digit(st0)
  +d1 = M.step_digit(st1)
  +d2 = M.step_digit(st2)
  +d3 = M.step_digit(st3)
  +br1 = M.step_carry(st0)
  +br2 = M.step_carry(st1)
  +br3 = M.step_carry(st2)
  +br4 = M.step_carry(st3)
  eq2 = sub_horner_step(b, d2, br3, a2, b2, br2, d3, Nat.add(a3, Nat.mul(b, br4)), b3, e2, e3)
  eq1 = sub_horner_step(b, d1, br2, a1, b1, br1, Nat.add(d2, Nat.mul(b, d3)), Nat.add(a2, Nat.mul(b, Nat.add(a3, Nat.mul(b, br4)))), Nat.add(b2, Nat.mul(b, b3)), e1, eq2)
  eq0 = sub_horner_step(b, d0, br1, a0, b0, 0n,
          Nat.add(d1, Nat.mul(b, Nat.add(d2, Nat.mul(b, d3)))),
          Nat.add(a1, Nat.mul(b, Nat.add(a2, Nat.mul(b, Nat.add(a3, Nat.mul(b, br4)))))),
          Nat.add(b1, Nat.mul(b, Nat.add(b2, Nat.mul(b, b3)))), e0, eq1)
  +dv = M.u256_val(b, M.U4{d0, d1, d2, d3})
  +bv = M.u256_val(b, M.U4{b0, b1, b2, b3})
  eq_val = Equal.trans(Nat,
             Nat.add(dv, bv),
             Nat.add(a0, Nat.mul(b, Nat.add(a1, Nat.mul(b, Nat.add(a2, Nat.mul(b, Nat.add(a3, Nat.mul(b, br4)))))))),
             Nat.add(M.u256_val(b, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(b), br4)),
             Equal.trans(Nat,
               Nat.add(dv, bv),
               Nat.add(dv, Nat.add(bv, 0n)),
               Nat.add(a0, Nat.mul(b, Nat.add(a1, Nat.mul(b, Nat.add(a2, Nat.mul(b, Nat.add(a3, Nat.mul(b, br4)))))))),
               Equal.cong(Nat, Nat, v => Nat.add(dv, v), bv, Nat.add(bv, 0n), Equal.sym(Nat, Nat.add(bv, 0n), bv, Arith.add_zero_r(bv))),
               eq0),
             horner4_tail(b, a0, a1, a2, a3, br4))
  h_val = Arith.bool_and_intro(Nat.is_lt(d0, b), Bool.and(Nat.is_lt(d1, b), Bool.and(Nat.is_lt(d2, b), Nat.is_lt(d3, b))), h0,
            Arith.bool_and_intro(Nat.is_lt(d1, b), Bool.and(Nat.is_lt(d2, b), Nat.is_lt(d3, b)), h1,
              Arith.bool_and_intro(Nat.is_lt(d2, b), Nat.is_lt(d3, b), h2, h3)))
  (eq_val, h_val)

def u256_sub_spec_l2(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  +st0: M.LimbStep, +st1: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.add(b0, 0n)) == Nat.add(a0, Nat.mul(1n+bm, M.step_carry(st0))) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  e1: {Nat.add(M.step_digit(st1), Nat.add(b1, M.step_carry(st0))) == Nat.add(a1, Nat.mul(1n+bm, M.step_carry(st1))) : Nat},
  h1: {Nat.is_lt(M.step_digit(st1), 1n+bm) == True{} : Bool},
  p2: {Nat.add(M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))), Nat.add(b2, M.step_carry(st1))) == Nat.add(a2, Nat.mul(1n+bm, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))))) : Nat}
      & ({Nat.is_lt(M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))), M.step_digit(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1)))))}),
              M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(1n+bm), M.step_carry(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))))))) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(st1), M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))), M.step_digit(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(st1)))))}) == True{} : Bool}:
  (e2, (h2, hbr3)) = p2
  +st2 = M.sub_limb(1n+bm, a2, b2, M.step_carry(st1))
  +st3 = M.sub_limb(1n+bm, a3, b3, M.step_carry(st2))
  u256_sub_spec_l3(bm, a0, a1, a2, a3, b0, b1, b2, b3, st0, st1, st2, st3, e0, h0, e1, h1, e2, h2,
    sub_limb_spec(bm, a3, b3, M.step_carry(st2), ha3, hb3, hbr3))

def u256_sub_spec_l1(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool}, ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool}, hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  +st0: M.LimbStep,
  e0: {Nat.add(M.step_digit(st0), Nat.add(b0, 0n)) == Nat.add(a0, Nat.mul(1n+bm, M.step_carry(st0))) : Nat},
  h0: {Nat.is_lt(M.step_digit(st0), 1n+bm) == True{} : Bool},
  p1: {Nat.add(M.step_digit(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))), Nat.add(b1, M.step_carry(st0))) == Nat.add(a1, Nat.mul(1n+bm, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))))) : Nat}
      & ({Nat.is_lt(M.step_digit(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.U4{M.step_digit(st0), M.step_digit(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))), M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))))), M.step_digit(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0)))))))}),
              M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(1n+bm), M.step_carry(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))))))))) : Nat}
     & {M.u256_valid(1n+bm, M.U4{M.step_digit(st0), M.step_digit(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))), M.step_digit(M.sub_limb(1n+bm, a2, b2, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))))), M.step_digit(M.sub_limb(1n+bm, a3, b3, M.step_carry(M.sub_limb(1n+bm, a2, b2, M.step_carry(M.sub_limb(1n+bm, a1, b1, M.step_carry(st0)))))))}) == True{} : Bool}:
  (e1, (h1, hbr2)) = p1
  +st1 = M.sub_limb(1n+bm, a1, b1, M.step_carry(st0))
  u256_sub_spec_l2(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha3, hb3, st0, st1, e0, h0, e1, h1,
    sub_limb_spec(bm, a2, b2, M.step_carry(st1), ha2, hb2, hbr2))

def u256_sub_spec_l0(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  ha1: {Nat.is_lt(a1, 1n+bm) == True{} : Bool}, ha2: {Nat.is_lt(a2, 1n+bm) == True{} : Bool}, ha3: {Nat.is_lt(a3, 1n+bm) == True{} : Bool},
  hb1: {Nat.is_lt(b1, 1n+bm) == True{} : Bool}, hb2: {Nat.is_lt(b2, 1n+bm) == True{} : Bool}, hb3: {Nat.is_lt(b3, 1n+bm) == True{} : Bool},
  p0: {Nat.add(M.step_digit(M.sub_limb(1n+bm, a0, b0, 0n)), Nat.add(b0, 0n)) == Nat.add(a0, Nat.mul(1n+bm, M.step_carry(M.sub_limb(1n+bm, a0, b0, 0n)))) : Nat}
      & ({Nat.is_lt(M.step_digit(M.sub_limb(1n+bm, a0, b0, 0n)), 1n+bm) == True{} : Bool}
         & {Nat.is_le(M.step_carry(M.sub_limb(1n+bm, a0, b0, 0n)), 1n) == True{} : Bool})
) -> {Nat.add(M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))),
              M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3})))) : Nat}
     & {M.u256_valid(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))) == True{} : Bool}:
  (e0, (h0, hbr1)) = p0
  +st0 = M.sub_limb(1n+bm, a0, b0, 0n)
  u256_sub_spec_l1(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha2, ha3, hb2, hb3, st0, e0, h0,
    sub_limb_spec(bm, a1, b1, M.step_carry(st0), ha1, hb1, hbr1))

def u256_sub_spec_go(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat,
  has: {Nat.is_lt(a0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(a1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(a2, 1n+bm) == True{} : Bool} & {Nat.is_lt(a3, 1n+bm) == True{} : Bool})),
  hbs: {Nat.is_lt(b0, 1n+bm) == True{} : Bool}
       & ({Nat.is_lt(b1, 1n+bm) == True{} : Bool}
          & ({Nat.is_lt(b2, 1n+bm) == True{} : Bool} & {Nat.is_lt(b3, 1n+bm) == True{} : Bool}))
) -> {Nat.add(M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))),
              M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))
      == Nat.add(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3})))) : Nat}
     & {M.u256_valid(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))) == True{} : Bool}:
  (ha0, (ha1, (ha2, ha3))) = has
  (hb0, (hb1, (hb2, hb3))) = hbs
  u256_sub_spec_l0(bm, a0, a1, a2, a3, b0, b1, b2, b3, ha1, ha2, ha3, hb1, hb2, hb3,
    sub_limb_spec(bm, a0, b0, 0n, ha0, hb0, {==}))

law u256_sub_spec:
  for +bm: Nat
  for +a: M.U256
  for +b: M.U256
  for ha: {M.u256_valid(1n+bm, a) == True{} : Bool}
  for hb: {M.u256_valid(1n+bm, b) == True{} : Bool}
  {Nat.add(M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))),
           M.u256_val(1n+bm, b))
   == Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)))) : Nat}
  & {M.u256_valid(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))) == True{} : Bool}

def u256_sub_spec(bm, a, b, ha, hb):
  match a b:
    case M.U4{+a0, +a1, +a2, +a3} M.U4{+b0, +b1, +b2, +b3}:
      u256_sub_spec_go(bm, a0, a1, a2, a3, b0, b1, b2, b3,
        u256_valid_unpack(1n+bm, a0, a1, a2, a3, ha),
        u256_valid_unpack(1n+bm, b0, b1, b2, b3, hb))

# Law 3 helper: addition overflow detection
def overflow_from_eq(
  +b4: Nat, +sv: Nat, +c: Nat, +ab: Nat,
  eq: {Nat.add(sv, Nat.mul(b4, c)) == ab : Nat},
  hlt: {Nat.is_lt(sv, b4) == True{} : Bool}
) -> {Nat.is_gt(c, 0n) == Nat.is_le(b4, ab) : Bool}:
  match c:
    case 0n:
      e_sv_ab = Equal.trans(Nat, sv, Nat.add(sv, Nat.mul(b4, 0n)), ab,
                  Equal.trans(Nat, sv, Nat.add(sv, 0n), Nat.add(sv, Nat.mul(b4, 0n)),
                    Equal.sym(Nat, Nat.add(sv, 0n), sv, Arith.add_zero_r(sv)),
                    Equal.cong(Nat, Nat, v => Nat.add(sv, v), 0n, Nat.mul(b4, 0n), Equal.sym(Nat, Nat.mul(b4, 0n), 0n, Arith.mul_zero_r(b4)))),
                  eq)
      h_ab_lt = Equal.trans(Bool, Nat.is_lt(ab, b4), Nat.is_lt(sv, b4), True{},
                  Equal.cong(Nat, Bool, v => Nat.is_lt(v, b4), ab, sv, Equal.sym(Nat, sv, ab, e_sv_ab)), hlt)
      Equal.sym(Bool, Nat.is_le(b4, ab), False{}, Arith.nat_le_false_of_lt(ab, b4, h_ab_lt))
    case 1n+cp:
      # ab = sv + (b4 + b4*cp) = b4 + (sv + b4*cp) >= b4
      e_m = Arith.mul_succ_r(b4, cp)
      e1 = Equal.trans(Nat, Nat.add(sv, Nat.mul(b4, 1n+cp)), Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
             Equal.cong(Nat, Nat, v => Nat.add(sv, v), Nat.mul(b4, 1n+cp), Nat.add(b4, Nat.mul(b4, cp)), e_m),
             Equal.trans(Nat, Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
               Equal.sym(Nat, Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Arith.add_assoc(sv, b4, Nat.mul(b4, cp))),
               Equal.trans(Nat, Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(Nat.add(b4, sv), Nat.mul(b4, cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
                 Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b4, cp)), Nat.add(sv, b4), Nat.add(b4, sv), Arith.add_comm(sv, b4)),
                 Arith.add_assoc(b4, sv, Nat.mul(b4, cp)))))
      e_ab = Equal.trans(Nat, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))), Nat.add(sv, Nat.mul(b4, 1n+cp)), ab,
               Equal.sym(Nat, Nat.add(sv, Nat.mul(b4, 1n+cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))), e1), eq)
      h_le = Equal.trans(Bool, Nat.is_le(b4, ab), Nat.is_le(b4, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp)))), True{},
               Equal.cong(Nat, Bool, v => Nat.is_le(b4, v), ab, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))), Equal.sym(Nat, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))), ab, e_ab)),
               Arith.nat_le_add_r(b4, Nat.add(sv, Nat.mul(b4, cp))))
      Equal.sym(Bool, Nat.is_le(b4, ab), True{}, h_le)

def u256_overflow_go(
  +bm: Nat, +a: M.U256, +b: M.U256,
  p: {Nat.add(M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))),
              Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))))
      == Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Nat}
     & {M.u256_valid(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))) == True{} : Bool}
) -> {Nat.is_gt(M.add_res_carry(M.u256_add(1n+bm, a, b)), 0n) ==
      Nat.is_le(M.u256_radix4(1n+bm), Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b))) : Bool}:
  (eq, hv) = p
  overflow_from_eq(
    M.u256_radix4(1n+bm),
    M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))),
    M.add_res_carry(M.u256_add(1n+bm, a, b)),
    Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)),
    eq,
    u256_val_lt_radix4(bm, M.add_res_val(M.u256_add(1n+bm, a, b)), hv))

# Law 4: u256_underflow_detected (borrow iff + no-borrow sub/add cancellation)
def underflow_from_eq(
  +b4: Nat, +dv: Nat, +av: Nat, +bv: Nat, +br: Nat,
  eq: {Nat.add(dv, bv) == Nat.add(av, Nat.mul(b4, br)) : Nat},
  hlt: {Nat.is_lt(dv, b4) == True{} : Bool}
) -> {Nat.is_gt(br, 0n) == Nat.is_lt(av, bv) : Bool}:
  match br:
    case 0n:
      e_av = Equal.trans(Nat, Nat.add(dv, bv), Nat.add(av, Nat.mul(b4, 0n)), av,
               eq,
               Equal.trans(Nat, Nat.add(av, Nat.mul(b4, 0n)), Nat.add(av, 0n), av,
                 Equal.cong(Nat, Nat, v => Nat.add(av, v), Nat.mul(b4, 0n), 0n, Arith.mul_zero_r(b4)),
                 Arith.add_zero_r(av)))
      h_bv_le = Equal.trans(Bool, Nat.is_le(bv, av), Nat.is_le(bv, Nat.add(bv, dv)), True{},
                  Equal.cong(Nat, Bool, v => Nat.is_le(bv, v), av, Nat.add(bv, dv),
                    Equal.trans(Nat, av, Nat.add(dv, bv), Nat.add(bv, dv),
                      Equal.sym(Nat, Nat.add(dv, bv), av, e_av), Arith.add_comm(dv, bv))),
                  Arith.nat_le_add_r(bv, dv))
      Equal.sym(Bool, Nat.is_lt(av, bv), False{}, Arith.nat_lt_false_of_le(av, bv, h_bv_le))
    case 1n+brp:
      # av + b4 <= av + b4 + b4*brp = dv + bv, and 1 + dv <= b4 => 1 + av + b4 <= (1+dv) + bv <= b4 + bv => 1+av <= bv => av < bv
      h_1dv_le = Equal.trans(Bool, Nat.is_le(1n+dv, b4), Nat.is_lt(dv, b4), True{},
                   Equal.sym(Bool, Nat.is_lt(dv, b4), Nat.is_le(1n+dv, b4), Arith.nat_lt_to_succ_le(dv, b4)), hlt)
      h_rhs_le = Arith.nat_add_le_compat_r(1n+dv, b4, bv, h_1dv_le)
      e_m = Arith.mul_succ_r(b4, brp)
      e_av_le = Equal.trans(Nat, Nat.add(av, Nat.mul(b4, 1n+brp)), Nat.add(av, Nat.add(b4, Nat.mul(b4, brp))), Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)),
                  Equal.cong(Nat, Nat, v => Nat.add(av, v), Nat.mul(b4, 1n+brp), Nat.add(b4, Nat.mul(b4, brp)), e_m),
                  Equal.sym(Nat, Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)), Nat.add(av, Nat.add(b4, Nat.mul(b4, brp))), Arith.add_assoc(av, b4, Nat.mul(b4, brp))))
      h_avb4_le_dv = Equal.trans(Bool,
                       Nat.is_le(Nat.add(av, b4), Nat.add(dv, bv)),
                       Nat.is_le(Nat.add(av, b4), Nat.add(Nat.add(av, b4), Nat.mul(b4, brp))),
                       True{},
                       Equal.cong(Nat, Bool, v => Nat.is_le(Nat.add(av, b4), v), Nat.add(dv, bv), Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)),
                         Equal.trans(Nat, Nat.add(dv, bv), Nat.add(av, Nat.mul(b4, 1n+brp)), Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)), eq, e_av_le)),
                       Arith.nat_le_add_r(Nat.add(av, b4), Nat.mul(b4, brp)))
      h_1av_b4 = Arith.nat_le_trans(1n+Nat.add(av, b4), 1n+Nat.add(dv, bv), Nat.add(b4, bv), h_avb4_le_dv, h_rhs_le)
      h_comm = Equal.trans(Bool,
                 Nat.is_le(Nat.add(b4, 1n+av), Nat.add(b4, bv)),
                 Nat.is_le(1n+Nat.add(av, b4), Nat.add(b4, bv)),
                 True{},
                 Equal.cong(Nat, Bool, v => Nat.is_le(v, Nat.add(b4, bv)), Nat.add(b4, 1n+av), 1n+Nat.add(av, b4),
                   Equal.trans(Nat, Nat.add(b4, 1n+av), 1n+Nat.add(b4, av), 1n+Nat.add(av, b4),
                     Arith.add_succ_r(b4, av), Equal.cong(Nat, Nat, v => 1n+v, Nat.add(b4, av), Nat.add(av, b4), Arith.add_comm(b4, av)))),
                 h_1av_b4)
      h_1av_le_bv = Arith.nat_add_le_cancel_l(b4, 1n+av, bv, h_comm)
      h_av_lt_bv = Equal.trans(Bool, Nat.is_lt(av, bv), Nat.is_le(1n+av, bv), True{}, Arith.nat_lt_to_succ_le(av, bv), h_1av_le_bv)
      Equal.sym(Bool, Nat.is_lt(av, bv), True{}, h_av_lt_bv)

def u256_underflow_go(
  +bm: Nat, +a: M.U256, +b: M.U256,
  p: {Nat.add(M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))), M.u256_val(1n+bm, b))
      == Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)))) : Nat}
     & {M.u256_valid(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))) == True{} : Bool}
) -> {Nat.is_gt(M.sub_res_borrow(M.u256_sub(1n+bm, a, b)), 0n) == Nat.is_lt(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Bool}:
  (eq, hv) = p
  underflow_from_eq(
    M.u256_radix4(1n+bm),
    M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))),
    M.u256_val(1n+bm, a),
    M.u256_val(1n+bm, b),
    M.sub_res_borrow(M.u256_sub(1n+bm, a, b)),
    eq,
    u256_val_lt_radix4(bm, M.sub_res_val(M.u256_sub(1n+bm, a, b)), hv))

def sub_cancel_from_eq(
  +bm: Nat, +a: M.U256, +sum: M.U256, +c: Nat,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  hs: {M.u256_valid(1n+bm, sum) == True{} : Bool},
  eq: {Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), c)) == M.u256_val(1n+bm, a) : Nat}
) -> {M.AddOut{sum, c} == M.AddOut{a, 0n} : M.AddRes}:
  match c:
    case 0n:
      eq_va = Equal.trans(Nat, M.u256_val(1n+bm, sum),
                Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), 0n)),
                M.u256_val(1n+bm, a),
                Equal.trans(Nat, M.u256_val(1n+bm, sum), Nat.add(M.u256_val(1n+bm, sum), 0n),
                  Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), 0n)),
                  Equal.sym(Nat, Nat.add(M.u256_val(1n+bm, sum), 0n), M.u256_val(1n+bm, sum), Arith.add_zero_r(M.u256_val(1n+bm, sum))),
                  Equal.cong(Nat, Nat, v => Nat.add(M.u256_val(1n+bm, sum), v), 0n, Nat.mul(M.u256_radix4(1n+bm), 0n),
                    Equal.sym(Nat, Nat.mul(M.u256_radix4(1n+bm), 0n), 0n, Arith.mul_zero_r(M.u256_radix4(1n+bm))))),
                eq)
      add_out_cong(sum, a, 0n, 0n, u256_val_inj(bm, sum, a, hs, ha, eq_va), {==})
    case 1n+cp:
      +b4 = M.u256_radix4(1n+bm)
      +av = M.u256_val(1n+bm, a)
      +sv = M.u256_val(1n+bm, sum)
      h_av_lt = u256_val_lt_radix4(bm, a, ha)
      e1 = Equal.trans(Nat, Nat.add(sv, Nat.mul(b4, 1n+cp)), Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
             Equal.cong(Nat, Nat, v => Nat.add(sv, v), Nat.mul(b4, 1n+cp), Nat.add(b4, Nat.mul(b4, cp)), Arith.mul_succ_r(b4, cp)),
             Equal.trans(Nat, Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
               Equal.sym(Nat, Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(sv, Nat.add(b4, Nat.mul(b4, cp))), Arith.add_assoc(sv, b4, Nat.mul(b4, cp))),
               Equal.trans(Nat, Nat.add(Nat.add(sv, b4), Nat.mul(b4, cp)), Nat.add(Nat.add(b4, sv), Nat.mul(b4, cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
                 Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b4, cp)), Nat.add(sv, b4), Nat.add(b4, sv), Arith.add_comm(sv, b4)),
                 Arith.add_assoc(b4, sv, Nat.mul(b4, cp)))))
      e_av = Equal.trans(Nat, av, Nat.add(sv, Nat.mul(b4, 1n+cp)), Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))),
               Equal.sym(Nat, Nat.add(sv, Nat.mul(b4, 1n+cp)), av, eq), e1)
      h_le = Equal.trans(Bool, Nat.is_le(b4, av), Nat.is_le(b4, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp)))), True{},
               Equal.cong(Nat, Bool, v => Nat.is_le(b4, v), av, Nat.add(b4, Nat.add(sv, Nat.mul(b4, cp))), e_av),
               Arith.nat_le_add_r(b4, Nat.add(sv, Nat.mul(b4, cp))))
      Arith.absurd({M.AddOut{sum, 1n+cp} == M.AddOut{a, 0n} : M.AddRes}, Arith.nat_lt_not_le(av, b4, h_av_lt, h_le))

def sub_cancel_add_unpack(
  +bm: Nat, +a: M.U256, +b: M.U256, +diff: M.U256, +ar: M.AddRes,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  eq_diff: {Nat.add(M.u256_val(1n+bm, diff), M.u256_val(1n+bm, b)) == M.u256_val(1n+bm, a) : Nat},
  padd: {Nat.add(M.u256_val(1n+bm, M.add_res_val(ar)), Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(ar)))
         == Nat.add(M.u256_val(1n+bm, diff), M.u256_val(1n+bm, b)) : Nat}
        & {M.u256_valid(1n+bm, M.add_res_val(ar)) == True{} : Bool}
) -> {ar == M.AddOut{a, 0n} : M.AddRes}:
  match ar:
    case M.AddOut{+sum, +c}:
      (eq_add0, hs) = padd
      eq_a = Equal.trans(Nat,
               Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), c)),
               Nat.add(M.u256_val(1n+bm, diff), M.u256_val(1n+bm, b)),
               M.u256_val(1n+bm, a),
               eq_add0, eq_diff)
      sub_cancel_from_eq(bm, a, sum, c, ha, hs, eq_a)

def sub_cancel_go2(
  +bm: Nat, +a: M.U256, +b: M.U256,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  hb: {M.u256_valid(1n+bm, b) == True{} : Bool},
  hno: {M.sub_res_borrow(M.u256_sub(1n+bm, a, b)) == 0n : Nat},
  psub: {Nat.add(M.u256_val(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))), M.u256_val(1n+bm, b))
         == Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)))) : Nat}
        & {M.u256_valid(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b))) == True{} : Bool}
) -> {M.u256_add(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b)), b) == M.AddOut{a, 0n} : M.AddRes}:
  (eq_sub, h_diff_v) = psub
  +diff = M.sub_res_val(M.u256_sub(1n+bm, a, b))
  e_z = Equal.trans(Nat, Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b))), Nat.mul(M.u256_radix4(1n+bm), 0n), 0n,
          Equal.cong(Nat, Nat, v => Nat.mul(M.u256_radix4(1n+bm), v), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)), 0n, hno),
          Arith.mul_zero_r(M.u256_radix4(1n+bm)))
  eq_diff = Equal.trans(Nat,
              Nat.add(M.u256_val(1n+bm, diff), M.u256_val(1n+bm, b)),
              Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)))),
              M.u256_val(1n+bm, a),
              eq_sub,
              Equal.trans(Nat,
                Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b)))),
                Nat.add(M.u256_val(1n+bm, a), 0n),
                M.u256_val(1n+bm, a),
                Equal.cong(Nat, Nat, v => Nat.add(M.u256_val(1n+bm, a), v),
                  Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(M.u256_sub(1n+bm, a, b))), 0n, e_z),
                Arith.add_zero_r(M.u256_val(1n+bm, a))))
  sub_cancel_add_unpack(bm, a, b, diff, M.u256_add(1n+bm, diff, b), ha, eq_diff, u256_add_spec(bm, diff, b, h_diff_v, hb))

def sub_cancel_go1(
  +bm: Nat, +a: M.U256, +b: M.U256,
  pas: {M.u256_valid(1n+bm, a) == True{} : Bool} & {M.u256_valid(1n+bm, a) == True{} : Bool},
  pbs: {M.u256_valid(1n+bm, b) == True{} : Bool} & {M.u256_valid(1n+bm, b) == True{} : Bool},
  hno: {M.sub_res_borrow(M.u256_sub(1n+bm, a, b)) == 0n : Nat}
) -> {M.u256_add(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b)), b) == M.AddOut{a, 0n} : M.AddRes}:
  (ha1, ha2) = pas
  (hb1, hb2) = pbs
  sub_cancel_go2(bm, a, b, ha2, hb2, hno, u256_sub_spec(bm, a, b, ha1, hb1))

def u256_sub_uf_cancel_go(
  +bm: Nat, +a: M.U256, +b: M.U256,
  pas: {M.u256_valid(1n+bm, a) == True{} : Bool} & {M.u256_valid(1n+bm, a) == True{} : Bool},
  pbs: {M.u256_valid(1n+bm, b) == True{} : Bool} & {M.u256_valid(1n+bm, b) == True{} : Bool}
) -> {Nat.is_gt(M.sub_res_borrow(M.u256_sub(1n+bm, a, b)), 0n) == Nat.is_lt(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Bool}
     & ({M.sub_res_borrow(M.u256_sub(1n+bm, a, b)) == 0n : Nat} ->
        {M.u256_add(1n+bm, M.sub_res_val(M.u256_sub(1n+bm, a, b)), b) == M.AddOut{a, 0n} : M.AddRes}):
  (ha1, ha2) = pas
  (hb1, hb2) = pbs
  (u256_underflow_go(bm, a, b, u256_sub_spec(bm, a, b, ha1, hb1)),
   hno => sub_cancel_go1(bm, a, b,
     eq_dup(Bool, M.u256_valid(1n+bm, a), True{}, ha2),
     eq_dup(Bool, M.u256_valid(1n+bm, b), True{}, hb2),
     hno))

def Laws.u256_underflow_detected(bm, a, b, ha, hb):
  u256_sub_uf_cancel_go(bm, a, b,
    eq_dup(Bool, M.u256_valid(1n+bm, a), True{}, ha),
    eq_dup(Bool, M.u256_valid(1n+bm, b), True{}, hb))

# Law 3 helper: no-carry add/sub cancellation
def cancel_from_eq(
  +bm: Nat, +a: M.U256, +diff: M.U256, +br: Nat,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  hd: {M.u256_valid(1n+bm, diff) == True{} : Bool},
  eq: {M.u256_val(1n+bm, diff) == Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), br)) : Nat}
) -> {M.SubOut{diff, br} == M.SubOut{a, 0n} : M.SubRes}:
  match br:
    case 0n:
      eq_va = Equal.trans(Nat, M.u256_val(1n+bm, diff), Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), 0n)), M.u256_val(1n+bm, a),
                eq,
                Equal.trans(Nat, Nat.add(M.u256_val(1n+bm, a), Nat.mul(M.u256_radix4(1n+bm), 0n)), Nat.add(M.u256_val(1n+bm, a), 0n), M.u256_val(1n+bm, a),
                  Equal.cong(Nat, Nat, v => Nat.add(M.u256_val(1n+bm, a), v), Nat.mul(M.u256_radix4(1n+bm), 0n), 0n, Arith.mul_zero_r(M.u256_radix4(1n+bm))),
                  Arith.add_zero_r(M.u256_val(1n+bm, a))))
      sub_out_cong(diff, a, 0n, 0n, u256_val_inj(bm, diff, a, hd, ha, eq_va), {==})
    case 1n+brp:
      +b4 = M.u256_radix4(1n+bm)
      +av = M.u256_val(1n+bm, a)
      +dv = M.u256_val(1n+bm, diff)
      h_dv_lt = u256_val_lt_radix4(bm, diff, hd)
      e1 = Equal.trans(Nat, Nat.add(av, Nat.mul(b4, 1n+brp)), Nat.add(av, Nat.add(b4, Nat.mul(b4, brp))), Nat.add(b4, Nat.add(av, Nat.mul(b4, brp))),
             Equal.cong(Nat, Nat, v => Nat.add(av, v), Nat.mul(b4, 1n+brp), Nat.add(b4, Nat.mul(b4, brp)), Arith.mul_succ_r(b4, brp)),
             Equal.trans(Nat, Nat.add(av, Nat.add(b4, Nat.mul(b4, brp))), Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)), Nat.add(b4, Nat.add(av, Nat.mul(b4, brp))),
               Equal.sym(Nat, Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)), Nat.add(av, Nat.add(b4, Nat.mul(b4, brp))), Arith.add_assoc(av, b4, Nat.mul(b4, brp))),
               Equal.trans(Nat, Nat.add(Nat.add(av, b4), Nat.mul(b4, brp)), Nat.add(Nat.add(b4, av), Nat.mul(b4, brp)), Nat.add(b4, Nat.add(av, Nat.mul(b4, brp))),
                 Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b4, brp)), Nat.add(av, b4), Nat.add(b4, av), Arith.add_comm(av, b4)),
                 Arith.add_assoc(b4, av, Nat.mul(b4, brp)))))
      h_le = Equal.trans(Bool, Nat.is_le(b4, dv), Nat.is_le(b4, Nat.add(b4, Nat.add(av, Nat.mul(b4, brp)))), True{},
               Equal.cong(Nat, Bool, v => Nat.is_le(b4, v), dv, Nat.add(b4, Nat.add(av, Nat.mul(b4, brp))), Equal.trans(Nat, dv, Nat.add(av, Nat.mul(b4, 1n+brp)), Nat.add(b4, Nat.add(av, Nat.mul(b4, brp))), eq, e1)),
               Arith.nat_le_add_r(b4, Nat.add(av, Nat.mul(b4, brp))))
      Arith.absurd({M.SubOut{diff, 1n+brp} == M.SubOut{a, 0n} : M.SubRes}, Arith.nat_lt_not_le(dv, b4, h_dv_lt, h_le))

def cancel_sub_unpack(
  +bm: Nat, +a: M.U256, +b: M.U256, +sum: M.U256, +sr: M.SubRes,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  eq_sum: {M.u256_val(1n+bm, sum) == Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Nat},
  psub: {Nat.add(M.u256_val(1n+bm, M.sub_res_val(sr)), M.u256_val(1n+bm, b))
         == Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), M.sub_res_borrow(sr))) : Nat}
        & {M.u256_valid(1n+bm, M.sub_res_val(sr)) == True{} : Bool}
) -> {sr == M.SubOut{a, 0n} : M.SubRes}:
  match sr:
    case M.SubOut{+diff, +br}:
      (eq_sub0, hd) = psub
      eq_sub = Equal.trans(Nat,
                 Nat.add(M.u256_val(1n+bm, diff), M.u256_val(1n+bm, b)),
                 Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), br)),
                 Nat.add(Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)), Nat.mul(M.u256_radix4(1n+bm), br)),
                 eq_sub0,
                 Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(M.u256_radix4(1n+bm), br)), M.u256_val(1n+bm, sum), Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)), eq_sum))
      +dv = M.u256_val(1n+bm, diff)
      +av = M.u256_val(1n+bm, a)
      +bv = M.u256_val(1n+bm, b)
      +b4br = Nat.mul(M.u256_radix4(1n+bm), br)
      e_l = Arith.add_comm(bv, dv)
      e_r1 = Arith.add_assoc(av, bv, b4br)
      e_r2 = Equal.cong(Nat, Nat, v => Nat.add(av, v), Nat.add(bv, b4br), Nat.add(b4br, bv), Arith.add_comm(bv, b4br))
      e_r3 = Equal.sym(Nat, Nat.add(Nat.add(av, b4br), bv), Nat.add(av, Nat.add(b4br, bv)), Arith.add_assoc(av, b4br, bv))
      e_r4 = Arith.add_comm(Nat.add(av, b4br), bv)
      e_r = Equal.trans(Nat, Nat.add(Nat.add(av, bv), b4br), Nat.add(Nat.add(av, b4br), bv), Nat.add(bv, Nat.add(av, b4br)),
              Equal.trans(Nat, Nat.add(Nat.add(av, bv), b4br), Nat.add(av, Nat.add(b4br, bv)), Nat.add(Nat.add(av, b4br), bv),
                Equal.trans(Nat, Nat.add(Nat.add(av, bv), b4br), Nat.add(av, Nat.add(bv, b4br)), Nat.add(av, Nat.add(b4br, bv)), e_r1, e_r2), e_r3), e_r4)
      eq_canc = Arith.add_cancel_l(bv, dv, Nat.add(av, b4br),
                  Equal.trans(Nat, Nat.add(bv, dv), Nat.add(Nat.add(av, bv), b4br), Nat.add(bv, Nat.add(av, b4br)),
                    Equal.trans(Nat, Nat.add(bv, dv), Nat.add(dv, bv), Nat.add(Nat.add(av, bv), b4br), e_l, eq_sub), e_r))
      cancel_from_eq(bm, a, diff, br, ha, hd, eq_canc)

def cancel_go2(
  +bm: Nat, +a: M.U256, +b: M.U256,
  ha: {M.u256_valid(1n+bm, a) == True{} : Bool},
  hb: {M.u256_valid(1n+bm, b) == True{} : Bool},
  hno: {M.add_res_carry(M.u256_add(1n+bm, a, b)) == 0n : Nat},
  padd: {Nat.add(M.u256_val(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))),
                 Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))))
         == Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)) : Nat}
        & {M.u256_valid(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b))) == True{} : Bool}
) -> {M.u256_sub(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b)), b) == M.SubOut{a, 0n} : M.SubRes}:
  (eq_add, h_sum_v) = padd
  +sum = M.add_res_val(M.u256_add(1n+bm, a, b))
  e_z = Equal.trans(Nat, Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))), Nat.mul(M.u256_radix4(1n+bm), 0n), 0n,
          Equal.cong(Nat, Nat, v => Nat.mul(M.u256_radix4(1n+bm), v), M.add_res_carry(M.u256_add(1n+bm, a, b)), 0n, hno),
          Arith.mul_zero_r(M.u256_radix4(1n+bm)))
  eq_sum = Equal.trans(Nat, M.u256_val(1n+bm, sum), Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b)))), Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b)),
             Equal.trans(Nat, M.u256_val(1n+bm, sum), Nat.add(M.u256_val(1n+bm, sum), 0n), Nat.add(M.u256_val(1n+bm, sum), Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b)))),
               Equal.sym(Nat, Nat.add(M.u256_val(1n+bm, sum), 0n), M.u256_val(1n+bm, sum), Arith.add_zero_r(M.u256_val(1n+bm, sum))),
               Equal.cong(Nat, Nat, v => Nat.add(M.u256_val(1n+bm, sum), v), 0n, Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))), Equal.sym(Nat, Nat.mul(M.u256_radix4(1n+bm), M.add_res_carry(M.u256_add(1n+bm, a, b))), 0n, e_z))),
             eq_add)
  cancel_sub_unpack(bm, a, b, sum, M.u256_sub(1n+bm, sum, b), ha, eq_sum, u256_sub_spec(bm, sum, b, h_sum_v, hb))

def cancel_go1(
  +bm: Nat, +a: M.U256, +b: M.U256,
  pas: {M.u256_valid(1n+bm, a) == True{} : Bool} & {M.u256_valid(1n+bm, a) == True{} : Bool},
  pbs: {M.u256_valid(1n+bm, b) == True{} : Bool} & {M.u256_valid(1n+bm, b) == True{} : Bool},
  hno: {M.add_res_carry(M.u256_add(1n+bm, a, b)) == 0n : Nat}
) -> {M.u256_sub(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b)), b) == M.SubOut{a, 0n} : M.SubRes}:
  (ha1, ha2) = pas
  (hb1, hb2) = pbs
  cancel_go2(bm, a, b, ha2, hb2, hno, u256_add_spec(bm, a, b, ha1, hb1))

def u256_add_ov_cancel_go(
  +bm: Nat, +a: M.U256, +b: M.U256,
  pas: {M.u256_valid(1n+bm, a) == True{} : Bool} & {M.u256_valid(1n+bm, a) == True{} : Bool},
  pbs: {M.u256_valid(1n+bm, b) == True{} : Bool} & {M.u256_valid(1n+bm, b) == True{} : Bool}
) -> {Nat.is_gt(M.add_res_carry(M.u256_add(1n+bm, a, b)), 0n) ==
      Nat.is_le(M.u256_radix4(1n+bm), Nat.add(M.u256_val(1n+bm, a), M.u256_val(1n+bm, b))) : Bool}
     & ({M.add_res_carry(M.u256_add(1n+bm, a, b)) == 0n : Nat} ->
        {M.u256_sub(1n+bm, M.add_res_val(M.u256_add(1n+bm, a, b)), b) == M.SubOut{a, 0n} : M.SubRes}):
  (ha1, ha2) = pas
  (hb1, hb2) = pbs
  (u256_overflow_go(bm, a, b, u256_add_spec(bm, a, b, ha1, hb1)),
   hno => cancel_go1(bm, a, b,
     eq_dup(Bool, M.u256_valid(1n+bm, a), True{}, ha2),
     eq_dup(Bool, M.u256_valid(1n+bm, b), True{}, hb2),
     hno))

def Laws.u256_add_overflow_and_cancel(bm, a, b, ha, hb):
  u256_add_ov_cancel_go(bm, a, b,
    eq_dup(Bool, M.u256_valid(1n+bm, a), True{}, ha),
    eq_dup(Bool, M.u256_valid(1n+bm, b), True{}, hb))

# =============================================================================
# Section 3: Laws 5 & 6 — ToBytes32 & ToMinimalBytes
# =============================================================================

def all_lt_app_step(
  +h: Nat, +t: List<&2, Nat>, +ys: List<&2, Nat>, +rad: Nat,
  p: {Nat.is_lt(h, rad) == True{} : Bool} & {M.all_lt(t, rad) == True{} : Bool},
  ih: {M.all_lt(t, rad) == True{} : Bool} -> {M.all_lt(List.append(&2, Nat, t, ys), rad) == True{} : Bool}
) -> {Bool.and(Nat.is_lt(h, rad), M.all_lt(List.append(&2, Nat, t, ys), rad)) == True{} : Bool}:
  (hh, ht) = p
  Arith.bool_and_intro(Nat.is_lt(h, rad), M.all_lt(List.append(&2, Nat, t, ys), rad), hh, ih(ht))

def all_lt_app(+xs: List<&2, Nat>, +ys: List<&2, Nat>, +rad: Nat, hx: {M.all_lt(xs, rad) == True{} : Bool}, hy: {M.all_lt(ys, rad) == True{} : Bool}) -> {M.all_lt(List.append(&2, Nat, xs, ys), rad) == True{} : Bool}:
  match xs:
    case Nil{}:
      hy
    case h <> t:
      all_lt_app_step(h, t, ys, rad, bool_and_split(Nat.is_lt(h, rad), M.all_lt(t, rad), hx),
        ht => all_lt_app(t, ys, rad, ht, hy))

def all_lt_rev_step(
  +h: Nat, +t: List<&2, Nat>, +rad: Nat,
  p: {Nat.is_lt(h, rad) == True{} : Bool} & {M.all_lt(t, rad) == True{} : Bool},
  ih: {M.all_lt(t, rad) == True{} : Bool} -> {M.all_lt(List.reverse(&2, Nat, t), rad) == True{} : Bool}
) -> {M.all_lt(List.reverse.go(&2, Nat, t, [h]), rad) == True{} : Bool}:
  (hh, ht) = p
  e_rev = list_rev_go_app(t, [h])
  h_one = Arith.bool_and_intro(Nat.is_lt(h, rad), True{}, hh, {==})
  h_app = all_lt_app(List.reverse(&2, Nat, t), [h], rad, ih(ht), h_one)
  Equal.trans(Bool, M.all_lt(List.reverse.go(&2, Nat, t, [h]), rad), M.all_lt(List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), rad), True{},
    Equal.cong(List<&2, Nat>, Bool, v => M.all_lt(v, rad), List.reverse.go(&2, Nat, t, [h]), List.append(&2, Nat, List.reverse(&2, Nat, t), [h]), e_rev),
    h_app)

def all_lt_rev(+xs: List<&2, Nat>, +rad: Nat, hx: {M.all_lt(xs, rad) == True{} : Bool}) -> {M.all_lt(List.reverse(&2, Nat, xs), rad) == True{} : Bool}:
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      all_lt_rev_step(h, t, rad, bool_and_split(Nat.is_lt(h, rad), M.all_lt(t, rad), hx),
        ht => all_lt_rev(t, rad, ht))

law from_bytes_be_acc_app:
  for xs: List<&2, Nat>
  for ys: List<&2, Nat>
  for +rad: Nat
  for acc: Nat
  {M.from_bytes_be_acc(List.append(&2, Nat, xs, ys), rad, acc) ==
   M.from_bytes_be_acc(ys, rad, M.from_bytes_be_acc(xs, rad, acc)) : Nat}

def from_bytes_be_acc_app(xs, ys, rad, acc):
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      from_bytes_be_acc_app(t, ys, rad, Nat.add(Nat.mul(acc, rad), h))

law from_bytes_be_rev:
  for +xs: List<&2, Nat>
  for +rad: Nat
  {M.from_bytes_be(rad, List.reverse(&2, Nat, xs)) == M.from_bytes_le(xs, rad) : Nat}

def from_bytes_be_rev(xs, rad):
  match xs:
    case Nil{}:
      {==}
    case +h <> t:
      e1 = Equal.cong(List<&2, Nat>, Nat, v => M.from_bytes_be(rad, v),
             List.reverse.go(&2, Nat, t, [h]),
             List.append(&2, Nat, List.reverse(&2, Nat, t), [h]),
             list_rev_go_app(t, [h]))
      e2 = from_bytes_be_acc_app(List.reverse(&2, Nat, t), [h], rad, 0n)
      e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, rad), h),
             M.from_bytes_be(rad, List.reverse(&2, Nat, t)), M.from_bytes_le(t, rad), from_bytes_be_rev(t, rad))
      e4 = Equal.trans(Nat, Nat.add(Nat.mul(M.from_bytes_le(t, rad), rad), h), Nat.add(Nat.mul(rad, M.from_bytes_le(t, rad)), h), Nat.add(h, Nat.mul(rad, M.from_bytes_le(t, rad))),
             Equal.cong(Nat, Nat, v => Nat.add(v, h), Nat.mul(M.from_bytes_le(t, rad), rad), Nat.mul(rad, M.from_bytes_le(t, rad)), Arith.mul_comm(M.from_bytes_le(t, rad), rad)),
             Arith.add_comm(Nat.mul(rad, M.from_bytes_le(t, rad)), h))
      Equal.trans(Nat,
        M.from_bytes_be(rad, List.reverse.go(&2, Nat, t, [h])),
        Nat.add(Nat.mul(M.from_bytes_le(t, rad), rad), h),
        Nat.add(h, Nat.mul(rad, M.from_bytes_le(t, rad))),
        Equal.trans(Nat,
          M.from_bytes_be(rad, List.reverse.go(&2, Nat, t, [h])),
          Nat.add(Nat.mul(M.from_bytes_be(rad, List.reverse(&2, Nat, t)), rad), h),
          Nat.add(Nat.mul(M.from_bytes_le(t, rad), rad), h),
          Equal.trans(Nat,
            M.from_bytes_be(rad, List.reverse.go(&2, Nat, t, [h])),
            M.from_bytes_be(rad, List.append(&2, Nat, List.reverse(&2, Nat, t), [h])),
            Nat.add(Nat.mul(M.from_bytes_be(rad, List.reverse(&2, Nat, t)), rad), h), e1, e2),
          e3),
        e4)

def to_bytes_le_from_bytes_le_hh(
  +h: Nat, +t: List<&2, Nat>, +rm: Nat,
  ht: {M.all_lt(t, 1n+rm) == True{} : Bool},
  phh: {Nat.is_lt(h, 1n+rm) == True{} : Bool} & {Nat.is_lt(h, 1n+rm) == True{} : Bool},
  ih: {M.all_lt(t, 1n+rm) == True{} : Bool} -> {M.to_bytes_le(List.length(&2, Nat, t), 1n+rm, M.from_bytes_le(t, 1n+rm)) == t : List<&2, Nat>}
) -> {Nat.mod(Nat.add(h, Nat.mul(1n+rm, M.from_bytes_le(t, 1n+rm))), 1n+rm)
      <> M.to_bytes_le(List.length(&2, Nat, t), 1n+rm, Nat.div(Nat.add(h, Nat.mul(1n+rm, M.from_bytes_le(t, 1n+rm))), 1n+rm))
      == h <> t : List<&2, Nat>}:
  (hh1, hh2) = phh
  +rad = {1n+rm : Nat}
  +q = M.from_bytes_le(t, rad)
  +n = Nat.add(h, Nat.mul(rad, q))
  e_n = Equal.trans(Nat, n, Nat.add(Nat.mul(rad, q), h), Nat.add(Nat.mul(q, rad), h),
          Arith.add_comm(h, Nat.mul(rad, q)),
          Equal.cong(Nat, Nat, v => Nat.add(v, h), Nat.mul(rad, q), Nat.mul(q, rad), Arith.mul_comm(rad, q)))
  e_mod = Equal.trans(Nat, Nat.mod(n, rad), Nat.mod(Nat.add(Nat.mul(q, rad), h), rad), h,
            Equal.cong(Nat, Nat, v => Nat.mod(v, rad), n, Nat.add(Nat.mul(q, rad), h), e_n),
            Arith.mod_add_mul(q, h, rm, hh1))
  e_div = Equal.trans(Nat, Nat.div(n, rad), Nat.div(Nat.add(Nat.mul(q, rad), h), rad), q,
            Equal.cong(Nat, Nat, v => Nat.div(v, rad), n, Nat.add(Nat.mul(q, rad), h),
              Equal.trans(Nat, n, Nat.add(Nat.mul(rad, q), h), Nat.add(Nat.mul(q, rad), h),
                Arith.add_comm(h, Nat.mul(rad, q)),
                Equal.cong(Nat, Nat, v => Nat.add(v, h), Nat.mul(rad, q), Nat.mul(q, rad), Arith.mul_comm(rad, q)))),
            Arith.div_add_mul(q, h, rm, hh2))
  e_tl = Equal.trans(List<&2, Nat>,
           M.to_bytes_le(List.length(&2, Nat, t), rad, Nat.div(n, rad)),
           M.to_bytes_le(List.length(&2, Nat, t), rad, q),
           t,
           Equal.cong(Nat, List<&2, Nat>, v => M.to_bytes_le(List.length(&2, Nat, t), rad, v), Nat.div(n, rad), q, e_div),
           ih(ht))
  %e_mod : {Nat.mod(n, rad) <> M.to_bytes_le(List.length(&2, Nat, t), rad, Nat.div(n, rad)) == _ <> t : List<&2, Nat>}
  %e_tl : {Nat.mod(n, rad) <> M.to_bytes_le(List.length(&2, Nat, t), rad, Nat.div(n, rad)) == Nat.mod(n, rad) <> _ : List<&2, Nat>}
  {==}

def to_bytes_le_from_bytes_le_step(
  +h: Nat, +t: List<&2, Nat>, +rm: Nat,
  p: {Nat.is_lt(h, 1n+rm) == True{} : Bool} & {M.all_lt(t, 1n+rm) == True{} : Bool},
  ih: {M.all_lt(t, 1n+rm) == True{} : Bool} -> {M.to_bytes_le(List.length(&2, Nat, t), 1n+rm, M.from_bytes_le(t, 1n+rm)) == t : List<&2, Nat>}
) -> {Nat.mod(Nat.add(h, Nat.mul(1n+rm, M.from_bytes_le(t, 1n+rm))), 1n+rm)
      <> M.to_bytes_le(List.length(&2, Nat, t), 1n+rm, Nat.div(Nat.add(h, Nat.mul(1n+rm, M.from_bytes_le(t, 1n+rm))), 1n+rm))
      == h <> t : List<&2, Nat>}:
  (hh, ht) = p
  to_bytes_le_from_bytes_le_hh(h, t, rm, ht, eq_dup(Bool, Nat.is_lt(h, 1n+rm), True{}, hh), ih)

def to_bytes_le_from_bytes_le(+xs: List<&2, Nat>, +rm: Nat, hlt: {M.all_lt(xs, 1n+rm) == True{} : Bool}) -> {M.to_bytes_le(List.length(&2, Nat, xs), 1n+rm, M.from_bytes_le(xs, 1n+rm)) == xs : List<&2, Nat>}:
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      to_bytes_le_from_bytes_le_step(h, t, rm, bool_and_split(Nat.is_lt(h, 1n+rm), M.all_lt(t, 1n+rm), hlt),
        ht => to_bytes_le_from_bytes_le(t, rm, ht))

law to_bytes_le_len:
  for k: Nat
  for +rad: Nat
  for +n: Nat
  {List.length(&2, Nat, M.to_bytes_le(k, rad, n)) == k : Nat}

def to_bytes_le_len(k, rad, n):
  match k:
    case 0n:
      {==}
    case 1n+kp:
      Equal.cong(Nat, Nat, v => 1n+v, List.length(&2, Nat, M.to_bytes_le(kp, rad, Nat.div(n, rad))), kp,
        to_bytes_le_len(kp, rad, Nat.div(n, rad)))

law from_bytes_le_to_bytes_le:
  for +k: Nat
  for +rm: Nat
  for +n: Nat
  for hlt: {Nat.is_lt(n, Nat.pow(1n+rm, k)) == True{} : Bool}
  {M.from_bytes_le(M.to_bytes_le(k, 1n+rm, n), 1n+rm) == n : Nat}

def from_bytes_le_to_bytes_le(k, rm, n, hlt):
  match k:
    case 0n:
      match n:
        case 0n:
          {==}
        case 1n:
          Arith.absurd({0n == 1n : Nat}, Arith.bool_false_ne_true(hlt))
        case 2n+np:
          Arith.absurd({0n == 2n+np : Nat}, Arith.bool_false_ne_true(hlt))
    case 1n+kp:
      +rad = {1n+rm : Nat}
      h_q_lt = Arith.div_lt_of_lt_mul(n, rm, Nat.pow(rad, kp), hlt)
      e_ih = from_bytes_le_to_bytes_le(kp, rm, Nat.div(n, rad), h_q_lt)
      e1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mod(n, rad), Nat.mul(rad, v)),
             M.from_bytes_le(M.to_bytes_le(kp, rad, Nat.div(n, rad)), rad), Nat.div(n, rad), e_ih)
      e2 = Equal.trans(Nat, Nat.add(Nat.mod(n, rad), Nat.mul(rad, Nat.div(n, rad))), Nat.add(Nat.mul(rad, Nat.div(n, rad)), Nat.mod(n, rad)), Nat.add(Nat.mul(Nat.div(n, rad), rad), Nat.mod(n, rad)),
             Arith.add_comm(Nat.mod(n, rad), Nat.mul(rad, Nat.div(n, rad))),
             Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mod(n, rad)), Nat.mul(rad, Nat.div(n, rad)), Nat.mul(Nat.div(n, rad), rad), Arith.mul_comm(rad, Nat.div(n, rad))))
      Equal.trans(Nat,
        Nat.add(Nat.mod(n, rad), Nat.mul(rad, M.from_bytes_le(M.to_bytes_le(kp, rad, Nat.div(n, rad)), rad))),
        Nat.add(Nat.mul(Nat.div(n, rad), rad), Nat.mod(n, rad)),
        n,
        Equal.trans(Nat,
          Nat.add(Nat.mod(n, rad), Nat.mul(rad, M.from_bytes_le(M.to_bytes_le(kp, rad, Nat.div(n, rad)), rad))),
          Nat.add(Nat.mod(n, rad), Nat.mul(rad, Nat.div(n, rad))),
          Nat.add(Nat.mul(Nat.div(n, rad), rad), Nat.mod(n, rad)), e1, e2),
        Arith.divmod_euclid(n, rm))

def Laws.bytes32_roundtrip_canonical(rm, bs, k, n):
  +rad = {1n+rm : Nat}
  p2 = Equal.trans(Nat, List.length(&2, Nat, M.to_bytes_be(k, rad, n)), List.length(&2, Nat, M.to_bytes_le(k, rad, n)), k,
         list_length_rev(M.to_bytes_le(k, rad, n)), to_bytes_le_len(k, rad, n))
  (hlt =>
    +rbs = List.reverse(&2, Nat, bs)
    e_val = Equal.trans(Nat, M.from_bytes_be(rad, bs), M.from_bytes_be(rad, List.reverse(&2, Nat, rbs)), M.from_bytes_le(rbs, rad),
              Equal.cong(List<&2, Nat>, Nat, v => M.from_bytes_be(rad, v), bs, List.reverse(&2, Nat, rbs), Equal.sym(List<&2, Nat>, List.reverse(&2, Nat, rbs), bs, list_rev_rev(bs))),
              from_bytes_be_rev(rbs, rad))
    e_len = Equal.sym(Nat, List.length(&2, Nat, rbs), List.length(&2, Nat, bs), list_length_rev(bs))
    e_le = Equal.trans(List<&2, Nat>,
             M.to_bytes_le(List.length(&2, Nat, bs), rad, M.from_bytes_be(rad, bs)),
             M.to_bytes_le(List.length(&2, Nat, rbs), rad, M.from_bytes_le(rbs, rad)),
             rbs,
             Equal.trans(List<&2, Nat>,
               M.to_bytes_le(List.length(&2, Nat, bs), rad, M.from_bytes_be(rad, bs)),
               M.to_bytes_le(List.length(&2, Nat, rbs), rad, M.from_bytes_be(rad, bs)),
               M.to_bytes_le(List.length(&2, Nat, rbs), rad, M.from_bytes_le(rbs, rad)),
               Equal.cong(Nat, List<&2, Nat>, l => M.to_bytes_le(l, rad, M.from_bytes_be(rad, bs)), List.length(&2, Nat, bs), List.length(&2, Nat, rbs), e_len),
               Equal.cong(Nat, List<&2, Nat>, v => M.to_bytes_le(List.length(&2, Nat, rbs), rad, v), M.from_bytes_be(rad, bs), M.from_bytes_le(rbs, rad), e_val)),
             to_bytes_le_from_bytes_le(rbs, rm, all_lt_rev(bs, rad, hlt)))
    Equal.trans(List<&2, Nat>,
      List.reverse(&2, Nat, M.to_bytes_le(List.length(&2, Nat, bs), rad, M.from_bytes_be(rad, bs))),
      List.reverse(&2, Nat, rbs),
      bs,
      Equal.cong(List<&2, Nat>, List<&2, Nat>, v => List.reverse(&2, Nat, v), M.to_bytes_le(List.length(&2, Nat, bs), rad, M.from_bytes_be(rad, bs)), rbs, e_le),
      list_rev_rev(bs)),
   (p2,
    hlt =>
      Equal.trans(Nat, M.from_bytes_be(rad, List.reverse(&2, Nat, M.to_bytes_le(k, rad, n))), M.from_bytes_le(M.to_bytes_le(k, rad, n), rad), n,
        from_bytes_be_rev(M.to_bytes_le(k, rad, n), rad),
        from_bytes_le_to_bytes_le(k, rm, n, hlt))))

# Law 6: minimal_bytes_canonical
law all_zero_app:
  for xs: List<&2, Nat>
  for ys: List<&2, Nat>
  for hx: {M.all_zero(xs) == True{} : Bool}
  for hy: {M.all_zero(ys) == True{} : Bool}
  {M.all_zero(List.append(&2, Nat, xs, ys)) == True{} : Bool}

def all_zero_app(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      hy
    case Con{0n, t}:
      all_zero_app(t, ys, hx, hy)
    case Con{1n+_, _}:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hx))

law all_zero_rev:
  for +xs: List<&2, Nat>
  for hx: {M.all_zero(xs) == True{} : Bool}
  {M.all_zero(List.reverse(&2, Nat, xs)) == True{} : Bool}

def all_zero_rev(xs, hx):
  match xs:
    case Nil{}:
      {==}
    case Con{0n, t}:
      e_rev = list_rev_go_app(t, [0n])
      Equal.trans(Bool, M.all_zero(List.reverse.go(&2, Nat, t, [0n])), M.all_zero(List.append(&2, Nat, List.reverse(&2, Nat, t), [0n])), True{},
        Equal.cong(List<&2, Nat>, Bool, M.all_zero, List.reverse.go(&2, Nat, t, [0n]), List.append(&2, Nat, List.reverse(&2, Nat, t), [0n]), e_rev),
        all_zero_app(List.reverse(&2, Nat, t), [0n], all_zero_rev(t, hx), {==}))
    case Con{1n+_, _}:
      Arith.absurd({M.all_zero(List.reverse(&2, Nat, xs)) == True{} : Bool}, Arith.bool_false_ne_true(hx))

law to_bytes_le_zero_all_zero:
  for k: Nat
  for +rm: Nat
  {M.all_zero(M.to_bytes_le(k, 1n+rm, 0n)) == True{} : Bool}

def to_bytes_le_zero_all_zero(k, rm):
  match k:
    case 0n:
      {==}
    case 1n+kp:
      to_bytes_le_zero_all_zero(kp, rm)

law strip_all_zeros:
  for bs: List<&2, Nat>
  for hz: {M.all_zero(bs) == True{} : Bool}
  {M.strip_leading_zeros(bs) == Nil{} : List<&2, Nat>}

def strip_all_zeros(bs, hz):
  match bs:
    case Nil{}:
      {==}
    case Con{0n, rest}:
      strip_all_zeros(rest, hz)
    case Con{1n+p, rest}:
      Arith.absurd({Con{1n+p, rest} == Nil{} : List<&2, Nat>}, Arith.bool_false_ne_true(hz))

law strip_no_leading_zero:
  for bs: List<&2, Nat>
  {M.has_no_leading_zero(M.strip_leading_zeros(bs)) == True{} : Bool}

def strip_no_leading_zero(bs):
  match bs:
    case Nil{}:
      {==}
    case Con{0n, rest}:
      strip_no_leading_zero(rest)
    case Con{1n+_, _}:
      {==}

law from_bytes_be_strip:
  for bs: List<&2, Nat>
  for +rad: Nat
  {M.from_bytes_be(rad, M.strip_leading_zeros(bs)) == M.from_bytes_be(rad, bs) : Nat}

def from_bytes_be_strip(bs, rad):
  match bs:
    case Nil{}:
      {==}
    case Con{0n, rest}:
      from_bytes_be_strip(rest, rad)
    case Con{1n+_, _}:
      {==}

def Laws.minimal_bytes_canonical(k, rm, n):
  (strip_no_leading_zero(M.to_bytes_be(k, 1n+rm, n)),
   (from_bytes_be_strip(M.to_bytes_be(k, 1n+rm, n), 1n+rm),
    strip_all_zeros(M.to_bytes_be(k, 1n+rm, 0n),
      all_zero_rev(M.to_bytes_le(k, 1n+rm, 0n), to_bytes_le_zero_all_zero(k, rm)))))

# =============================================================================
# Section 4: Laws 7 & 8 — Bech32 ConvertBits (5<->8, pad=True)
# =============================================================================

# Compact predecessor constants so 256/128/64/32 never duplicate Succ chains in BendTT
def r31() -> Nat:
  31n

def r63() -> Nat:
  63n

def r127() -> Nat:
  127n

def r255() -> Nat:
  255n

# Scale identities for 40-bit Bech32 chunks (symbolic constants keep BendTT tiny)
law mul_2_256_eq:
  {Nat.mul(2n, M.r256()) == Nat.mul(M.r32(), 16n) : Nat}
def mul_2_256_eq():
  {==}

law mul_4_256_eq:
  {Nat.mul(4n, M.r256()) == Nat.mul(M.r32(), M.r32()) : Nat}
def mul_4_256_eq():
  Equal.sym(Nat, Nat.mul(Nat.mul(4n, 8n), M.r32()), Nat.mul(4n, Nat.mul(8n, M.r32())), Arith.mul_assoc(4n, 8n, M.r32()))

law mul_8_256_eq:
  {Nat.mul(8n, M.r256()) == Nat.mul(M.r64(), M.r32()) : Nat}
def mul_8_256_eq():
  Equal.sym(Nat, Nat.mul(Nat.mul(8n, 8n), M.r32()), Nat.mul(8n, Nat.mul(8n, M.r32())), Arith.mul_assoc(8n, 8n, M.r32()))

law mul_16_256_eq:
  {Nat.mul(16n, M.r256()) == Nat.mul(M.r128(), M.r32()) : Nat}
def mul_16_256_eq():
  Equal.sym(Nat, Nat.mul(Nat.mul(16n, 8n), M.r32()), Nat.mul(16n, Nat.mul(8n, M.r32())), Arith.mul_assoc(16n, 8n, M.r32()))

law mul_32_32_eq_4_256:
  {Nat.mul(M.r32(), M.r32()) == Nat.mul(4n, M.r256()) : Nat}
def mul_32_32_eq_4_256():
  Equal.sym(Nat, Nat.mul(4n, M.r256()), Nat.mul(M.r32(), M.r32()), mul_4_256_eq())

law mul_128_32_eq_16_256:
  {Nat.mul(M.r128(), M.r32()) == Nat.mul(16n, M.r256()) : Nat}
def mul_128_32_eq_16_256():
  Equal.sym(Nat, Nat.mul(16n, M.r256()), Nat.mul(M.r128(), M.r32()), mul_16_256_eq())

law mul_64_32_eq_8_256:
  {Nat.mul(M.r64(), M.r32()) == Nat.mul(8n, M.r256()) : Nat}
def mul_64_32_eq_8_256():
  Equal.sym(Nat, Nat.mul(8n, M.r256()), Nat.mul(M.r64(), M.r32()), mul_8_256_eq())

law mul_16_32_eq_2_256:
  {Nat.mul(16n, M.r32()) == Nat.mul(2n, M.r256()) : Nat}
def mul_16_32_eq_2_256():
  Equal.trans(Nat, Nat.mul(16n, M.r32()), Nat.mul(M.r32(), 16n), Nat.mul(2n, M.r256()),
    Arith.mul_comm(16n, M.r32()), Equal.sym(Nat, Nat.mul(2n, M.r256()), Nat.mul(M.r32(), 16n), mul_2_256_eq()))

law mul_8_256_pack:
  {Nat.mul(8n, M.r256()) == Nat.mul(Nat.mul(M.r32(), M.r32()), 2n) : Nat}
def mul_8_256_pack():
  Equal.trans(Nat, Nat.mul(8n, M.r256()), Nat.mul(M.r64(), M.r32()), Nat.mul(Nat.mul(M.r32(), M.r32()), 2n),
    mul_8_256_eq(),
    Equal.trans(Nat, Nat.mul(M.r64(), M.r32()), Nat.mul(M.r32(), M.r64()), Nat.mul(Nat.mul(M.r32(), M.r32()), 2n),
      Arith.mul_comm(M.r64(), M.r32()),
      Equal.sym(Nat, Nat.mul(Nat.mul(M.r32(), M.r32()), 2n), Nat.mul(M.r32(), M.r64()), Arith.mul_assoc(M.r32(), M.r32(), 2n))))

law mul_16_256_pack:
  {Nat.mul(16n, M.r256()) == Nat.mul(Nat.mul(M.r32(), M.r32()), 4n) : Nat}
def mul_16_256_pack():
  Equal.trans(Nat, Nat.mul(16n, M.r256()), Nat.mul(M.r128(), M.r32()), Nat.mul(Nat.mul(M.r32(), M.r32()), 4n),
    mul_16_256_eq(),
    Equal.trans(Nat, Nat.mul(M.r128(), M.r32()), Nat.mul(M.r32(), M.r128()), Nat.mul(Nat.mul(M.r32(), M.r32()), 4n),
      Arith.mul_comm(M.r128(), M.r32()),
      Equal.sym(Nat, Nat.mul(Nat.mul(M.r32(), M.r32()), 4n), Nat.mul(M.r32(), M.r128()), Arith.mul_assoc(M.r32(), M.r32(), 4n))))

law mul_256_16_eq:
  {Nat.mul(M.r256(), 16n) == Nat.mul(4n, Nat.mul(M.r32(), M.r32())) : Nat}
def mul_256_16_eq():
  Equal.trans(Nat, Nat.mul(M.r256(), 16n), Nat.mul(16n, M.r256()), Nat.mul(4n, Nat.mul(M.r32(), M.r32())),
    Arith.mul_comm(M.r256(), 16n),
    Equal.trans(Nat, Nat.mul(16n, M.r256()), Nat.mul(4n, Nat.mul(4n, M.r256())), Nat.mul(4n, Nat.mul(M.r32(), M.r32())),
      Arith.mul_assoc(4n, 4n, M.r256()),
      Equal.cong(Nat, Nat, v => Nat.mul(4n, v), Nat.mul(4n, M.r256()), Nat.mul(M.r32(), M.r32()), mul_4_256_eq())))

law mul_256_2_eq:
  {Nat.mul(M.r256(), 2n) == Nat.mul(16n, M.r32()) : Nat}
def mul_256_2_eq():
  Equal.trans(Nat, Nat.mul(M.r256(), 2n), Nat.mul(2n, M.r256()), Nat.mul(16n, M.r32()),
    Arith.mul_comm(M.r256(), 2n), Equal.sym(Nat, Nat.mul(16n, M.r32()), Nat.mul(2n, M.r256()), mul_16_32_eq_2_256()))

law mul_256_8_eq:
  {Nat.mul(M.r256(), 8n) == Nat.mul(2n, Nat.mul(M.r32(), M.r32())) : Nat}
def mul_256_8_eq():
  Equal.trans(Nat, Nat.mul(M.r256(), 8n), Nat.mul(8n, M.r256()), Nat.mul(2n, Nat.mul(M.r32(), M.r32())),
    Arith.mul_comm(M.r256(), 8n),
    Equal.trans(Nat, Nat.mul(8n, M.r256()), Nat.mul(2n, Nat.mul(4n, M.r256())), Nat.mul(2n, Nat.mul(M.r32(), M.r32())),
      Arith.mul_assoc(2n, 4n, M.r256()),
      Equal.cong(Nat, Nat, v => Nat.mul(2n, v), Nat.mul(4n, M.r256()), Nat.mul(M.r32(), M.r32()), mul_4_256_eq())))

# Linear step helpers
law lin_combine:
  for +a: Nat
  for +k: Nat
  for +r: Nat
  for +m: Nat
  for +d: Nat
  {Nat.add(Nat.mul(Nat.add(Nat.mul(a, k), r), m), d) ==
   Nat.add(Nat.mul(a, Nat.mul(k, m)), Nat.add(Nat.mul(r, m), d)) : Nat}

def lin_combine(a, k, r, m, d):
  e1 = Equal.cong(Nat, Nat, v => Nat.add(v, d), Nat.mul(Nat.add(Nat.mul(a, k), r), m), Nat.add(Nat.mul(Nat.mul(a, k), m), Nat.mul(r, m)),
         Arith.mul_add_distr_r(Nat.mul(a, k), r, m))
  e2 = Arith.add_assoc(Nat.mul(Nat.mul(a, k), m), Nat.mul(r, m), d)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.add(Nat.mul(r, m), d)), Nat.mul(Nat.mul(a, k), m), Nat.mul(a, Nat.mul(k, m)), Arith.mul_assoc(a, k, m))
  Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(a, k), r), m), d), Nat.add(Nat.mul(Nat.mul(a, k), m), Nat.add(Nat.mul(r, m), d)), Nat.add(Nat.mul(a, Nat.mul(k, m)), Nat.add(Nat.mul(r, m), d)),
    Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(a, k), r), m), d), Nat.add(Nat.add(Nat.mul(Nat.mul(a, k), m), Nat.mul(r, m)), d), Nat.add(Nat.mul(Nat.mul(a, k), m), Nat.add(Nat.mul(r, m), d)), e1, e2),
    e3)

law lin_pack1:
  for +a: Nat
  for +s1: Nat
  for +s2: Nat
  for +g: Nat
  for +r: Nat
  {Nat.add(Nat.mul(a, Nat.mul(s1, s2)), Nat.add(Nat.mul(g, s2), r)) ==
   Nat.add(Nat.mul(Nat.add(Nat.mul(a, s1), g), s2), r) : Nat}

def lin_pack1(a, s1, s2, g, r):
  Equal.sym(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(a, s1), g), s2), r), Nat.add(Nat.mul(a, Nat.mul(s1, s2)), Nat.add(Nat.mul(g, s2), r)),
    lin_combine(a, s1, g, s2, r))

law lin_pack2:
  for +a: Nat
  for +g1: Nat
  for +g2: Nat
  for +sh: Nat
  for +r: Nat
  {Nat.add(Nat.mul(a, Nat.mul(Nat.mul(M.r32(), M.r32()), sh)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), sh), r)) ==
   Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(a, M.r32()), g1), M.r32()), g2), sh), r) : Nat}

def lin_pack2(a, g1, g2, sh, r):
  +t = M.r32()
  e1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a, v), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r)),
         Nat.mul(Nat.mul(t, t), sh), Nat.mul(t, Nat.mul(t, sh)), Arith.mul_assoc(t, t, sh))
  e2 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a, Nat.mul(t, Nat.mul(t, sh))), v),
         Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r),
         Nat.add(Nat.mul(g1, Nat.mul(t, sh)), Nat.add(Nat.mul(g2, sh), r)),
         lin_combine(g1, t, g2, sh, r))
  e3 = lin_pack1(a, t, Nat.mul(t, sh), g1, Nat.add(Nat.mul(g2, sh), r))
  e4 = lin_pack1(Nat.add(Nat.mul(a, t), g1), t, sh, g2, r)
  Equal.trans(Nat,
    Nat.add(Nat.mul(a, Nat.mul(Nat.mul(t, t), sh)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r)),
    Nat.add(Nat.mul(Nat.add(Nat.mul(a, t), g1), Nat.mul(t, sh)), Nat.add(Nat.mul(g2, sh), r)),
    Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(a, t), g1), t), g2), sh), r),
    Equal.trans(Nat,
      Nat.add(Nat.mul(a, Nat.mul(Nat.mul(t, t), sh)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r)),
      Nat.add(Nat.mul(a, Nat.mul(t, Nat.mul(t, sh))), Nat.add(Nat.mul(g1, Nat.mul(t, sh)), Nat.add(Nat.mul(g2, sh), r))),
      Nat.add(Nat.mul(Nat.add(Nat.mul(a, t), g1), Nat.mul(t, sh)), Nat.add(Nat.mul(g2, sh), r)),
      Equal.trans(Nat,
        Nat.add(Nat.mul(a, Nat.mul(Nat.mul(t, t), sh)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r)),
        Nat.add(Nat.mul(a, Nat.mul(t, Nat.mul(t, sh))), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), sh), r)),
        Nat.add(Nat.mul(a, Nat.mul(t, Nat.mul(t, sh))), Nat.add(Nat.mul(g1, Nat.mul(t, sh)), Nat.add(Nat.mul(g2, sh), r))),
        e1, e2),
      e3),
    e4)

law step_bound:
  for +a: Nat
  for +b: Nat
  for +m: Nat
  for +bp: Nat
  for ha: {Nat.is_lt(a, m) == True{} : Bool}
  for hb: {Nat.is_lt(b, 1n+bp) == True{} : Bool}
  {Nat.is_lt(Nat.add(Nat.mul(a, 1n+bp), b), Nat.mul(m, 1n+bp)) == True{} : Bool}

def step_bound(a, b, m, bp, ha, hb):
  +rad = {1n+bp : Nat}
  h_horner = Arith.nat_horner_lt(b, a, bp, m, hb, ha)
  e_l = Equal.trans(Nat, Nat.add(Nat.mul(a, rad), b), Nat.add(Nat.mul(rad, a), b), Nat.add(b, Nat.mul(rad, a)),
          Equal.cong(Nat, Nat, v => Nat.add(v, b), Nat.mul(a, rad), Nat.mul(rad, a), Arith.mul_comm(a, rad)),
          Arith.add_comm(Nat.mul(rad, a), b))
  e_r = Arith.mul_comm(m, rad)
  Equal.trans(Bool, Nat.is_lt(Nat.add(Nat.mul(a, rad), b), Nat.mul(m, rad)), Nat.is_lt(Nat.add(b, Nat.mul(rad, a)), Nat.mul(rad, m)), True{},
    Equal.trans(Bool, Nat.is_lt(Nat.add(Nat.mul(a, rad), b), Nat.mul(m, rad)), Nat.is_lt(Nat.add(b, Nat.mul(rad, a)), Nat.mul(m, rad)), Nat.is_lt(Nat.add(b, Nat.mul(rad, a)), Nat.mul(rad, m)),
      Equal.cong(Nat, Bool, v => Nat.is_lt(v, Nat.mul(m, rad)), Nat.add(Nat.mul(a, rad), b), Nat.add(b, Nat.mul(rad, a)), e_l),
      Equal.cong(Nat, Bool, v => Nat.is_lt(Nat.add(b, Nat.mul(rad, a)), v), Nat.mul(m, rad), Nat.mul(rad, m), e_r)),
    h_horner)

law drain_euc:
  for +x: Nat
  for +shp: Nat
  for +mp: Nat
  for hlt: {Nat.is_lt(x, Nat.mul(1n+shp, 1n+mp)) == True{} : Bool}
  {Nat.add(Nat.mul(Nat.mod(Nat.div(x, 1n+shp), 1n+mp), 1n+shp), Nat.mod(x, 1n+shp)) == x : Nat}

def drain_euc(x, shp, mp, hlt):
  +sh = {1n+shp : Nat}
  +m = {1n+mp : Nat}
  h_q_lt = Arith.div_lt_of_lt_mul(x, shp, m, hlt)
  e_mod = Arith.mod_small(Nat.div(x, sh), mp, h_q_lt)
  Equal.trans(Nat,
    Nat.add(Nat.mul(Nat.mod(Nat.div(x, sh), m), sh), Nat.mod(x, sh)),
    Nat.add(Nat.mul(Nat.div(x, sh), sh), Nat.mod(x, sh)),
    x,
    Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, sh), Nat.mod(x, sh)), Nat.mod(Nat.div(x, sh), m), Nat.div(x, sh), e_mod),
    Arith.divmod_euclid(x, shp))

# Modular 1-step combinators for 8->5 and 5->8 (keeps every BendTT def < 5 KB!)
law enc_step1:
  for +vp: Nat
  for +wp: Nat
  for +k: Nat
  for +ap: Nat
  for +b: Nat
  for +g: Nat
  for +s2: Nat
  for +an: Nat
  for eq_p: {vp == Nat.add(Nat.mul(wp, k), ap) : Nat}
  for eq_s: {Nat.add(Nat.mul(g, s2), an) == Nat.add(Nat.mul(ap, M.r256()), b) : Nat}
  for eq_k: {Nat.mul(k, M.r256()) == Nat.mul(M.r32(), s2) : Nat}
  {Nat.add(Nat.mul(vp, M.r256()), b) == Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g), s2), an) : Nat}

def enc_step1(vp, wp, k, ap, b, g, s2, an, eq_p, eq_s, eq_k):
  +y = Nat.add(Nat.mul(ap, M.r256()), b)
  e1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, M.r256()), b), vp, Nat.add(Nat.mul(wp, k), ap), eq_p)
  e2 = lin_combine(wp, k, ap, M.r256(), b)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, v), y), Nat.mul(k, M.r256()), Nat.mul(M.r32(), s2), eq_k)
  e4 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, Nat.mul(M.r32(), s2)), v), y, Nat.add(Nat.mul(g, s2), an), Equal.sym(Nat, Nat.add(Nat.mul(g, s2), an), y, eq_s))
  e5 = lin_pack1(wp, M.r32(), s2, g, an)
  Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(M.r32(), s2)), Nat.add(Nat.mul(g, s2), an)), Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g), s2), an),
    Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), Nat.add(Nat.mul(wp, Nat.mul(M.r32(), s2)), Nat.add(Nat.mul(g, s2), an)),
      Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(Nat.add(Nat.mul(wp, k), ap), M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), e1, e2),
      Equal.trans(Nat, Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), Nat.add(Nat.mul(wp, Nat.mul(M.r32(), s2)), y), Nat.add(Nat.mul(wp, Nat.mul(M.r32(), s2)), Nat.add(Nat.mul(g, s2), an)), e3, e4)),
    e5)

law enc_step2:
  for +vp: Nat
  for +wp: Nat
  for +k: Nat
  for +ap: Nat
  for +b: Nat
  for +g1: Nat
  for +g2: Nat
  for +s2: Nat
  for +an: Nat
  for eq_p: {vp == Nat.add(Nat.mul(wp, k), ap) : Nat}
  for eq_s: {Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an) == Nat.add(Nat.mul(ap, M.r256()), b) : Nat}
  for eq_k: {Nat.mul(k, M.r256()) == Nat.mul(Nat.mul(M.r32(), M.r32()), s2) : Nat}
  {Nat.add(Nat.mul(vp, M.r256()), b) == Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g1), M.r32()), g2), s2), an) : Nat}

def enc_step2(vp, wp, k, ap, b, g1, g2, s2, an, eq_p, eq_s, eq_k):
  +y = Nat.add(Nat.mul(ap, M.r256()), b)
  +t2 = Nat.mul(M.r32(), M.r32())
  e1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, M.r256()), b), vp, Nat.add(Nat.mul(wp, k), ap), eq_p)
  e2 = lin_combine(wp, k, ap, M.r256(), b)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, v), y), Nat.mul(k, M.r256()), Nat.mul(t2, s2), eq_k)
  e4 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, Nat.mul(t2, s2)), v), y, Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an), Equal.sym(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an), y, eq_s))
  e5 = lin_pack2(wp, g1, g2, s2, an)
  Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(t2, s2)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an)), Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g1), M.r32()), g2), s2), an),
    Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), Nat.add(Nat.mul(wp, Nat.mul(t2, s2)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an)),
      Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(Nat.add(Nat.mul(wp, k), ap), M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), e1, e2),
      Equal.trans(Nat, Nat.add(Nat.mul(wp, Nat.mul(k, M.r256())), y), Nat.add(Nat.mul(wp, Nat.mul(t2, s2)), y), Nat.add(Nat.mul(wp, Nat.mul(t2, s2)), Nat.add(Nat.mul(Nat.add(Nat.mul(g1, M.r32()), g2), s2), an)), e3, e4)),
    e5)

law enc_step2_final:
  for +vp: Nat
  for +wp: Nat
  for +ap: Nat
  for +b: Nat
  for +g1: Nat
  for +g2: Nat
  for eq_p: {vp == Nat.add(Nat.mul(wp, 4n), ap) : Nat}
  for eq_s: {Nat.add(Nat.mul(g1, M.r32()), g2) == Nat.add(Nat.mul(ap, M.r256()), b) : Nat}
  {Nat.add(Nat.mul(vp, M.r256()), b) == Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g1), M.r32()), g2) : Nat}

def enc_step2_final(vp, wp, ap, b, g1, g2, eq_p, eq_s):
  +y = Nat.add(Nat.mul(ap, M.r256()), b)
  +t2 = Nat.mul(M.r32(), M.r32())
  e1 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, M.r256()), b), vp, Nat.add(Nat.mul(wp, 4n), ap), eq_p)
  e2 = lin_combine(wp, 4n, ap, M.r256(), b)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, v), y), Nat.mul(4n, M.r256()), t2, mul_4_256_eq())
  e4 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(wp, t2), v), y, Nat.add(Nat.mul(g1, M.r32()), g2), Equal.sym(Nat, Nat.add(Nat.mul(g1, M.r32()), g2), y, eq_s))
  e5 = lin_pack1(wp, M.r32(), M.r32(), g1, g2)
  Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, t2), Nat.add(Nat.mul(g1, M.r32()), g2)), Nat.add(Nat.mul(Nat.add(Nat.mul(wp, M.r32()), g1), M.r32()), g2),
    Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(4n, M.r256())), y), Nat.add(Nat.mul(wp, t2), Nat.add(Nat.mul(g1, M.r32()), g2)),
      Equal.trans(Nat, Nat.add(Nat.mul(vp, M.r256()), b), Nat.add(Nat.mul(Nat.add(Nat.mul(wp, 4n), ap), M.r256()), b), Nat.add(Nat.mul(wp, Nat.mul(4n, M.r256())), y), e1, e2),
      Equal.trans(Nat, Nat.add(Nat.mul(wp, Nat.mul(4n, M.r256())), y), Nat.add(Nat.mul(wp, t2), y), Nat.add(Nat.mul(wp, t2), Nat.add(Nat.mul(g1, M.r32()), g2)), e3, e4)),
    e5)

law dec_step1:
  for +bp: Nat
  for +gp: Nat
  for +k: Nat
  for +rp: Nat
  for +o: Nat
  for +rn: Nat
  for +sh: Nat
  for +g: Nat
  for eq_p: {Nat.add(Nat.mul(bp, k), rp) == gp : Nat}
  for eq_s: {Nat.add(Nat.mul(o, sh), rn) == Nat.add(Nat.mul(rp, M.r32()), g) : Nat}
  for eq_k: {Nat.mul(M.r256(), sh) == Nat.mul(k, M.r32()) : Nat}
  {Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn) == Nat.add(Nat.mul(gp, M.r32()), g) : Nat}

def dec_step1(bp, gp, k, rp, o, rn, sh, g, eq_p, eq_s, eq_k):
  e1 = lin_combine(bp, M.r256(), o, sh, rn)
  e2 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(bp, v), Nat.add(Nat.mul(o, sh), rn)), Nat.mul(M.r256(), sh), Nat.mul(k, M.r32()), eq_k)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(bp, Nat.mul(k, M.r32())), v), Nat.add(Nat.mul(o, sh), rn), Nat.add(Nat.mul(rp, M.r32()), g), eq_s)
  e4 = lin_pack1(bp, k, M.r32(), rp, g)
  e5 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, M.r32()), g), Nat.add(Nat.mul(bp, k), rp), gp, eq_p)
  Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), M.r32()), g), Nat.add(Nat.mul(gp, M.r32()), g),
    Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(bp, Nat.mul(k, M.r32())), Nat.add(Nat.mul(rp, M.r32()), g)), Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), M.r32()), g),
      Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(bp, Nat.mul(M.r256(), sh)), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, M.r32())), Nat.add(Nat.mul(rp, M.r32()), g)),
        e1, Equal.trans(Nat, Nat.add(Nat.mul(bp, Nat.mul(M.r256(), sh)), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, M.r32())), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, M.r32())), Nat.add(Nat.mul(rp, M.r32()), g)), e2, e3)),
      e4),
    e5)

law dec_step2:
  for +bp: Nat
  for +gp: Nat
  for +k: Nat
  for +rp: Nat
  for +o: Nat
  for +rn: Nat
  for +sh: Nat
  for +g1: Nat
  for +g2: Nat
  for eq_p: {Nat.add(Nat.mul(bp, k), rp) == gp : Nat}
  for eq_s: {Nat.add(Nat.mul(o, sh), rn) == Nat.add(Nat.mul(Nat.add(Nat.mul(rp, M.r32()), g1), M.r32()), g2) : Nat}
  for eq_k: {Nat.mul(M.r256(), sh) == Nat.mul(k, Nat.mul(M.r32(), M.r32())) : Nat}
  {Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn) == Nat.add(Nat.mul(Nat.add(Nat.mul(gp, M.r32()), g1), M.r32()), g2) : Nat}

def dec_step2(bp, gp, k, rp, o, rn, sh, g1, g2, eq_p, eq_s, eq_k):
  +t = M.r32()
  +t2 = Nat.mul(t, t)
  e1 = lin_combine(bp, M.r256(), o, sh, rn)
  e2 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(bp, v), Nat.add(Nat.mul(o, sh), rn)), Nat.mul(M.r256(), sh), Nat.mul(k, t2), eq_k)
  e3 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(bp, Nat.mul(k, t2)), v), Nat.add(Nat.mul(o, sh), rn), Nat.add(Nat.mul(Nat.add(Nat.mul(rp, t), g1), t), g2), eq_s)
  e4 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(bp, Nat.mul(k, t2)), v), Nat.add(Nat.mul(Nat.add(Nat.mul(rp, t), g1), t), g2), Nat.add(Nat.mul(rp, t2), Nat.add(Nat.mul(g1, t), g2)), lin_combine(rp, t, g1, t, g2))
  e5 = lin_pack1(bp, k, t2, rp, Nat.add(Nat.mul(g1, t), g2))
  e6 = lin_pack1(Nat.add(Nat.mul(bp, k), rp), t, t, g1, g2)
  e7 = Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(Nat.add(Nat.mul(v, t), g1), t), g2), Nat.add(Nat.mul(bp, k), rp), gp, eq_p)
  Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), t), g1), t), g2), Nat.add(Nat.mul(Nat.add(Nat.mul(gp, t), g1), t), g2),
    Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(rp, t2), Nat.add(Nat.mul(g1, t), g2))), Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), t), g1), t), g2),
      Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(Nat.add(Nat.mul(rp, t), g1), t), g2)), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(rp, t2), Nat.add(Nat.mul(g1, t), g2))),
        Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(bp, M.r256()), o), sh), rn), Nat.add(Nat.mul(bp, Nat.mul(M.r256(), sh)), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(Nat.add(Nat.mul(rp, t), g1), t), g2)),
          e1, Equal.trans(Nat, Nat.add(Nat.mul(bp, Nat.mul(M.r256(), sh)), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(o, sh), rn)), Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(Nat.add(Nat.mul(rp, t), g1), t), g2)), e2, e3)),
        e4),
      Equal.trans(Nat, Nat.add(Nat.mul(bp, Nat.mul(k, t2)), Nat.add(Nat.mul(rp, t2), Nat.add(Nat.mul(g1, t), g2))), Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), t2), Nat.add(Nat.mul(g1, t), g2)), Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(bp, k), rp), t), g1), t), g2), e5, e6)),
    e7)

def val5(b0: Nat, b1: Nat, b2: Nat, b3: Nat, b4: Nat) -> Nat:
  +r = M.r256()
  Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(b0, r), b1), r), b2), r), b3), r), b4)

def val8(g0: Nat, g1: Nat, g2: Nat, g3: Nat, g4: Nat, g5: Nat, g6: Nat, g7: Nat) -> Nat:
  +t = M.r32()
  Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(g0, t), g1), t), g2), t), g3), t), g4), t), g5), t), g6), t), g7)

# Compact val5 injectivity using M.r256() & r255()
def val5_inj_fin(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat, +a4: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat,
  e4: {a4 == b4 : Nat}, e3: {a3 == b3 : Nat}, e2: {a2 == b2 : Nat},
  p10: {a1 == b1 : Nat} & {a0 == b0 : Nat},
  rest: List<&2, Nat>
) -> {a0 <> a1 <> a2 <> a3 <> a4 <> rest == b0 <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}:
  (e1, e0) = p10
  %e0 : {a0 <> a1 <> a2 <> a3 <> a4 <> rest == _ <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}
  %e1 : {a0 <> a1 <> a2 <> a3 <> a4 <> rest == a0 <> _ <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}
  %e2 : {a0 <> a1 <> a2 <> a3 <> a4 <> rest == a0 <> a1 <> _ <> b3 <> b4 <> rest : List<&2, Nat>}
  %e3 : {a0 <> a1 <> a2 <> a3 <> a4 <> rest == a0 <> a1 <> a2 <> _ <> b4 <> rest : List<&2, Nat>}
  %e4 : {a0 <> a1 <> a2 <> a3 <> a4 <> rest == a0 <> a1 <> a2 <> a3 <> _ <> rest : List<&2, Nat>}
  {==}

def val5_inj_p2(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat, +a4: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat,
  e4: {a4 == b4 : Nat}, e3: {a3 == b3 : Nat},
  ha1: {Nat.is_lt(a1, M.r256()) == True{} : Bool}, hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  p2: {a2 == b2 : Nat} & {Nat.add(Nat.mul(a0, M.r256()), a1) == Nat.add(Nat.mul(b0, M.r256()), b1) : Nat},
  rest: List<&2, Nat>
) -> {a0 <> a1 <> a2 <> a3 <> a4 <> rest == b0 <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}:
  (e2, eq1) = p2
  val5_inj_fin(a0, a1, a2, a3, a4, b0, b1, b2, b3, b4, e4, e3, e2,
    euclid_step_both(a0, b0, r255(), a1, b1, ha1, hb1, eq1), rest)

def val5_inj_p3(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat, +a4: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat,
  e4: {a4 == b4 : Nat},
  ha2: {Nat.is_lt(a2, M.r256()) == True{} : Bool}, hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  ha1: {Nat.is_lt(a1, M.r256()) == True{} : Bool}, hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  p3: {a3 == b3 : Nat} & {Nat.add(Nat.mul(Nat.add(Nat.mul(a0, M.r256()), a1), M.r256()), a2) == Nat.add(Nat.mul(Nat.add(Nat.mul(b0, M.r256()), b1), M.r256()), b2) : Nat},
  rest: List<&2, Nat>
) -> {a0 <> a1 <> a2 <> a3 <> a4 <> rest == b0 <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}:
  (e3, eq2) = p3
  val5_inj_p2(a0, a1, a2, a3, a4, b0, b1, b2, b3, b4, e4, e3, ha1, hb1,
    euclid_step_both(Nat.add(Nat.mul(a0, M.r256()), a1), Nat.add(Nat.mul(b0, M.r256()), b1), r255(), a2, b2, ha2, hb2, eq2), rest)

def val5_inj_p4(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat, +a4: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat,
  ha3: {Nat.is_lt(a3, M.r256()) == True{} : Bool}, hb3: {Nat.is_lt(b3, M.r256()) == True{} : Bool},
  ha2: {Nat.is_lt(a2, M.r256()) == True{} : Bool}, hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  ha1: {Nat.is_lt(a1, M.r256()) == True{} : Bool}, hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  p4: {a4 == b4 : Nat} & {Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(a0, M.r256()), a1), M.r256()), a2), M.r256()), a3)
                          == Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(b0, M.r256()), b1), M.r256()), b2), M.r256()), b3) : Nat},
  rest: List<&2, Nat>
) -> {a0 <> a1 <> a2 <> a3 <> a4 <> rest == b0 <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}:
  (e4, eq3) = p4
  val5_inj_p3(a0, a1, a2, a3, a4, b0, b1, b2, b3, b4, e4, ha2, hb2, ha1, hb1,
    euclid_step_both(
      Nat.add(Nat.mul(Nat.add(Nat.mul(a0, M.r256()), a1), M.r256()), a2),
      Nat.add(Nat.mul(Nat.add(Nat.mul(b0, M.r256()), b1), M.r256()), b2),
      r255(), a3, b3, ha3, hb3, eq3), rest)

def val5_inj(
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat, +a4: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat,
  ha4: {Nat.is_lt(a4, M.r256()) == True{} : Bool}, hb4: {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  ha3: {Nat.is_lt(a3, M.r256()) == True{} : Bool}, hb3: {Nat.is_lt(b3, M.r256()) == True{} : Bool},
  ha2: {Nat.is_lt(a2, M.r256()) == True{} : Bool}, hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  ha1: {Nat.is_lt(a1, M.r256()) == True{} : Bool}, hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  eq: {val5(a0, a1, a2, a3, a4) == val5(b0, b1, b2, b3, b4) : Nat},
  rest: List<&2, Nat>
) -> {a0 <> a1 <> a2 <> a3 <> a4 <> rest == b0 <> b1 <> b2 <> b3 <> b4 <> rest : List<&2, Nat>}:
  val5_inj_p4(a0, a1, a2, a3, a4, b0, b1, b2, b3, b4, ha3, hb3, ha2, hb2, ha1, hb1,
    euclid_step_both(
      Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(a0, M.r256()), a1), M.r256()), a2), M.r256()), a3),
      Nat.add(Nat.mul(Nat.add(Nat.mul(Nat.add(Nat.mul(b0, M.r256()), b1), M.r256()), b2), M.r256()), b3),
      r255(), a4, b4, ha4, hb4, eq), rest)

# Tiny step-by-step 5-byte -> 8-group -> 5-byte roundtrip (ZERO nested mod/div in types!)
def chunk5_dec_finish(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  +g0: Nat, +g1: Nat, +g2: Nat, +g3: Nat, +g4: Nat, +g5: Nat, +g6: Nat, +g7: Nat,
  +o0: Nat, +o1: Nat, +o2: Nat, +o3: Nat, +o4: Nat,
  +r0: Nat, +r1: Nat, +r2: Nat, +r3: Nat,
  eq_enc: {val5(b0, b1, b2, b3, b4) == val8(g0, g1, g2, g3, g4, g5, g6, g7) : Nat},
  eq_o0: {Nat.add(Nat.mul(o0, 4n), r0) == Nat.add(Nat.mul(g0, M.r32()), g1) : Nat},
  eq_o1: {Nat.add(Nat.mul(o1, 16n), r1) == Nat.add(Nat.mul(Nat.add(Nat.mul(r0, M.r32()), g2), M.r32()), g3) : Nat},
  eq_o2: {Nat.add(Nat.mul(o2, 2n), r2) == Nat.add(Nat.mul(r1, M.r32()), g4) : Nat},
  eq_o3: {Nat.add(Nat.mul(o3, 8n), r3) == Nat.add(Nat.mul(Nat.add(Nat.mul(r2, M.r32()), g5), M.r32()), g6) : Nat},
  eq_o4: {o4 == Nat.add(Nat.mul(r3, M.r32()), g7) : Nat},
  ho4: {Nat.is_lt(o4, M.r256()) == True{} : Bool}, hb4: {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  ho3: {Nat.is_lt(o3, M.r256()) == True{} : Bool}, hb3: {Nat.is_lt(b3, M.r256()) == True{} : Bool},
  ho2: {Nat.is_lt(o2, M.r256()) == True{} : Bool}, hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  ho1: {Nat.is_lt(o1, M.r256()) == True{} : Bool}, hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool}
) -> {o0 <> o1 <> o2 <> o3 <> o4 <> tail == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  +t = M.r32()
  +g01 = Nat.add(Nat.mul(g0, t), g1)
  +g0123 = Nat.add(Nat.mul(Nat.add(Nat.mul(g01, t), g2), t), g3)
  +g04 = Nat.add(Nat.mul(g0123, t), g4)
  +g06 = Nat.add(Nat.mul(Nat.add(Nat.mul(g04, t), g5), t), g6)
  +b01 = Nat.add(Nat.mul(o0, M.r256()), o1)
  +b012 = Nat.add(Nat.mul(b01, M.r256()), o2)
  +b0123 = Nat.add(Nat.mul(b012, M.r256()), o3)
  e_L1 = dec_step2(o0, g01, 4n, r0, o1, r1, 16n, g2, g3, eq_o0, eq_o1, mul_256_16_eq())
  e_L2 = dec_step1(b01, g0123, 16n, r1, o2, r2, 2n, g4, e_L1, eq_o2, mul_256_2_eq())
  e_L3 = dec_step2(b012, g04, 2n, r2, o3, r3, 8n, g5, g6, e_L2, eq_o3, mul_256_8_eq())
  e_L4 = Equal.trans(Nat, Nat.add(Nat.mul(b0123, M.r256()), o4), Nat.add(Nat.mul(Nat.add(Nat.mul(b0123, 8n), r3), t), g7), Nat.add(Nat.mul(g06, t), g7),
           Equal.trans(Nat, Nat.add(Nat.mul(b0123, M.r256()), o4), Nat.add(Nat.mul(b0123, Nat.mul(8n, t)), Nat.add(Nat.mul(r3, t), g7)), Nat.add(Nat.mul(Nat.add(Nat.mul(b0123, 8n), r3), t), g7),
             Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(b0123, M.r256()), v), o4, Nat.add(Nat.mul(r3, t), g7), eq_o4),
             lin_pack1(b0123, 8n, t, r3, g7)),
           Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(v, t), g7), Nat.add(Nat.mul(b0123, 8n), r3), g06, e_L3))
  eq_val5 = Equal.trans(Nat, val5(o0, o1, o2, o3, o4), val8(g0, g1, g2, g3, g4, g5, g6, g7), val5(b0, b1, b2, b3, b4),
              e_L4, Equal.sym(Nat, val5(b0, b1, b2, b3, b4), val8(g0, g1, g2, g3, g4, g5, g6, g7), eq_enc))
  val5_inj(o0, o1, o2, o3, o4, b0, b1, b2, b3, b4, ho4, hb4, ho3, hb3, ho2, hb2, ho1, hb1, eq_val5, tail)

def chunk5_dec_run(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  +g0: Nat, +g1: Nat, +g2: Nat, +g3: Nat, +g4: Nat, +g5: Nat, +g6: Nat, +g7: Nat,
  +enc_tail_raw: List<&2, Nat>,
  h0: {Nat.is_lt(g0, M.r32()) == True{} : Bool}, h1: {Nat.is_lt(g1, M.r32()) == True{} : Bool},
  h2: {Nat.is_lt(g2, M.r32()) == True{} : Bool}, h3: {Nat.is_lt(g3, M.r32()) == True{} : Bool},
  h4: {Nat.is_lt(g4, M.r32()) == True{} : Bool}, h5: {Nat.is_lt(g5, M.r32()) == True{} : Bool},
  h6: {Nat.is_lt(g6, M.r32()) == True{} : Bool}, h7: {Nat.is_lt(g7, M.r32()) == True{} : Bool},
  hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool}, hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  hb3: {Nat.is_lt(b3, M.r256()) == True{} : Bool}, hb4: {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  eq_enc: {val5(b0, b1, b2, b3, b4) == val8(g0, g1, g2, g3, g4, g5, g6, g7) : Nat},
  e_enc_tail: {enc_tail_raw == M.bech32_encode_groups(tail) : List<&2, Nat>},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> enc_tail_raw)
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  +t = M.r32()
  +r = M.r256()
  +x1 = Nat.add(Nat.mul(g0, t), g1)
  +o0 = Nat.mod(Nat.div(x1, 4n), r)
  +r0 = Nat.mod(x1, 4n)
  hx1 = Equal.trans(Bool, Nat.is_lt(x1, Nat.mul(4n, r)), Nat.is_lt(x1, Nat.mul(t, t)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(x1, v), Nat.mul(4n, r), Nat.mul(t, t), mul_4_256_eq()),
          step_bound(g0, g1, t, r31(), h0, h1))
  eq_o0 = drain_euc(x1, 3n, r255(), hx1)
  +x2a = Nat.add(Nat.mul(r0, t), g2)
  +x2 = Nat.add(Nat.mul(x2a, t), g3)
  +o1 = Nat.mod(Nat.div(x2, 16n), r)
  +r1 = Nat.mod(x2, 16n)
  hx2a = step_bound(r0, g2, 4n, r31(), Arith.divmod_rem_lt(x1, 3n), h2)
  hx2 = Equal.trans(Bool, Nat.is_lt(x2, Nat.mul(16n, r)), Nat.is_lt(x2, Nat.mul(M.r128(), t)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(x2, v), Nat.mul(16n, r), Nat.mul(M.r128(), t), mul_16_256_eq()),
          step_bound(x2a, g3, M.r128(), r31(), hx2a, h3))
  eq_o1 = drain_euc(x2, 15n, r255(), hx2)
  +x3 = Nat.add(Nat.mul(r1, t), g4)
  +o2 = Nat.mod(Nat.div(x3, 2n), r)
  +r2 = Nat.mod(x3, 2n)
  hx3 = Equal.trans(Bool, Nat.is_lt(x3, Nat.mul(2n, r)), Nat.is_lt(x3, Nat.mul(16n, t)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(x3, v), Nat.mul(2n, r), Nat.mul(16n, t), Equal.sym(Nat, Nat.mul(16n, t), Nat.mul(2n, r), mul_16_32_eq_2_256())),
          step_bound(r1, g4, 16n, r31(), Arith.divmod_rem_lt(x2, 15n), h4))
  eq_o2 = drain_euc(x3, 1n, r255(), hx3)
  +x4a = Nat.add(Nat.mul(r2, t), g5)
  +x4 = Nat.add(Nat.mul(x4a, t), g6)
  +o3 = Nat.mod(Nat.div(x4, 8n), r)
  +r3 = Nat.mod(x4, 8n)
  hx4a = step_bound(r2, g5, 2n, r31(), Arith.divmod_rem_lt(x3, 1n), h5)
  hx4 = Equal.trans(Bool, Nat.is_lt(x4, Nat.mul(8n, r)), Nat.is_lt(x4, Nat.mul(M.r64(), t)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(x4, v), Nat.mul(8n, r), Nat.mul(M.r64(), t), mul_8_256_eq()),
          step_bound(x4a, g6, M.r64(), r31(), hx4a, h6))
  eq_o3 = drain_euc(x4, 7n, r255(), hx4)
  +x5 = Nat.add(Nat.mul(r3, t), g7)
  +o4 = Nat.mod(Nat.div(x5, 1n), r)
  +r4 = Nat.mod(x5, 1n)
  hx5 = step_bound(r3, g7, 8n, r31(), Arith.divmod_rem_lt(x4, 7n), h7)
  eq_o4_raw = drain_euc(x5, 0n, r255(), hx5)
  eq_o4 = Equal.trans(Nat, o4, Nat.add(Nat.mul(o4, 1n), r4), x5,
            Equal.trans(Nat, o4, Nat.add(Nat.mul(o4, 1n), 0n), Nat.add(Nat.mul(o4, 1n), r4),
              Equal.sym(Nat, Nat.add(Nat.mul(o4, 1n), 0n), o4,
                Equal.trans(Nat, Nat.add(Nat.mul(o4, 1n), 0n), Nat.mul(o4, 1n), o4, Arith.add_zero_r(Nat.mul(o4, 1n)), Arith.mul_one_r(o4))),
              Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(o4, 1n), v), 0n, r4, Equal.sym(Nat, r4, 0n, Arith.mod_one(x5)))),
            eq_o4_raw)
  +enc_tail = M.bech32_encode_groups(tail)
  e_tail_1 = Equal.cong(List<&2, Nat>, List<&2, Nat>, v => M.convert_bits_5_to_8_go(v, True{}, r4, 0n), enc_tail_raw, enc_tail, e_enc_tail)
  e_tail_2 = Equal.cong(Nat, List<&2, Nat>, v => M.convert_bits_5_to_8_go(enc_tail, True{}, v, 0n), r4, 0n, Arith.mod_one(x5))
  e_tail = Equal.trans(List<&2, Nat>, M.convert_bits_5_to_8_go(enc_tail_raw, True{}, r4, 0n), M.bech32_decode_groups(enc_tail), tail,
             Equal.trans(List<&2, Nat>, M.convert_bits_5_to_8_go(enc_tail_raw, True{}, r4, 0n), M.convert_bits_5_to_8_go(enc_tail, True{}, r4, 0n), M.bech32_decode_groups(enc_tail), e_tail_1, e_tail_2),
             ih)
  e_head = chunk5_dec_finish(b0, b1, b2, b3, b4, tail, g0, g1, g2, g3, g4, g5, g6, g7,
             o0, o1, o2, o3, o4, r0, r1, r2, r3, eq_enc, eq_o0, eq_o1, eq_o2, eq_o3, eq_o4,
             Arith.divmod_rem_lt(Nat.div(x5, 1n), r255()), hb4,
             Arith.divmod_rem_lt(Nat.div(x4, 8n), r255()), hb3,
             Arith.divmod_rem_lt(Nat.div(x3, 2n), r255()), hb2,
             Arith.divmod_rem_lt(Nat.div(x2, 16n), r255()), hb1)
  Equal.trans(List<&2, Nat>,
    o0 <> o1 <> o2 <> o3 <> o4 <> M.convert_bits_5_to_8_go(enc_tail_raw, True{}, r4, 0n),
    o0 <> o1 <> o2 <> o3 <> o4 <> tail,
    b0 <> b1 <> b2 <> b3 <> b4 <> tail,
    Equal.cong(List<&2, Nat>, List<&2, Nat>, v => o0 <> o1 <> o2 <> o3 <> o4 <> v, M.convert_bits_5_to_8_go(enc_tail_raw, True{}, r4, 0n), tail, e_tail),
    e_head)

def chunk5_roundtrip_core(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  hb0: {Nat.is_lt(b0, M.r256()) == True{} : Bool},
  p1: {Nat.is_lt(b1, M.r256()) == True{} : Bool} & {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  p2: {Nat.is_lt(b2, M.r256()) == True{} : Bool} & {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  p3: {Nat.is_lt(b3, M.r256()) == True{} : Bool} & {Nat.is_lt(b3, M.r256()) == True{} : Bool},
  p4: {Nat.is_lt(b4, M.r256()) == True{} : Bool} & {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  (hb1a, hb1b) = p1
  (hb2a, hb2b) = p2
  (hb3a, hb3b) = p3
  (hb4a, hb4b) = p4
  +t = M.r32()
  +r = M.r256()
  +g0 = Nat.mod(Nat.div(b0, 8n), t)
  +a0 = Nat.mod(b0, 8n)
  eq0 = Equal.sym(Nat, Nat.add(Nat.mul(g0, 8n), a0), b0, drain_euc(b0, 7n, r31(), hb0))
  +y1 = Nat.add(Nat.mul(a0, r), b1)
  +g1 = Nat.mod(Nat.div(y1, M.r64()), t)
  +a1 = Nat.mod(y1, M.r64())
  +g2 = Nat.mod(Nat.div(a1, 2n), t)
  +a2 = Nat.mod(a1, 2n)
  hy1 = Equal.trans(Bool, Nat.is_lt(y1, Nat.mul(M.r64(), t)), Nat.is_lt(y1, Nat.mul(8n, r)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(y1, v), Nat.mul(M.r64(), t), Nat.mul(8n, r), mul_64_32_eq_8_256()),
          step_bound(a0, b1, 8n, r255(), Arith.divmod_rem_lt(b0, 7n), hb1a))
  eq1a = drain_euc(y1, r63(), r31(), hy1)
  eq1b = drain_euc(a1, 1n, r31(), Arith.divmod_rem_lt(y1, r63()))
  eq1 = Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), 2n), a2), Nat.add(Nat.mul(g1, M.r64()), a1), y1,
          Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(g1, t), g2), 2n), a2), Nat.add(Nat.mul(g1, M.r64()), Nat.add(Nat.mul(g2, 2n), a2)), Nat.add(Nat.mul(g1, M.r64()), a1),
            lin_combine(g1, t, g2, 2n, a2),
            Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(g1, M.r64()), v), Nat.add(Nat.mul(g2, 2n), a2), a1, eq1b)), eq1a)
  +v1 = Nat.add(Nat.mul(b0, r), b1)
  +w1 = Nat.add(Nat.mul(Nat.add(Nat.mul(g0, t), g1), t), g2)
  e_v1 = enc_step2(b0, g0, 8n, a0, b1, g1, g2, 2n, a2, eq0, eq1, mul_8_256_pack())
  +y2 = Nat.add(Nat.mul(a2, r), b2)
  +g3 = Nat.mod(Nat.div(y2, 16n), t)
  +a3 = Nat.mod(y2, 16n)
  hy2 = Equal.trans(Bool, Nat.is_lt(y2, Nat.mul(16n, t)), Nat.is_lt(y2, Nat.mul(2n, r)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(y2, v), Nat.mul(16n, t), Nat.mul(2n, r), mul_16_32_eq_2_256()),
          step_bound(a2, b2, 2n, r255(), Arith.divmod_rem_lt(a1, 1n), hb2a))
  eq2 = drain_euc(y2, 15n, r31(), hy2)
  +v2 = Nat.add(Nat.mul(v1, r), b2)
  +w2 = Nat.add(Nat.mul(w1, t), g3)
  e_v2 = enc_step1(v1, w1, 2n, a2, b2, g3, 16n, a3, e_v1, eq2, mul_2_256_eq())
  +y3 = Nat.add(Nat.mul(a3, r), b3)
  +g4 = Nat.mod(Nat.div(y3, M.r128()), t)
  +a4 = Nat.mod(y3, M.r128())
  +g5 = Nat.mod(Nat.div(a4, 4n), t)
  +a5 = Nat.mod(a4, 4n)
  hy3 = Equal.trans(Bool, Nat.is_lt(y3, Nat.mul(M.r128(), t)), Nat.is_lt(y3, Nat.mul(16n, r)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(y3, v), Nat.mul(M.r128(), t), Nat.mul(16n, r), mul_128_32_eq_16_256()),
          step_bound(a3, b3, 16n, r255(), Arith.divmod_rem_lt(y2, 15n), hb3a))
  eq3a = drain_euc(y3, r127(), r31(), hy3)
  eq3b = drain_euc(a4, 3n, r31(), Arith.divmod_rem_lt(y3, r127()))
  eq3 = Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(g4, t), g5), 4n), a5), Nat.add(Nat.mul(g4, M.r128()), a4), y3,
          Equal.trans(Nat, Nat.add(Nat.mul(Nat.add(Nat.mul(g4, t), g5), 4n), a5), Nat.add(Nat.mul(g4, M.r128()), Nat.add(Nat.mul(g5, 4n), a5)), Nat.add(Nat.mul(g4, M.r128()), a4),
            lin_combine(g4, t, g5, 4n, a5),
            Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(g4, M.r128()), v), Nat.add(Nat.mul(g5, 4n), a5), a4, eq3b)), eq3a)
  +v3 = Nat.add(Nat.mul(v2, r), b3)
  +w3 = Nat.add(Nat.mul(Nat.add(Nat.mul(w2, t), g4), t), g5)
  e_v3 = enc_step2(v2, w2, 16n, a3, b3, g4, g5, 4n, a5, e_v2, eq3, mul_16_256_pack())
  +y4 = Nat.add(Nat.mul(a5, r), b4)
  +g6 = Nat.mod(Nat.div(y4, t), t)
  +a6 = Nat.mod(y4, t)
  +g7 = Nat.mod(Nat.div(a6, 1n), t)
  +a7 = Nat.mod(a6, 1n)
  hy4 = Equal.trans(Bool, Nat.is_lt(y4, Nat.mul(t, t)), Nat.is_lt(y4, Nat.mul(4n, r)), True{},
          Equal.cong(Nat, Bool, v => Nat.is_lt(y4, v), Nat.mul(t, t), Nat.mul(4n, r), mul_32_32_eq_4_256()),
          step_bound(a5, b4, 4n, r255(), Arith.divmod_rem_lt(a4, 3n), hb4a))
  eq4a = drain_euc(y4, r31(), r31(), hy4)
  e_g7 = Equal.trans(Nat, g7, Nat.mod(a6, t), a6,
           Equal.cong(Nat, Nat, v => Nat.mod(v, t), Nat.div(a6, 1n), a6, Arith.div_one(a6)),
           Arith.mod_small(a6, r31(), Arith.divmod_rem_lt(y4, r31())))
  eq4 = Equal.trans(Nat, Nat.add(Nat.mul(g6, t), g7), Nat.add(Nat.mul(g6, t), a6), y4,
          Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(g6, t), v), g7, a6, e_g7), eq4a)
  eq_enc = enc_step2_final(v3, w3, a5, b4, g6, g7, e_v3, eq4)
  e_enc_tail = Equal.cong(Nat, List<&2, Nat>, v => M.convert_bits_8_to_5_go(tail, True{}, v, 0n), a7, 0n, Arith.mod_one(a6))
  chunk5_dec_run(b0, b1, b2, b3, b4, tail, g0, g1, g2, g3, g4, g5, g6, g7,
    M.convert_bits_8_to_5_go(tail, True{}, a7, 0n),
    Arith.divmod_rem_lt(Nat.div(b0, 8n), r31()),
    Arith.divmod_rem_lt(Nat.div(y1, M.r64()), r31()),
    Arith.divmod_rem_lt(Nat.div(a1, 2n), r31()),
    Arith.divmod_rem_lt(Nat.div(y2, 16n), r31()),
    Arith.divmod_rem_lt(Nat.div(y3, M.r128()), r31()),
    Arith.divmod_rem_lt(Nat.div(a4, 4n), r31()),
    Arith.divmod_rem_lt(Nat.div(y4, t), r31()),
    Arith.divmod_rem_lt(Nat.div(a6, 1n), r31()),
    hb1b, hb2b, hb3b, hb4b, eq_enc, e_enc_tail, ih)

def chunk5_roundtrip_go(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  hb0: {Nat.is_lt(b0, M.r256()) == True{} : Bool},
  hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  hb3: {Nat.is_lt(b3, M.r256()) == True{} : Bool},
  hb4: {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  chunk5_roundtrip_core(b0, b1, b2, b3, b4, tail, hb0,
    eq_dup(Bool, Nat.is_lt(b1, M.r256()), True{}, hb1),
    eq_dup(Bool, Nat.is_lt(b2, M.r256()), True{}, hb2),
    eq_dup(Bool, Nat.is_lt(b3, M.r256()), True{}, hb3),
    eq_dup(Bool, Nat.is_lt(b4, M.r256()), True{}, hb4), ih)

def chunk5_unpack4(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  hb0: {Nat.is_lt(b0, M.r256()) == True{} : Bool},
  hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  hb2: {Nat.is_lt(b2, M.r256()) == True{} : Bool},
  p34: {Nat.is_lt(b3, M.r256()) == True{} : Bool} & {Nat.is_lt(b4, M.r256()) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  (hb3, hb4) = p34
  chunk5_roundtrip_go(b0, b1, b2, b3, b4, tail, hb0, hb1, hb2, hb3, hb4, ih)

def chunk5_unpack3(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  hb0: {Nat.is_lt(b0, M.r256()) == True{} : Bool},
  hb1: {Nat.is_lt(b1, M.r256()) == True{} : Bool},
  p2: {Nat.is_lt(b2, M.r256()) == True{} : Bool} & {Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256())) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  (hb2, h34) = p2
  chunk5_unpack4(b0, b1, b2, b3, b4, tail, hb0, hb1, hb2, bool_and_split(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256()), h34), ih)

def chunk5_unpack2(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  hb0: {Nat.is_lt(b0, M.r256()) == True{} : Bool},
  p1: {Nat.is_lt(b1, M.r256()) == True{} : Bool} & {Bool.and(Nat.is_lt(b2, M.r256()), Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256()))) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  (hb1, h234) = p1
  chunk5_unpack3(b0, b1, b2, b3, b4, tail, hb0, hb1,
    bool_and_split(Nat.is_lt(b2, M.r256()), Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256())), h234), ih)

def chunk5_unpack1(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +tail: List<&2, Nat>,
  p0: {Nat.is_lt(b0, M.r256()) == True{} : Bool} & {Bool.and(Nat.is_lt(b1, M.r256()), Bool.and(Nat.is_lt(b2, M.r256()), Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256())))) == True{} : Bool},
  ih: {M.bech32_decode_groups(M.bech32_encode_groups(tail)) == tail : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> tail))
      == b0 <> b1 <> b2 <> b3 <> b4 <> tail : List<&2, Nat>}:
  (hb0, h1234) = p0
  chunk5_unpack2(b0, b1, b2, b3, b4, tail, hb0,
    bool_and_split(Nat.is_lt(b1, M.r256()), Bool.and(Nat.is_lt(b2, M.r256()), Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256()))), h1234), ih)

def chunk5_list_step(
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat, +b4: Nat, +rest: List<&2, M.Chunk5>,
  p: {M.chunk5_valid(M.C5{b0, b1, b2, b3, b4}) == True{} : Bool} & {M.chunks5_valid(rest) == True{} : Bool},
  k: {M.chunks5_valid(rest) == True{} : Bool} -> {M.bech32_decode_groups(M.bech32_encode_groups(M.flatten_chunks5(rest))) == M.flatten_chunks5(rest) : List<&2, Nat>}
) -> {M.bech32_decode_groups(M.bech32_encode_groups(b0 <> b1 <> b2 <> b3 <> b4 <> M.flatten_chunks5(rest)))
      == b0 <> b1 <> b2 <> b3 <> b4 <> M.flatten_chunks5(rest) : List<&2, Nat>}:
  (hc, hrest) = p
  chunk5_unpack1(b0, b1, b2, b3, b4, M.flatten_chunks5(rest),
    bool_and_split(Nat.is_lt(b0, M.r256()), Bool.and(Nat.is_lt(b1, M.r256()), Bool.and(Nat.is_lt(b2, M.r256()), Bool.and(Nat.is_lt(b3, M.r256()), Nat.is_lt(b4, M.r256())))), hc),
    k(hrest))

def Laws.bech32_convert_bits_5_8_roundtrip(cs, hv):
  match cs:
    case Nil{}:
      {==}
    case M.C5{+b0, +b1, +b2, +b3, +b4} <> rest:
      chunk5_list_step(b0, b1, b2, b3, b4, rest,
        bool_and_split(M.chunk5_valid(M.C5{b0, b1, b2, b3, b4}), M.chunks5_valid(rest), hv),
        hrest => Laws.bech32_convert_bits_5_8_roundtrip(rest, hrest))

# Law 8: bech32_pad_true_extra_group_lengthens
def dec_group8_len(
  +g0: Nat, +g1: Nat, +g2: Nat, +g3: Nat, +g4: Nat, +g5: Nat, +g6: Nat, +g7: Nat,
  +tail: List<&2, Nat>
) -> {List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> tail))
      == 5n+List.length(&2, Nat, M.bech32_decode_groups(tail)) : Nat}:
  +t = M.r32()
  +x1 = Nat.add(Nat.mul(g0, t), g1)
  +r0 = Nat.mod(x1, 4n)
  +x2 = Nat.add(Nat.mul(Nat.add(Nat.mul(r0, t), g2), t), g3)
  +r1 = Nat.mod(x2, 16n)
  +x3 = Nat.add(Nat.mul(r1, t), g4)
  +r2 = Nat.mod(x3, 2n)
  +x4 = Nat.add(Nat.mul(Nat.add(Nat.mul(r2, t), g5), t), g6)
  +r3 = Nat.mod(x4, 8n)
  +x5 = Nat.add(Nat.mul(r3, t), g7)
  +r4 = Nat.mod(x5, 1n)
  Equal.cong(Nat, Nat, v => 5n+List.length(&2, Nat, M.convert_bits_5_to_8_go(tail, M.bech32_decode_pad(), v, 0n)), r4, 0n, Arith.mod_one(x5))

def Laws.bech32_pad_true_extra_group_lengthens(gs, extra):
  match gs:
    case Nil{}:
      {==}
    case M.G8{+g0, +g1, +g2, +g3, +g4, +g5, +g6, +g7} <> rest:
      +rflat = M.flatten_groups8(rest)
      e_l = dec_group8_len(g0, g1, g2, g3, g4, g5, g6, g7, List.append(&2, Nat, rflat, [extra]))
      e_r = dec_group8_len(g0, g1, g2, g3, g4, g5, g6, g7, rflat)
      e_ih = Laws.bech32_pad_true_extra_group_lengthens(rest, extra)
      Equal.trans(Nat,
        List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> List.append(&2, Nat, rflat, [extra]))),
        5n+List.length(&2, Nat, M.bech32_decode_groups(List.append(&2, Nat, rflat, [extra]))),
        1n+List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> rflat)),
        e_l,
        Equal.trans(Nat,
          5n+List.length(&2, Nat, M.bech32_decode_groups(List.append(&2, Nat, rflat, [extra]))),
          6n+List.length(&2, Nat, M.bech32_decode_groups(rflat)),
          1n+List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> rflat)),
          Equal.cong(Nat, Nat, v => 5n+v,
            List.length(&2, Nat, M.bech32_decode_groups(List.append(&2, Nat, rflat, [extra]))),
            1n+List.length(&2, Nat, M.bech32_decode_groups(rflat)), e_ih),
          Equal.cong(Nat, Nat, v => 1n+v,
            5n+List.length(&2, Nat, M.bech32_decode_groups(rflat)),
            List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> rflat)),
            Equal.sym(Nat,
              List.length(&2, Nat, M.bech32_decode_groups(g0 <> g1 <> g2 <> g3 <> g4 <> g5 <> g6 <> g7 <> rflat)),
              5n+List.length(&2, Nat, M.bech32_decode_groups(rflat)), e_r))))

# =============================================================================
# Section 5: Laws 9–13 — Zenon Binary ABI
# =============================================================================

# Law 9: abi_dynamic_elements_aliasing_guard
law bool_and_false_r:
  for a: Bool
  {Bool.and(a, False{}) == False{} : Bool}

def bool_and_false_r(a):
  match a:
    case False{}:
      {==}
    case True{}:
      {==}

law bool_and_true_r:
  for a: Bool
  {Bool.and(a, True{}) == a : Bool}

def bool_and_true_r(a):
  match a:
    case False{}:
      {==}
    case True{}:
      {==}

law bool_and_assoc:
  for a: Bool
  for b: Bool
  for c: Bool
  {Bool.and(Bool.and(a, b), c) == Bool.and(a, Bool.and(b, c)) : Bool}

def bool_and_assoc(a, b, c):
  match a:
    case False{}:
      {==}
    case True{}:
      {==}

law abi_dynamic_iff_go:
  for +elems: List<&2, M.DynElem>
  for +buf_len: Nat
  for +decoded: Nat
  for hle: {Nat.is_le(decoded, buf_len) == True{} : Bool}
  {M.abi_check_dynamic_go(elems, buf_len, decoded) ==
   Bool.and(M.all_elems_in_bounds(elems, buf_len),
            Nat.is_le(Nat.add(decoded, M.sum_elem_lens(elems)), buf_len)) : Bool}

def abi_dynamic_iff_false(
  +buf_len: Nat, +decoded: Nat, +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>,
  hle: {Nat.is_le(decoded, buf_len) == True{} : Bool},
  pebud: {Nat.is_le(len, Nat.sub(buf_len, decoded)) == False{} : Bool}
         & {Nat.is_le(len, Nat.sub(buf_len, decoded)) == False{} : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.abi_budget_check(buf_len, decoded, len)),
               M.abi_check_dynamic_go(rest, buf_len, M.abi_next_decoded(decoded, len))) ==
      Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.all_elems_in_bounds(rest, buf_len)),
               Nat.is_le(Nat.add(decoded, Nat.add(len, M.sum_elem_lens(rest))), buf_len)) : Bool}:
  (ebud1, ebud2) = pebud
  +ib = Nat.is_le(Nat.add(offset, len), buf_len)
  +rec = M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))
  +rest_ib = M.all_elems_in_bounds(rest, buf_len)
  +rest_sum = M.sum_elem_lens(rest)
  e_l1 = Equal.cong(Bool, Bool, v => Bool.and(Bool.and(ib, v), rec),
           Nat.is_le(len, Nat.sub(buf_len, decoded)), False{}, ebud1)
  e_l2 = Equal.cong(Bool, Bool, v => Bool.and(v, rec),
           Bool.and(ib, False{}), False{}, bool_and_false_r(ib))
  e_lhs = Equal.trans(Bool,
            Bool.and(Bool.and(ib, Nat.is_le(len, Nat.sub(buf_len, decoded))), rec),
            Bool.and(Bool.and(ib, False{}), rec), False{}, e_l1, e_l2)
  h_sub_lt = Arith.nat_le_false_implies_lt(len, Nat.sub(buf_len, decoded), ebud2)
  h_add_lt = Arith.nat_add_lt_compat_l(decoded, Nat.sub(buf_len, decoded), len, h_sub_lt)
  e_dec = Arith.nat_le_add_sub(buf_len, decoded, hle)
  h_buf_lt_dl = Equal.trans(Bool,
                  Nat.is_lt(buf_len, Nat.add(decoded, len)),
                  Nat.is_lt(Nat.add(decoded, Nat.sub(buf_len, decoded)), Nat.add(decoded, len)),
                  True{},
                  Equal.cong(Nat, Bool, v => Nat.is_lt(v, Nat.add(decoded, len)),
                    buf_len, Nat.add(decoded, Nat.sub(buf_len, decoded)),
                    Equal.sym(Nat, Nat.add(decoded, Nat.sub(buf_len, decoded)), buf_len, e_dec)),
                  h_add_lt)
  h_buf_lt_dlr = Arith.nat_lt_trans_le(buf_len, Nat.add(decoded, len), Nat.add(Nat.add(decoded, len), rest_sum),
                   h_buf_lt_dl, Arith.nat_le_add_r(Nat.add(decoded, len), rest_sum))
  h_buf_lt_sum = Equal.trans(Bool,
                   Nat.is_lt(buf_len, Nat.add(decoded, Nat.add(len, rest_sum))),
                   Nat.is_lt(buf_len, Nat.add(Nat.add(decoded, len), rest_sum)),
                   True{},
                   Equal.cong(Nat, Bool, v => Nat.is_lt(buf_len, v),
                     Nat.add(decoded, Nat.add(len, rest_sum)),
                     Nat.add(Nat.add(decoded, len), rest_sum),
                     Equal.sym(Nat, Nat.add(Nat.add(decoded, len), rest_sum), Nat.add(decoded, Nat.add(len, rest_sum)),
                       Arith.add_assoc(decoded, len, rest_sum))),
                   h_buf_lt_dlr)
  h_sum_false = Arith.nat_le_false_of_lt(buf_len, Nat.add(decoded, Nat.add(len, rest_sum)), h_buf_lt_sum)
  e_rhs = Equal.trans(Bool,
            Bool.and(Bool.and(ib, rest_ib), Nat.is_le(Nat.add(decoded, Nat.add(len, rest_sum)), buf_len)),
            Bool.and(Bool.and(ib, rest_ib), False{}),
            False{},
            Equal.cong(Bool, Bool, v => Bool.and(Bool.and(ib, rest_ib), v),
              Nat.is_le(Nat.add(decoded, Nat.add(len, rest_sum)), buf_len), False{}, h_sum_false),
            bool_and_false_r(Bool.and(ib, rest_ib)))
  Equal.trans(Bool,
    Bool.and(Bool.and(ib, Nat.is_le(len, Nat.sub(buf_len, decoded))), rec),
    False{},
    Bool.and(Bool.and(ib, rest_ib), Nat.is_le(Nat.add(decoded, Nat.add(len, rest_sum)), buf_len)),
    e_lhs,
    Equal.sym(Bool, Bool.and(Bool.and(ib, rest_ib), Nat.is_le(Nat.add(decoded, Nat.add(len, rest_sum)), buf_len)), False{}, e_rhs))

def abi_dynamic_iff_true(
  +buf_len: Nat, +decoded: Nat, +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>,
  hle: {Nat.is_le(decoded, buf_len) == True{} : Bool},
  pebud: {Nat.is_le(len, Nat.sub(buf_len, decoded)) == True{} : Bool}
         & {Nat.is_le(len, Nat.sub(buf_len, decoded)) == True{} : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) ==
       Bool.and(M.all_elems_in_bounds(rest, buf_len),
                Nat.is_le(Nat.add(Nat.add(decoded, len), M.sum_elem_lens(rest)), buf_len)) : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.abi_budget_check(buf_len, decoded, len)),
               M.abi_check_dynamic_go(rest, buf_len, M.abi_next_decoded(decoded, len))) ==
      Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.all_elems_in_bounds(rest, buf_len)),
               Nat.is_le(Nat.add(decoded, Nat.add(len, M.sum_elem_lens(rest))), buf_len)) : Bool}:
  (ebud1, ebud2) = pebud
  +ib = Nat.is_le(Nat.add(offset, len), buf_len)
  +rec = M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))
  +rest_ib = M.all_elems_in_bounds(rest, buf_len)
  +rest_sum = M.sum_elem_lens(rest)
  +sum_ok = Nat.is_le(Nat.add(decoded, Nat.add(len, rest_sum)), buf_len)
  hle_next = Arith.nat_add_le_of_le_sub(len, decoded, buf_len, hle, ebud2)
  e_rec0 = ih(hle_next)
  e_rec = Equal.trans(Bool,
            rec,
            Bool.and(rest_ib, Nat.is_le(Nat.add(Nat.add(decoded, len), rest_sum), buf_len)),
            Bool.and(rest_ib, sum_ok),
            e_rec0,
            Equal.cong(Nat, Bool, v => Bool.and(rest_ib, Nat.is_le(v, buf_len)),
              Nat.add(Nat.add(decoded, len), rest_sum),
              Nat.add(decoded, Nat.add(len, rest_sum)),
              Arith.add_assoc(decoded, len, rest_sum)))
  e_l1 = Equal.cong(Bool, Bool, v => Bool.and(Bool.and(ib, v), rec),
           Nat.is_le(len, Nat.sub(buf_len, decoded)), True{}, ebud1)
  e_l2 = Equal.cong(Bool, Bool, v => Bool.and(v, rec),
           Bool.and(ib, True{}), ib, bool_and_true_r(ib))
  e_l3 = Equal.cong(Bool, Bool, v => Bool.and(ib, v), rec, Bool.and(rest_ib, sum_ok), e_rec)
  e_l4 = Equal.sym(Bool, Bool.and(Bool.and(ib, rest_ib), sum_ok), Bool.and(ib, Bool.and(rest_ib, sum_ok)),
           bool_and_assoc(ib, rest_ib, sum_ok))
  Equal.trans(Bool,
    Bool.and(Bool.and(ib, Nat.is_le(len, Nat.sub(buf_len, decoded))), rec),
    Bool.and(ib, Bool.and(rest_ib, sum_ok)),
    Bool.and(Bool.and(ib, rest_ib), sum_ok),
    Equal.trans(Bool,
      Bool.and(Bool.and(ib, Nat.is_le(len, Nat.sub(buf_len, decoded))), rec),
      Bool.and(ib, rec),
      Bool.and(ib, Bool.and(rest_ib, sum_ok)),
      Equal.trans(Bool,
        Bool.and(Bool.and(ib, Nat.is_le(len, Nat.sub(buf_len, decoded))), rec),
        Bool.and(Bool.and(ib, True{}), rec),
        Bool.and(ib, rec), e_l1, e_l2),
      e_l3),
    e_l4)

def abi_dynamic_iff_step(
  +buf_len: Nat, +decoded: Nat, +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>,
  +bud: Bool,
  hle: {Nat.is_le(decoded, buf_len) == True{} : Bool},
  ebud: {Nat.is_le(len, Nat.sub(buf_len, decoded)) == bud : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) ==
       Bool.and(M.all_elems_in_bounds(rest, buf_len),
                Nat.is_le(Nat.add(Nat.add(decoded, len), M.sum_elem_lens(rest)), buf_len)) : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.abi_budget_check(buf_len, decoded, len)),
               M.abi_check_dynamic_go(rest, buf_len, M.abi_next_decoded(decoded, len))) ==
      Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.all_elems_in_bounds(rest, buf_len)),
               Nat.is_le(Nat.add(decoded, Nat.add(len, M.sum_elem_lens(rest))), buf_len)) : Bool}:
  match bud:
    case False{}:
      abi_dynamic_iff_false(buf_len, decoded, offset, len, rest, hle,
        eq_dup(Bool, Nat.is_le(len, Nat.sub(buf_len, decoded)), False{}, ebud))
    case True{}:
      abi_dynamic_iff_true(buf_len, decoded, offset, len, rest, hle,
        eq_dup(Bool, Nat.is_le(len, Nat.sub(buf_len, decoded)), True{}, ebud), ih)

def abi_dynamic_iff_go(elems, buf_len, decoded, hle):
  match elems:
    case Nil{}:
      Equal.sym(Bool,
        Nat.is_le(Nat.add(decoded, 0n), buf_len),
        True{},
        Equal.trans(Bool,
          Nat.is_le(Nat.add(decoded, 0n), buf_len),
          Nat.is_le(decoded, buf_len),
          True{},
          Equal.cong(Nat, Bool, v => Nat.is_le(v, buf_len), Nat.add(decoded, 0n), decoded, Arith.add_zero_r(decoded)),
          hle))
    case M.DE{+offset, +len} <> rest:
      abi_dynamic_iff_step(buf_len, decoded, offset, len, rest, Nat.is_le(len, Nat.sub(buf_len, decoded)), hle, {==},
        hn => abi_dynamic_iff_go(rest, buf_len, Nat.add(decoded, len), hn))

# Law 9 helper: disjoint in-bounds layout accepted
law abi_disjoint_go:
  for +elems: List<&2, M.DynElem>
  for +cursor: Nat
  for +buf_len: Nat
  for +decoded: Nat
  for hdc: {Nat.is_le(decoded, cursor) == True{} : Bool}
  for hdis: {M.disjoint_layout(elems, cursor, buf_len) == True{} : Bool}
  {M.abi_check_dynamic_go(elems, buf_len, decoded) == True{} : Bool}

def abi_disjoint_step3(
  +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>, +buf_len: Nat, +decoded: Nat,
  hend1: {Nat.is_le(Nat.add(offset, len), buf_len) == True{} : Bool},
  hend2: {Nat.is_le(Nat.add(offset, len), buf_len) == True{} : Bool},
  hrest: {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool},
  pdl: {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool}
       & {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool} ->
      {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) == True{} : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded))),
               M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))) == True{} : Bool}:
  (h_dl_le_ol1, h_dl_le_ol2) = pdl
  h_dl_le_buf = Arith.nat_le_trans(Nat.add(decoded, len), Nat.add(offset, len), buf_len, h_dl_le_ol1, hend2)
  h_ld_le_buf = Equal.trans(Bool, Nat.is_le(Nat.add(len, decoded), buf_len), Nat.is_le(Nat.add(decoded, len), buf_len), True{},
                  Equal.cong(Nat, Bool, v => Nat.is_le(v, buf_len), Nat.add(len, decoded), Nat.add(decoded, len), Arith.add_comm(len, decoded)),
                  h_dl_le_buf)
  h_bud = Arith.nat_le_sub_of_add_le(len, decoded, buf_len, h_ld_le_buf)
  h_head = Arith.bool_and_intro(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded)), hend1, h_bud)
  Arith.bool_and_intro(
    Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded))),
    M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)),
    h_head, ih(h_dl_le_ol2, hrest))

def abi_disjoint_step2b(
  +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>, +cursor: Nat, +buf_len: Nat, +decoded: Nat,
  hdc: {Nat.is_le(decoded, cursor) == True{} : Bool},
  hco: {Nat.is_le(cursor, offset) == True{} : Bool},
  pend: {Nat.is_le(Nat.add(offset, len), buf_len) == True{} : Bool} & {Nat.is_le(Nat.add(offset, len), buf_len) == True{} : Bool},
  hrest: {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool} ->
      {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) == True{} : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded))),
               M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))) == True{} : Bool}:
  (hend1, hend2) = pend
  hdo = Arith.nat_le_trans(decoded, cursor, offset, hdc, hco)
  h_dl_le_ol0 = Arith.nat_add_le_compat_r(decoded, offset, len, hdo)
  abi_disjoint_step3(offset, len, rest, buf_len, decoded, hend1, hend2, hrest,
    eq_dup(Bool, Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)), True{}, h_dl_le_ol0), ih)

def abi_disjoint_step2(
  +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>, +cursor: Nat, +buf_len: Nat, +decoded: Nat,
  hdc: {Nat.is_le(decoded, cursor) == True{} : Bool},
  hco: {Nat.is_le(cursor, offset) == True{} : Bool},
  p2: {Nat.is_le(Nat.add(offset, len), buf_len) == True{} : Bool}
      & {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool} ->
      {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) == True{} : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded))),
               M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))) == True{} : Bool}:
  (hend0, hrest) = p2
  abi_disjoint_step2b(offset, len, rest, cursor, buf_len, decoded, hdc, hco,
    eq_dup(Bool, Nat.is_le(Nat.add(offset, len), buf_len), True{}, hend0), hrest, ih)

def abi_disjoint_step1(
  +offset: Nat, +len: Nat, +rest: List<&2, M.DynElem>, +cursor: Nat, +buf_len: Nat, +decoded: Nat,
  hdc: {Nat.is_le(decoded, cursor) == True{} : Bool},
  p1: {Nat.is_le(cursor, offset) == True{} : Bool}
      & {Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.disjoint_layout(rest, Nat.add(offset, len), buf_len)) == True{} : Bool},
  ih: {Nat.is_le(Nat.add(decoded, len), Nat.add(offset, len)) == True{} : Bool} ->
      {M.disjoint_layout(rest, Nat.add(offset, len), buf_len) == True{} : Bool} ->
      {M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len)) == True{} : Bool}
) -> {Bool.and(Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), Nat.is_le(len, Nat.sub(buf_len, decoded))),
               M.abi_check_dynamic_go(rest, buf_len, Nat.add(decoded, len))) == True{} : Bool}:
  (hco, hr) = p1
  abi_disjoint_step2(offset, len, rest, cursor, buf_len, decoded, hdc, hco,
    bool_and_split(Nat.is_le(Nat.add(offset, len), buf_len), M.disjoint_layout(rest, Nat.add(offset, len), buf_len), hr), ih)

def abi_disjoint_go(elems, cursor, buf_len, decoded, hdc, hdis):
  match elems:
    case Nil{}:
      {==}
    case M.DE{+offset, +len} <> rest:
      abi_disjoint_step1(offset, len, rest, cursor, buf_len, decoded, hdc,
        bool_and_split(Nat.is_le(cursor, offset), Bool.and(Nat.is_le(Nat.add(offset, len), buf_len), M.disjoint_layout(rest, Nat.add(offset, len), buf_len)), hdis),
        h1 => h2 => abi_disjoint_go(rest, Nat.add(offset, len), buf_len, Nat.add(decoded, len), h1, h2))

def Laws.abi_dynamic_elements_aliasing_guard(buf_len, elems):
  (abi_dynamic_iff_go(elems, buf_len, 0n, Arith.nat_le_zero(buf_len)),
   hdis => abi_disjoint_go(elems, 0n, buf_len, 0n, {==}, hdis))

# Laws 10 & 11: abi_repack_idempotent & abi_trailing_bytes_detected
law split_at_append:
  for xs: List<&2, Nat>
  for ys: List<&2, Nat>
  {M.split_at(List.length(&2, Nat, xs), List.append(&2, Nat, xs, ys)) == Some{M.Split{xs, ys}} : Maybe<&2, M.BytesSplit>}

def split_at_append(xs, ys):
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      Equal.cong(Maybe<&2, M.BytesSplit>, Maybe<&2, M.BytesSplit>, r => M.split_at_cons(h, r),
        M.split_at(List.length(&2, Nat, t), List.append(&2, Nat, t, ys)),
        Some{M.Split{t, ys}},
        split_at_append(t, ys))

def abi_ty_of(a: M.AbiArg) -> M.AbiTy:
  match a:
    case M.ArgBool{_}:
      M.TBool{}
    case M.ArgByte{_}:
      M.TByte{}
    case M.ArgBytes{_}:
      M.TBytes{}

law abi_unpack_one_pack:
  for +a: M.AbiArg
  for +tail: List<&2, Nat>
  {M.abi_unpack_one(abi_ty_of(a), List.append(&2, Nat, M.abi_pack_arg(a), tail)) ==
   Some{M.UOne{a, tail}} : Maybe<&2, M.UnpackOne>}

def abi_unpack_one_pack(a, tail):
  match a:
    case M.ArgBool{False{}}:
      {==}
    case M.ArgBool{True{}}:
      {==}
    case M.ArgByte{v}:
      {==}
    case M.ArgBytes{+bs}:
      e_assoc = list_append_assoc(M.pack_word(List.length(&2, Nat, bs)), bs, tail)
      e1 = Equal.cong(List<&2, Nat>, Maybe<&2, M.UnpackOne>, v => M.abi_unpack_one(M.TBytes{}, v),
             List.append(&2, Nat, List.append(&2, Nat, M.pack_word(List.length(&2, Nat, bs)), bs), tail),
             List.append(&2, Nat, M.pack_word(List.length(&2, Nat, bs)), List.append(&2, Nat, bs, tail)), e_assoc)
      e2 = Equal.cong(Maybe<&2, M.BytesSplit>, Maybe<&2, M.UnpackOne>, M.unpack_bytes_payload,
             M.split_at(List.length(&2, Nat, bs), List.append(&2, Nat, bs, tail)),
             Some{M.Split{bs, tail}},
             split_at_append(bs, tail))
      Equal.trans(Maybe<&2, M.UnpackOne>,
        M.abi_unpack_one(M.TBytes{}, List.append(&2, Nat, List.append(&2, Nat, M.pack_word(List.length(&2, Nat, bs)), bs), tail)),
        M.unpack_bytes_payload(M.split_at(List.length(&2, Nat, bs), List.append(&2, Nat, bs, tail))),
        Some{M.UOne{M.ArgBytes{bs}, tail}}, e1, e2)

law abi_unpack_args_pack:
  for +args: List<&2, M.AbiArg>
  for +tail: List<&2, Nat>
  {M.abi_unpack_args(M.schema_of(args), List.append(&2, Nat, M.abi_pack_args(args), tail)) ==
   Some{args} : Maybe<&2, List<&2, M.AbiArg>>}

def abi_unpack_args_pack_step(
  +a: M.AbiArg, +rest: List<&2, M.AbiArg>, +tail: List<&2, Nat>,
  ih: {M.abi_unpack_args(M.schema_of(rest), List.append(&2, Nat, M.abi_pack_args(rest), tail)) == Some{rest} : Maybe<&2, List<&2, M.AbiArg>>}
) -> {M.abi_unpack_args(abi_ty_of(a) <> M.schema_of(rest), List.append(&2, Nat, List.append(&2, Nat, M.abi_pack_arg(a), M.abi_pack_args(rest)), tail))
      == Some{a <> rest} : Maybe<&2, List<&2, M.AbiArg>>}:
  e_assoc = list_append_assoc(M.abi_pack_arg(a), M.abi_pack_args(rest), tail)
  e_one = Equal.trans(Maybe<&2, M.UnpackOne>,
            M.abi_unpack_one(abi_ty_of(a), List.append(&2, Nat, List.append(&2, Nat, M.abi_pack_arg(a), M.abi_pack_args(rest)), tail)),
            M.abi_unpack_one(abi_ty_of(a), List.append(&2, Nat, M.abi_pack_arg(a), List.append(&2, Nat, M.abi_pack_args(rest), tail))),
            Some{M.UOne{a, List.append(&2, Nat, M.abi_pack_args(rest), tail)}},
            Equal.cong(List<&2, Nat>, Maybe<&2, M.UnpackOne>, v => M.abi_unpack_one(abi_ty_of(a), v),
              List.append(&2, Nat, List.append(&2, Nat, M.abi_pack_arg(a), M.abi_pack_args(rest)), tail),
              List.append(&2, Nat, M.abi_pack_arg(a), List.append(&2, Nat, M.abi_pack_args(rest), tail)), e_assoc),
            abi_unpack_one_pack(a, List.append(&2, Nat, M.abi_pack_args(rest), tail)))
  e1 = Equal.cong(Maybe<&2, M.UnpackOne>, Maybe<&2, List<&2, M.AbiArg>>,
         m1 => M.unpack_args_bind(m1, r => M.abi_unpack_args(M.schema_of(rest), r)),
         M.abi_unpack_one(abi_ty_of(a), List.append(&2, Nat, List.append(&2, Nat, M.abi_pack_arg(a), M.abi_pack_args(rest)), tail)),
         Some{M.UOne{a, List.append(&2, Nat, M.abi_pack_args(rest), tail)}}, e_one)
  e2 = Equal.cong(Maybe<&2, List<&2, M.AbiArg>>, Maybe<&2, List<&2, M.AbiArg>>,
         mr => M.unpack_args_cons(a, mr),
         M.abi_unpack_args(M.schema_of(rest), List.append(&2, Nat, M.abi_pack_args(rest), tail)),
         Some{rest}, ih)
  Equal.trans(Maybe<&2, List<&2, M.AbiArg>>,
    M.unpack_args_bind(M.abi_unpack_one(abi_ty_of(a), List.append(&2, Nat, List.append(&2, Nat, M.abi_pack_arg(a), M.abi_pack_args(rest)), tail)), r => M.abi_unpack_args(M.schema_of(rest), r)),
    M.unpack_args_cons(a, M.abi_unpack_args(M.schema_of(rest), List.append(&2, Nat, M.abi_pack_args(rest), tail))),
    Some{a <> rest}, e1, e2)

def abi_unpack_args_pack(args, tail):
  match args:
    case Nil{}:
      {==}
    case M.ArgBool{b} <> rest:
      abi_unpack_args_pack_step(M.ArgBool{b}, rest, tail, abi_unpack_args_pack(rest, tail))
    case M.ArgByte{v} <> rest:
      abi_unpack_args_pack_step(M.ArgByte{v}, rest, tail, abi_unpack_args_pack(rest, tail))
    case M.ArgBytes{bs} <> rest:
      abi_unpack_args_pack_step(M.ArgBytes{bs}, rest, tail, abi_unpack_args_pack(rest, tail))

def Laws.abi_repack_idempotent(args):
  e_unp = Equal.trans(Maybe<&2, List<&2, M.AbiArg>>,
            M.abi_unpack_args(M.schema_of(args), M.abi_pack_args(args)),
            M.abi_unpack_args(M.schema_of(args), List.append(&2, Nat, M.abi_pack_args(args), Nil{})),
            Some{args},
            Equal.cong(List<&2, Nat>, Maybe<&2, List<&2, M.AbiArg>>, v => M.abi_unpack_args(M.schema_of(args), v),
              M.abi_pack_args(args), List.append(&2, Nat, M.abi_pack_args(args), Nil{}),
              Equal.sym(List<&2, Nat>, List.append(&2, Nat, M.abi_pack_args(args), Nil{}), M.abi_pack_args(args), list_append_nil(M.abi_pack_args(args)))),
            abi_unpack_args_pack(args, Nil{}))
  Equal.cong(Maybe<&2, List<&2, M.AbiArg>>, Maybe<&2, List<&2, Nat>>, M.abi_repack_fin,
    M.abi_unpack_args(M.schema_of(args), M.abi_pack_args(args)), Some{args}, e_unp)

def Laws.abi_trailing_bytes_detected(args, s0, s1, s2, s3, b, extra):
  +packed = M.abi_pack_args(args)
  +plen = List.length(&2, Nat, packed)
  +sel = {[s0, s1, s2, s3] : List<&2, Nat>}
  # Part 1: canonical sel ++ packed accepted
  e_rep1 = Laws.abi_repack_idempotent(args)
  e_c1 = Equal.cong(Maybe<&2, List<&2, Nat>>, Bool, mr => M.abi_trailing_fin(4n+plen, mr),
           M.abi_repack(M.schema_of(args), packed), Some{packed}, e_rep1)
  e_c2 = Equal.trans(Bool, Nat.is_eq(Nat.add(plen, 4n), 4n+plen), Nat.is_eq(4n+plen, 4n+plen), True{},
           Equal.cong(Nat, Bool, v => Nat.is_eq(v, 4n+plen), Nat.add(plen, 4n), 4n+plen, Arith.add_comm(plen, 4n)),
           Arith.nat_eq_refl(4n+plen))
  p_clean = Equal.trans(Bool, M.abi_trailing_fin(4n+plen, M.abi_repack(M.schema_of(args), packed)), Nat.is_eq(Nat.add(plen, 4n), 4n+plen), True{}, e_c1, e_c2)
  # Part 2: sel ++ packed ++ (b <> extra) rejected
  +raw2_payload = List.append(&2, Nat, packed, b <> extra)
  e_unp2 = abi_unpack_args_pack(args, b <> extra)
  e_rep2 = Equal.cong(Maybe<&2, List<&2, M.AbiArg>>, Maybe<&2, List<&2, Nat>>, M.abi_repack_fin,
             M.abi_unpack_args(M.schema_of(args), raw2_payload), Some{args}, e_unp2)
  +elen = List.length(&2, Nat, extra)
  e_len2 = Equal.trans(Nat,
             4n+List.length(&2, Nat, raw2_payload),
             4n+Nat.add(plen, 1n+elen),
             Nat.add(Nat.add(plen, 4n), 1n+elen),
             Equal.cong(Nat, Nat, v => 4n+v, List.length(&2, Nat, raw2_payload), Nat.add(plen, 1n+elen), list_length_app(packed, b <> extra)),
             Equal.trans(Nat, 4n+Nat.add(plen, 1n+elen), Nat.add(4n+plen, 1n+elen), Nat.add(Nat.add(plen, 4n), 1n+elen),
               Equal.sym(Nat, Nat.add(4n+plen, 1n+elen), 4n+Nat.add(plen, 1n+elen), Arith.add_assoc(4n, plen, 1n+elen)),
               Equal.cong(Nat, Nat, v => Nat.add(v, 1n+elen), 4n+plen, Nat.add(plen, 4n), Arith.add_comm(4n, plen))))
  e_t1 = Equal.cong(Maybe<&2, List<&2, Nat>>, Bool, mr => M.abi_trailing_fin(4n+List.length(&2, Nat, raw2_payload), mr),
           M.abi_repack(M.schema_of(args), raw2_payload), Some{packed}, e_rep2)
  e_t2 = Equal.cong(Nat, Bool, v => Nat.is_eq(Nat.add(plen, 4n), v),
           4n+List.length(&2, Nat, raw2_payload), Nat.add(Nat.add(plen, 4n), 1n+elen), e_len2)
  p_trail = Equal.trans(Bool,
              M.abi_trailing_fin(4n+List.length(&2, Nat, raw2_payload), M.abi_repack(M.schema_of(args), raw2_payload)),
              Nat.is_eq(Nat.add(plen, 4n), Nat.add(Nat.add(plen, 4n), 1n+elen)),
              False{},
              Equal.trans(Bool,
                M.abi_trailing_fin(4n+List.length(&2, Nat, raw2_payload), M.abi_repack(M.schema_of(args), raw2_payload)),
                Nat.is_eq(Nat.add(plen, 4n), 4n+List.length(&2, Nat, raw2_payload)),
                Nat.is_eq(Nat.add(plen, 4n), Nat.add(Nat.add(plen, 4n), 1n+elen)), e_t1, e_t2),
              Arith.nat_eq_add_succ_false(Nat.add(plen, 4n), elen))
  (p_clean, p_trail)

# Law 12: abi_strict_bool_refuses_dirty_pad
def Laws.abi_strict_bool_refuses_dirty_pad(hi, lo, hdirty):
  Equal.cong(Bool, Maybe<&2, Bool>, ok => M.abi_decode_bool_go(ok, lo), M.all_zero(hi), False{}, hdirty)

# Law 13: abi_array_dynamic_no_outer_offset
law abi_dyn_offsets_len:
  for +elems: List<&2, List<&2, Nat>>
  for +cursor: Nat
  {List.length(&2, Nat, M.abi_dyn_offsets_go(elems, cursor)) ==
   List.length(&2, List<&2, Nat>, elems) : Nat}

def abi_dyn_offsets_len(elems, cursor):
  match elems:
    case Nil{}:
      {==}
    case e <> rest:
      Equal.cong(Nat, Nat, v => 1n+v,
        List.length(&2, Nat, M.abi_dyn_offsets_go(rest, Nat.add(cursor, Nat.add(32n, M.abi_padded32(List.length(&2, Nat, e)))))),
        List.length(&2, List<&2, Nat>, rest),
        abi_dyn_offsets_len(rest, Nat.add(cursor, Nat.add(32n, M.abi_padded32(List.length(&2, Nat, e))))))

def Laws.abi_array_dynamic_no_outer_offset(e0, rest):
  (abi_dyn_offsets_len(e0 <> rest, Nat.mul(32n, 1n+List.length(&2, List<&2, Nat>, rest))), {==})

# =============================================================================
# Section 6: Laws 14 & 15 — U256 Multiplication Overflow & Amount 77-Digit Cap
# =============================================================================

# Polynomial multiplication helper: (a0 + b*A) * (b0 + b*B) == a0*b0 + b*(a0*B + A*b0 + b*(A*B))
law poly_mul2:
  for +b: Nat
  for +a0: Nat
  for +ah: Nat
  for +b0: Nat
  for +bh: Nat
  {Nat.mul(Nat.add(a0, Nat.mul(b, ah)), Nat.add(b0, Nat.mul(b, bh))) ==
   Nat.add(Nat.mul(a0, b0),
     Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, bh), Nat.mul(ah, b0)), Nat.mul(b, Nat.mul(ah, bh))))) : Nat}

def poly_mul2(b, a0, ah, b0, bh):
  +ab0 = Nat.mul(a0, b0)
  +abh = Nat.mul(a0, bh)
  +ahb0 = Nat.mul(ah, b0)
  +ahbh = Nat.mul(ah, bh)
  e1 = Arith.mul_add_distr_r(a0, Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh)))
  e2a = Arith.mul_add_distr_l(a0, b0, Nat.mul(b, bh))
  e2b = Arith.mul_add_distr_l(Nat.mul(b, ah), b0, Nat.mul(b, bh))
  # a0*(b*bh) == b*(a0*bh)
  et1 = Equal.trans(Nat, Nat.mul(a0, Nat.mul(b, bh)), Nat.mul(Nat.mul(a0, b), bh), Nat.mul(b, abh),
          Equal.sym(Nat, Nat.mul(Nat.mul(a0, b), bh), Nat.mul(a0, Nat.mul(b, bh)), Arith.mul_assoc(a0, b, bh)),
          Equal.trans(Nat, Nat.mul(Nat.mul(a0, b), bh), Nat.mul(Nat.mul(b, a0), bh), Nat.mul(b, abh),
            Equal.cong(Nat, Nat, v => Nat.mul(v, bh), Nat.mul(a0, b), Nat.mul(b, a0), Arith.mul_comm(a0, b)),
            Arith.mul_assoc(b, a0, bh)))
  # (b*ah)*b0 == b*(ah*b0)
  et2 = Arith.mul_assoc(b, ah, b0)
  # (b*ah)*(b*bh) == b*(b*(ah*bh))
  et3 = Equal.trans(Nat, Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)), Nat.mul(b, Nat.mul(ah, Nat.mul(b, bh))), Nat.mul(b, Nat.mul(b, ahbh)),
          Arith.mul_assoc(b, ah, Nat.mul(b, bh)),
          Equal.cong(Nat, Nat, v => Nat.mul(b, v), Nat.mul(ah, Nat.mul(b, bh)), Nat.mul(b, ahbh),
            Equal.trans(Nat, Nat.mul(ah, Nat.mul(b, bh)), Nat.mul(Nat.mul(ah, b), bh), Nat.mul(b, ahbh),
              Equal.sym(Nat, Nat.mul(Nat.mul(ah, b), bh), Nat.mul(ah, Nat.mul(b, bh)), Arith.mul_assoc(ah, b, bh)),
              Equal.trans(Nat, Nat.mul(Nat.mul(ah, b), bh), Nat.mul(Nat.mul(b, ah), bh), Nat.mul(b, ahbh),
                Equal.cong(Nat, Nat, v => Nat.mul(v, bh), Nat.mul(ah, b), Nat.mul(b, ah), Arith.mul_comm(ah, b)),
                Arith.mul_assoc(b, ah, bh)))))
  # Combine (ab0 + b*abh) + (b*ahb0 + b*(b*ahbh)) = ab0 + b*((abh + ahb0) + b*ahbh)
  s1 = Equal.trans(Nat,
         Nat.mul(Nat.add(a0, Nat.mul(b, ah)), Nat.add(b0, Nat.mul(b, bh))),
         Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
         Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
         Equal.trans(Nat,
           Nat.mul(Nat.add(a0, Nat.mul(b, ah)), Nat.add(b0, Nat.mul(b, bh))),
           Nat.add(Nat.mul(a0, Nat.add(b0, Nat.mul(b, bh))), Nat.mul(Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh)))),
           Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
           e1,
           Equal.trans(Nat,
             Nat.add(Nat.mul(a0, Nat.add(b0, Nat.mul(b, bh))), Nat.mul(Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh)))),
             Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), Nat.mul(Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh)))),
             Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
             Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh)))), Nat.mul(a0, Nat.add(b0, Nat.mul(b, bh))), Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), e2a),
             Equal.cong(Nat, Nat, v => Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), v), Nat.mul(Nat.mul(b, ah), Nat.add(b0, Nat.mul(b, bh))), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh))), e2b))),
         Equal.trans(Nat,
           Nat.add(Nat.add(ab0, Nat.mul(a0, Nat.mul(b, bh))), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
           Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
           Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
           Equal.cong(Nat, Nat, v => Nat.add(Nat.add(ab0, v), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))), Nat.mul(a0, Nat.mul(b, bh)), Nat.mul(b, abh), et1),
           Equal.trans(Nat,
             Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(Nat.mul(b, ah), b0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
             Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))),
             Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
             Equal.cong(Nat, Nat, v => Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(v, Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)))), Nat.mul(Nat.mul(b, ah), b0), Nat.mul(b, ahb0), et2),
             Equal.cong(Nat, Nat, v => Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), v)), Nat.mul(Nat.mul(b, ah), Nat.mul(b, bh)), Nat.mul(b, Nat.mul(b, ahbh)), et3))))
  # Factor out b on the right: (ab0 + b*abh) + (b*ahb0 + b*(b*ahbh)) = ab0 + (b*abh + (b*ahb0 + b*(b*ahbh)))
  s2 = Arith.add_assoc(ab0, Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh))))
  f1 = Equal.sym(Nat, Nat.add(Nat.add(Nat.mul(b, abh), Nat.mul(b, ahb0)), Nat.mul(b, Nat.mul(b, ahbh))),
         Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
         Arith.add_assoc(Nat.mul(b, abh), Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh))))
  f2 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, Nat.mul(b, ahbh))),
         Nat.add(Nat.mul(b, abh), Nat.mul(b, ahb0)), Nat.mul(b, Nat.add(abh, ahb0)),
         Equal.sym(Nat, Nat.mul(b, Nat.add(abh, ahb0)), Nat.add(Nat.mul(b, abh), Nat.mul(b, ahb0)), Arith.mul_add_distr_l(b, abh, ahb0)))
  f3 = Equal.sym(Nat, Nat.mul(b, Nat.add(Nat.add(abh, ahb0), Nat.mul(b, ahbh))),
         Nat.add(Nat.mul(b, Nat.add(abh, ahb0)), Nat.mul(b, Nat.mul(b, ahbh))),
         Arith.mul_add_distr_l(b, Nat.add(abh, ahb0), Nat.mul(b, ahbh)))
  s3 = Equal.cong(Nat, Nat, v => Nat.add(ab0, v),
         Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
         Nat.mul(b, Nat.add(Nat.add(abh, ahb0), Nat.mul(b, ahbh))),
         Equal.trans(Nat,
           Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
           Nat.add(Nat.mul(b, Nat.add(abh, ahb0)), Nat.mul(b, Nat.mul(b, ahbh))),
           Nat.mul(b, Nat.add(Nat.add(abh, ahb0), Nat.mul(b, ahbh))),
           Equal.trans(Nat,
             Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
             Nat.add(Nat.add(Nat.mul(b, abh), Nat.mul(b, ahb0)), Nat.mul(b, Nat.mul(b, ahbh))),
             Nat.add(Nat.mul(b, Nat.add(abh, ahb0)), Nat.mul(b, Nat.mul(b, ahbh))), f1, f2), f3))
  Equal.trans(Nat,
    Nat.mul(Nat.add(a0, Nat.mul(b, ah)), Nat.add(b0, Nat.mul(b, bh))),
    Nat.add(ab0, Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh))))),
    Nat.add(ab0, Nat.mul(b, Nat.add(Nat.add(abh, ahb0), Nat.mul(b, ahbh)))),
    Equal.trans(Nat,
      Nat.mul(Nat.add(a0, Nat.mul(b, ah)), Nat.add(b0, Nat.mul(b, bh))),
      Nat.add(Nat.add(ab0, Nat.mul(b, abh)), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh)))),
      Nat.add(ab0, Nat.add(Nat.mul(b, abh), Nat.add(Nat.mul(b, ahb0), Nat.mul(b, Nat.mul(b, ahbh))))), s1, s2),
    s3)

# Horner add helper: (x + b*X) + (y + b*Y) == (x + y) + b*(X + Y)
law horner_add2:
  for +b: Nat
  for +x: Nat
  for +xh: Nat
  for +y: Nat
  for +yh: Nat
  {Nat.add(Nat.add(x, Nat.mul(b, xh)), Nat.add(y, Nat.mul(b, yh))) ==
   Nat.add(Nat.add(x, y), Nat.mul(b, Nat.add(xh, yh))) : Nat}

def horner_add2(b, x, xh, y, yh):
  +bx = Nat.mul(b, xh)
  +by = Nat.mul(b, yh)
  e1 = Arith.add_assoc(x, bx, Nat.add(y, by))
  e2 = Equal.cong(Nat, Nat, v => Nat.add(x, v), Nat.add(bx, Nat.add(y, by)), Nat.add(Nat.add(bx, y), by),
         Equal.sym(Nat, Nat.add(Nat.add(bx, y), by), Nat.add(bx, Nat.add(y, by)), Arith.add_assoc(bx, y, by)))
  e3 = Equal.cong(Nat, Nat, v => Nat.add(x, Nat.add(v, by)), Nat.add(bx, y), Nat.add(y, bx), Arith.add_comm(bx, y))
  e4 = Equal.cong(Nat, Nat, v => Nat.add(x, v), Nat.add(Nat.add(y, bx), by), Nat.add(y, Nat.add(bx, by)), Arith.add_assoc(y, bx, by))
  e5 = Equal.sym(Nat, Nat.add(Nat.add(x, y), Nat.add(bx, by)), Nat.add(x, Nat.add(y, Nat.add(bx, by))), Arith.add_assoc(x, y, Nat.add(bx, by)))
  e6 = Equal.cong(Nat, Nat, v => Nat.add(Nat.add(x, y), v), Nat.add(bx, by), Nat.mul(b, Nat.add(xh, yh)),
         Equal.sym(Nat, Nat.mul(b, Nat.add(xh, yh)), Nat.add(bx, by), Arith.mul_add_distr_l(b, xh, yh)))
  Equal.trans(Nat, Nat.add(Nat.add(x, bx), Nat.add(y, by)), Nat.add(Nat.add(x, y), Nat.add(bx, by)), Nat.add(Nat.add(x, y), Nat.mul(b, Nat.add(xh, yh))),
    Equal.trans(Nat, Nat.add(Nat.add(x, bx), Nat.add(y, by)), Nat.add(x, Nat.add(Nat.add(y, bx), by)), Nat.add(Nat.add(x, y), Nat.add(bx, by)),
      Equal.trans(Nat, Nat.add(Nat.add(x, bx), Nat.add(y, by)), Nat.add(x, Nat.add(Nat.add(bx, y), by)), Nat.add(x, Nat.add(Nat.add(y, bx), by)),
        Equal.trans(Nat, Nat.add(Nat.add(x, bx), Nat.add(y, by)), Nat.add(x, Nat.add(bx, Nat.add(y, by))), Nat.add(x, Nat.add(Nat.add(bx, y), by)), e1, e2), e3),
      Equal.trans(Nat, Nat.add(x, Nat.add(Nat.add(y, bx), by)), Nat.add(x, Nat.add(y, Nat.add(bx, by))), Nat.add(Nat.add(x, y), Nat.add(bx, by)), e4, e5)),
    e6)

# Linear scalar mul helper: k * (x + b*xh) == k*x + b*(k*xh)
law horner_scale:
  for +b: Nat
  for +k: Nat
  for +x: Nat
  for +xh: Nat
  {Nat.mul(k, Nat.add(x, Nat.mul(b, xh))) == Nat.add(Nat.mul(k, x), Nat.mul(b, Nat.mul(k, xh))) : Nat}

def horner_scale(b, k, x, xh):
  e1 = Arith.mul_add_distr_l(k, x, Nat.mul(b, xh))
  e2 = Equal.trans(Nat, Nat.mul(k, Nat.mul(b, xh)), Nat.mul(Nat.mul(k, b), xh), Nat.mul(b, Nat.mul(k, xh)),
         Equal.sym(Nat, Nat.mul(Nat.mul(k, b), xh), Nat.mul(k, Nat.mul(b, xh)), Arith.mul_assoc(k, b, xh)),
         Equal.trans(Nat, Nat.mul(Nat.mul(k, b), xh), Nat.mul(Nat.mul(b, k), xh), Nat.mul(b, Nat.mul(k, xh)),
           Equal.cong(Nat, Nat, v => Nat.mul(v, xh), Nat.mul(k, b), Nat.mul(b, k), Arith.mul_comm(k, b)),
           Arith.mul_assoc(b, k, xh)))
  Equal.trans(Nat, Nat.mul(k, Nat.add(x, Nat.mul(b, xh))), Nat.add(Nat.mul(k, x), Nat.mul(k, Nat.mul(b, xh))), Nat.add(Nat.mul(k, x), Nat.mul(b, Nat.mul(k, xh))),
    e1, Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(k, x), v), Nat.mul(k, Nat.mul(b, xh)), Nat.mul(b, Nat.mul(k, xh)), e2))

law horner_scale_r:
  for +b: Nat
  for +x: Nat
  for +xh: Nat
  for +k: Nat
  {Nat.mul(Nat.add(x, Nat.mul(b, xh)), k) == Nat.add(Nat.mul(x, k), Nat.mul(b, Nat.mul(xh, k))) : Nat}

def horner_scale_r(b, x, xh, k):
  e1 = Arith.mul_add_distr_r(x, Nat.mul(b, xh), k)
  e2 = Arith.mul_assoc(b, xh, k)
  Equal.trans(Nat, Nat.mul(Nat.add(x, Nat.mul(b, xh)), k), Nat.add(Nat.mul(x, k), Nat.mul(Nat.mul(b, xh), k)), Nat.add(Nat.mul(x, k), Nat.mul(b, Nat.mul(xh, k))),
    e1, Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(x, k), v), Nat.mul(Nat.mul(b, xh), k), Nat.mul(b, Nat.mul(xh, k)), e2))

# Carry-fold step: p + b * rest == (p % b) + b * ((p / b) + rest)
law carry_fold:
  for +bm: Nat
  for +p: Nat
  for +rest: Nat
  {Nat.add(p, Nat.mul(1n+bm, rest)) == Nat.add(Nat.mod(p, 1n+bm), Nat.mul(1n+bm, Nat.add(Nat.div(p, 1n+bm), rest))) : Nat}

def carry_fold(bm, p, rest):
  +b = {1n+bm : Nat}
  +q = Nat.div(p, b)
  +r = Nat.mod(p, b)
  e_p = Equal.trans(Nat, p, Nat.add(Nat.mul(q, b), r), Nat.add(r, Nat.mul(b, q)),
          Equal.sym(Nat, Nat.add(Nat.mul(q, b), r), p, Arith.divmod_euclid(p, bm)),
          Equal.trans(Nat, Nat.add(Nat.mul(q, b), r), Nat.add(Nat.mul(b, q), r), Nat.add(r, Nat.mul(b, q)),
            Equal.cong(Nat, Nat, v => Nat.add(v, r), Nat.mul(q, b), Nat.mul(b, q), Arith.mul_comm(q, b)),
            Arith.add_comm(Nat.mul(b, q), r)))
  e1 = Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, rest)), p, Nat.add(r, Nat.mul(b, q)), e_p)
  e2 = Arith.add_assoc(r, Nat.mul(b, q), Nat.mul(b, rest))
  e3 = Equal.cong(Nat, Nat, v => Nat.add(r, v), Nat.add(Nat.mul(b, q), Nat.mul(b, rest)), Nat.mul(b, Nat.add(q, rest)),
         Equal.sym(Nat, Nat.mul(b, Nat.add(q, rest)), Nat.add(Nat.mul(b, q), Nat.mul(b, rest)), Arith.mul_add_distr_l(b, q, rest)))
  Equal.trans(Nat, Nat.add(p, Nat.mul(b, rest)), Nat.add(r, Nat.add(Nat.mul(b, q), Nat.mul(b, rest))), Nat.add(r, Nat.mul(b, Nat.add(q, rest))),
    Equal.trans(Nat, Nat.add(p, Nat.mul(b, rest)), Nat.add(Nat.add(r, Nat.mul(b, q)), Nat.mul(b, rest)), Nat.add(r, Nat.add(Nat.mul(b, q), Nat.mul(b, rest))), e1, e2), e3)

# Full 4x4 polynomial expansion in Horner form
law poly_mul4:
  for +b: Nat
  for +a0: Nat
  for +a1: Nat
  for +a2: Nat
  for +a3: Nat
  for +b0: Nat
  for +b1: Nat
  for +b2: Nat
  for +b3: Nat
  {Nat.mul(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3})) ==
   Nat.add(Nat.mul(a0, b0),
     Nat.mul(b,
       Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(a1, b0)),
         Nat.mul(b,
           Nat.add(Nat.add(Nat.mul(a0, b2), Nat.add(Nat.mul(a1, b1), Nat.mul(a2, b0))),
             Nat.mul(b,
               Nat.add(Nat.add(Nat.mul(a0, b3), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0)))),
                 Nat.mul(b,
                   Nat.add(Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1))),
                     Nat.mul(b,
                       Nat.add(Nat.add(Nat.mul(a2, b3), Nat.mul(a3, b2)),
                         Nat.mul(b, Nat.mul(a3, b3))))))))))))) : Nat}

def poly_mul4(b, a0, a1, a2, a3, b0, b1, b2, b3):
  +a23 = Nat.add(a2, Nat.mul(b, a3))
  +b23 = Nat.add(b2, Nat.mul(b, b3))
  +a123 = Nat.add(a1, Nat.mul(b, a23))
  +b123 = Nat.add(b1, Nat.mul(b, b23))
  # Step 1: (a0 + b*a123) * (b0 + b*b123) == a0*b0 + b*((a0*b123 + a123*b0) + b*(a123*b123))
  s1 = poly_mul2(b, a0, a123, b0, b123)
  # Expand a0*b123 + a123*b0 = (a0*b1 + a1*b0) + b*(a0*b23 + a23*b0)
  e_l1a = horner_scale(b, a0, b1, b23)
  e_l1b = horner_scale_r(b, a1, a23, b0)
  e_l1 = Equal.trans(Nat, Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)),
           Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(b, Nat.mul(a0, b23))), Nat.add(Nat.mul(a1, b0), Nat.mul(b, Nat.mul(a23, b0)))),
           Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(a1, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)))),
           Equal.trans(Nat, Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)),
             Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(b, Nat.mul(a0, b23))), Nat.mul(a123, b0)),
             Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(b, Nat.mul(a0, b23))), Nat.add(Nat.mul(a1, b0), Nat.mul(b, Nat.mul(a23, b0)))),
             Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(a123, b0)), Nat.mul(a0, b123), Nat.add(Nat.mul(a0, b1), Nat.mul(b, Nat.mul(a0, b23))), e_l1a),
             Equal.cong(Nat, Nat, v => Nat.add(Nat.add(Nat.mul(a0, b1), Nat.mul(b, Nat.mul(a0, b23))), v), Nat.mul(a123, b0), Nat.add(Nat.mul(a1, b0), Nat.mul(b, Nat.mul(a23, b0))), e_l1b)),
           horner_add2(b, Nat.mul(a0, b1), Nat.mul(a0, b23), Nat.mul(a1, b0), Nat.mul(a23, b0)))
  # Now combine ((a0*b1 + a1*b0) + b*(a0*b23 + a23*b0)) + b*(a123*b123)
  #   = (a0*b1 + a1*b0) + b*((a0*b23 + a23*b0) + a123*b123)
  # Expand a123*b123 = a1*b1 + b*((a1*b23 + a23*b1) + b*(a23*b23))
  e_m12 = poly_mul2(b, a1, a23, b1, b23)
  # Expand a0*b23 = a0*b2 + b*(a0*b3) and a23*b0 = a2*b0 + b*(a3*b0)
  e_l2_0 = Equal.trans(Nat, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)),
             Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(b, Nat.mul(a0, b3))), Nat.add(Nat.mul(a2, b0), Nat.mul(b, Nat.mul(a3, b0)))),
             Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))),
             Equal.trans(Nat, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)),
               Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(b, Nat.mul(a0, b3))), Nat.mul(a23, b0)),
               Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(b, Nat.mul(a0, b3))), Nat.add(Nat.mul(a2, b0), Nat.mul(b, Nat.mul(a3, b0)))),
               Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(a23, b0)), Nat.mul(a0, b23), Nat.add(Nat.mul(a0, b2), Nat.mul(b, Nat.mul(a0, b3))), horner_scale(b, a0, b2, b3)),
               Equal.cong(Nat, Nat, v => Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(b, Nat.mul(a0, b3))), v), Nat.mul(a23, b0), Nat.add(Nat.mul(a2, b0), Nat.mul(b, Nat.mul(a3, b0))), horner_scale_r(b, a2, a3, b0))),
             horner_add2(b, Nat.mul(a0, b2), Nat.mul(a0, b3), Nat.mul(a2, b0), Nat.mul(a3, b0)))
  # Expand a1*b23 + a23*b1 = (a1*b2 + a2*b1) + b*(a1*b3 + a3*b1)
  e_l3_1 = Equal.trans(Nat, Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)),
             Nat.add(Nat.add(Nat.mul(a1, b2), Nat.mul(b, Nat.mul(a1, b3))), Nat.add(Nat.mul(a2, b1), Nat.mul(b, Nat.mul(a3, b1)))),
             Nat.add(Nat.add(Nat.mul(a1, b2), Nat.mul(a2, b1)), Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))),
             Equal.trans(Nat, Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)),
               Nat.add(Nat.add(Nat.mul(a1, b2), Nat.mul(b, Nat.mul(a1, b3))), Nat.mul(a23, b1)),
               Nat.add(Nat.add(Nat.mul(a1, b2), Nat.mul(b, Nat.mul(a1, b3))), Nat.add(Nat.mul(a2, b1), Nat.mul(b, Nat.mul(a3, b1)))),
               Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(a23, b1)), Nat.mul(a1, b23), Nat.add(Nat.mul(a1, b2), Nat.mul(b, Nat.mul(a1, b3))), horner_scale(b, a1, b2, b3)),
               Equal.cong(Nat, Nat, v => Nat.add(Nat.add(Nat.mul(a1, b2), Nat.mul(b, Nat.mul(a1, b3))), v), Nat.mul(a23, b1), Nat.add(Nat.mul(a2, b1), Nat.mul(b, Nat.mul(a3, b1))), horner_scale_r(b, a2, a3, b1))),
             horner_add2(b, Nat.mul(a1, b2), Nat.mul(a1, b3), Nat.mul(a2, b1), Nat.mul(a3, b1)))
  # Expand a23*b23 = a2*b2 + b*((a2*b3 + a3*b2) + b*(a3*b3))
  e_m23 = poly_mul2(b, a2, a3, b2, b3)
  +hi56 = Nat.add(Nat.add(Nat.mul(a2, b3), Nat.mul(a3, b2)), Nat.mul(b, Nat.mul(a3, b3)))
  # Combine degree 3+ inside a123*b123:
  # (a1*b23 + a23*b1) + b*(a23*b23)
  # = ((a1*b2 + a2*b1) + b*(a1*b3 + a3*b1)) + b*(a2*b2 + b*hi56)
  # = (a1*b2 + a2*b1) + b*((a1*b3 + a3*b1) + (a2*b2 + b*hi56))
  # = (a1*b2 + a2*b1) + b*((a1*b3 + (a2*b2 + a3*b1)) + b*hi56)
  +d3_mid = Nat.add(Nat.mul(a1, b2), Nat.mul(a2, b1))
  +hi4 = Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1)))
  e_reord4 = Equal.trans(Nat,
               Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))),
               Nat.add(Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.mul(a2, b2)), Nat.mul(b, hi56)),
               Nat.add(hi4, Nat.mul(b, hi56)),
               Equal.sym(Nat, Nat.add(Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.mul(a2, b2)), Nat.mul(b, hi56)),
                 Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))),
                 Arith.add_assoc(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.mul(a2, b2), Nat.mul(b, hi56))),
               Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, hi56)),
                 Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.mul(a2, b2)), hi4,
                 Equal.trans(Nat, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.mul(a2, b2)),
                   Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a3, b1), Nat.mul(a2, b2))), hi4,
                   Arith.add_assoc(Nat.mul(a1, b3), Nat.mul(a3, b1), Nat.mul(a2, b2)),
                   Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a1, b3), v), Nat.add(Nat.mul(a3, b1), Nat.mul(a2, b2)), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1)), Arith.add_comm(Nat.mul(a3, b1), Nat.mul(a2, b2))))))
  e_deg3_inner = Equal.trans(Nat,
                   Nat.add(Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.mul(b, Nat.mul(a23, b23))),
                   Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))))),
                   Nat.add(d3_mid, Nat.mul(b, Nat.add(hi4, Nat.mul(b, hi56)))),
                   Equal.trans(Nat,
                     Nat.add(Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.mul(b, Nat.mul(a23, b23))),
                     Nat.add(Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                     Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))))),
                     Equal.trans(Nat,
                       Nat.add(Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.mul(b, Nat.mul(a23, b23))),
                       Nat.add(Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), Nat.mul(b, Nat.mul(a23, b23))),
                       Nat.add(Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                       Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, Nat.mul(a23, b23))), Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), e_l3_1),
                       Equal.cong(Nat, Nat, v => Nat.add(Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), Nat.mul(b, v)), Nat.mul(a23, b23), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)), e_m23)),
                     Equal.trans(Nat,
                       Nat.add(Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                       Nat.add(d3_mid, Nat.add(Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))))),
                       Nat.add(d3_mid, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))))),
                       Arith.add_assoc(d3_mid, Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                       Equal.cong(Nat, Nat, v => Nat.add(d3_mid, v),
                         Nat.add(Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                         Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                         Equal.sym(Nat,
                           Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                           Nat.add(Nat.mul(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1))), Nat.mul(b, Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56)))),
                           Arith.mul_add_distr_l(b, Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))))))),
                   Equal.cong(Nat, Nat, v => Nat.add(d3_mid, Nat.mul(b, v)),
                     Nat.add(Nat.add(Nat.mul(a1, b3), Nat.mul(a3, b1)), Nat.add(Nat.mul(a2, b2), Nat.mul(b, hi56))),
                     Nat.add(hi4, Nat.mul(b, hi56)), e_reord4))
  # So a123*b123 == a1*b1 + b*(d3_mid + b*(hi4 + b*hi56))
  +hi456 = Nat.add(hi4, Nat.mul(b, hi56))
  e_a123_b123 = Equal.trans(Nat, Nat.mul(a123, b123),
                  Nat.add(Nat.mul(a1, b1), Nat.mul(b, Nat.add(Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.mul(b, Nat.mul(a23, b23))))),
                  Nat.add(Nat.mul(a1, b1), Nat.mul(b, Nat.add(d3_mid, Nat.mul(b, hi456)))),
                  e_m12,
                  Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a1, b1), Nat.mul(b, v)),
                    Nat.add(Nat.add(Nat.mul(a1, b23), Nat.mul(a23, b1)), Nat.mul(b, Nat.mul(a23, b23))),
                    Nat.add(d3_mid, Nat.mul(b, hi456)), e_deg3_inner))
  # Now combine degree 2+: (a0*b23 + a23*b0) + a123*b123
  # = ((a0*b2 + a2*b0) + b*(a0*b3 + a3*b0)) + (a1*b1 + b*(d3_mid + b*hi456))
  # = ((a0*b2 + a2*b0) + a1*b1) + b*((a0*b3 + a3*b0) + (d3_mid + b*hi456))
  +c2 = Nat.add(Nat.mul(a0, b2), Nat.add(Nat.mul(a1, b1), Nat.mul(a2, b0)))
  +c3 = Nat.add(Nat.mul(a0, b3), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0))))
  e_c2 = Equal.trans(Nat, Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(a1, b1)),
           Nat.add(Nat.mul(a0, b2), Nat.add(Nat.mul(a2, b0), Nat.mul(a1, b1))), c2,
           Arith.add_assoc(Nat.mul(a0, b2), Nat.mul(a2, b0), Nat.mul(a1, b1)),
           Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a0, b2), v), Nat.add(Nat.mul(a2, b0), Nat.mul(a1, b1)), Nat.add(Nat.mul(a1, b1), Nat.mul(a2, b0)), Arith.add_comm(Nat.mul(a2, b0), Nat.mul(a1, b1))))
  # (a0*b3 + a3*b0) + (d3_mid + b*hi456) == c3 + b*hi456
  e_c3_sum = Equal.trans(Nat, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), d3_mid),
               Nat.add(Nat.mul(a0, b3), Nat.add(Nat.mul(a3, b0), d3_mid)), c3,
               Arith.add_assoc(Nat.mul(a0, b3), Nat.mul(a3, b0), d3_mid),
               Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a0, b3), v),
                 Nat.add(Nat.mul(a3, b0), d3_mid), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0))),
                 Equal.trans(Nat, Nat.add(Nat.mul(a3, b0), d3_mid), Nat.add(d3_mid, Nat.mul(a3, b0)), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0))),
                   Arith.add_comm(Nat.mul(a3, b0), d3_mid), Arith.add_assoc(Nat.mul(a1, b2), Nat.mul(a2, b1), Nat.mul(a3, b0)))))
  e_c3 = Equal.trans(Nat,
           Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))),
           Nat.add(Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), d3_mid), Nat.mul(b, hi456)),
           Nat.add(c3, Nat.mul(b, hi456)),
           Equal.sym(Nat, Nat.add(Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), d3_mid), Nat.mul(b, hi456)),
             Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))),
             Arith.add_assoc(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), d3_mid, Nat.mul(b, hi456))),
           Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, hi456)), Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), d3_mid), c3, e_c3_sum))
  e_deg2 = Equal.trans(Nat,
             Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)),
             Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(a1, b1)),
                     Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))))),
             Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))),
             Equal.trans(Nat,
               Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)),
               Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))),
                       Nat.add(Nat.mul(a1, b1), Nat.mul(b, Nat.add(d3_mid, Nat.mul(b, hi456))))),
               Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(a1, b1)),
                       Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))))),
               Equal.trans(Nat,
                 Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)),
                 Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))), Nat.mul(a123, b123)),
                 Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))),
                         Nat.add(Nat.mul(a1, b1), Nat.mul(b, Nat.add(d3_mid, Nat.mul(b, hi456))))),
                 Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(a123, b123)), Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))), e_l2_0),
                 Equal.cong(Nat, Nat, v => Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(b, Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)))), v), Nat.mul(a123, b123), Nat.add(Nat.mul(a1, b1), Nat.mul(b, Nat.add(d3_mid, Nat.mul(b, hi456)))), e_a123_b123)),
               horner_add2(b, Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.mul(a1, b1), Nat.add(d3_mid, Nat.mul(b, hi456)))),
             Equal.trans(Nat,
               Nat.add(Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(a1, b1)),
                       Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))))),
               Nat.add(c2, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))))),
               Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))),
               Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))))),
                 Nat.add(Nat.add(Nat.mul(a0, b2), Nat.mul(a2, b0)), Nat.mul(a1, b1)), c2, e_c2),
               Equal.cong(Nat, Nat, v => Nat.add(c2, Nat.mul(b, v)),
                 Nat.add(Nat.add(Nat.mul(a0, b3), Nat.mul(a3, b0)), Nat.add(d3_mid, Nat.mul(b, hi456))),
                 Nat.add(c3, Nat.mul(b, hi456)), e_c3)))
  # Finally assemble degree 1+ into s1
  +c1 = Nat.add(Nat.mul(a0, b1), Nat.mul(a1, b0))
  e_deg1 = Equal.trans(Nat,
             Nat.add(Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)), Nat.mul(b, Nat.mul(a123, b123))),
             Nat.add(c1, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)))),
             Nat.add(c1, Nat.mul(b, Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))))),
             Equal.trans(Nat,
               Nat.add(Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)), Nat.mul(b, Nat.mul(a123, b123))),
               Nat.add(Nat.add(c1, Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)))), Nat.mul(b, Nat.mul(a123, b123))),
               Nat.add(c1, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)))),
               Equal.cong(Nat, Nat, v => Nat.add(v, Nat.mul(b, Nat.mul(a123, b123))), Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)), Nat.add(c1, Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)))), e_l1),
               Equal.trans(Nat,
                 Nat.add(Nat.add(c1, Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)))), Nat.mul(b, Nat.mul(a123, b123))),
                 Nat.add(c1, Nat.add(Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0))), Nat.mul(b, Nat.mul(a123, b123)))),
                 Nat.add(c1, Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)))),
                 Arith.add_assoc(c1, Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0))), Nat.mul(b, Nat.mul(a123, b123))),
                 Equal.cong(Nat, Nat, v => Nat.add(c1, v),
                   Nat.add(Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0))), Nat.mul(b, Nat.mul(a123, b123))),
                   Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123))),
                   Equal.sym(Nat,
                     Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123))),
                     Nat.add(Nat.mul(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0))), Nat.mul(b, Nat.mul(a123, b123))),
                     Arith.mul_add_distr_l(b, Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)))))),
             Equal.cong(Nat, Nat, v => Nat.add(c1, Nat.mul(b, v)),
               Nat.add(Nat.add(Nat.mul(a0, b23), Nat.mul(a23, b0)), Nat.mul(a123, b123)),
               Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))), e_deg2))
  Equal.trans(Nat,
    Nat.mul(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3})),
    Nat.add(Nat.mul(a0, b0), Nat.mul(b, Nat.add(Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)), Nat.mul(b, Nat.mul(a123, b123))))),
    Nat.add(Nat.mul(a0, b0), Nat.mul(b, Nat.add(c1, Nat.mul(b, Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))))))),
    s1,
    Equal.cong(Nat, Nat, v => Nat.add(Nat.mul(a0, b0), Nat.mul(b, v)),
      Nat.add(Nat.add(Nat.mul(a0, b123), Nat.mul(a123, b0)), Nat.mul(b, Nat.mul(a123, b123))),
      Nat.add(c1, Nat.mul(b, Nat.add(c2, Nat.mul(b, Nat.add(c3, Nat.mul(b, hi456)))))), e_deg1))

def mul_no_ov_exact(
  +b4: Nat, +pv: Nat, +hi: Nat, +ab: Nat,
  eq: {Nat.add(pv, Nat.mul(b4, hi)) == ab : Nat},
  hno: {Nat.is_gt(hi, 0n) == False{} : Bool}
) -> {pv == ab : Nat}:
  match hi:
    case 0n:
      Equal.trans(Nat, pv, Nat.add(pv, Nat.mul(b4, 0n)), ab,
        Equal.trans(Nat, pv, Nat.add(pv, 0n), Nat.add(pv, Nat.mul(b4, 0n)),
          Equal.sym(Nat, Nat.add(pv, 0n), pv, Arith.add_zero_r(pv)),
          Equal.cong(Nat, Nat, v => Nat.add(pv, v), 0n, Nat.mul(b4, 0n), Equal.sym(Nat, Nat.mul(b4, 0n), 0n, Arith.mul_zero_r(b4)))),
        eq)
    case 1n+hp:
      Arith.absurd({pv == ab : Nat}, Arith.bool_true_ne_false(hno))

def u256_mul_fin(
  +bm: Nat, +r0: Nat, +r1: Nat, +r2: Nat, +r3: Nat, +hi_total: Nat, +ab: Nat,
  h_valid_r: {M.u256_valid(1n+bm, M.U4{r0, r1, r2, r3}) == True{} : Bool},
  peq: {Nat.add(M.u256_val(1n+bm, M.U4{r0, r1, r2, r3}), Nat.mul(M.u256_radix4(1n+bm), hi_total)) == ab : Nat}
       & {Nat.add(M.u256_val(1n+bm, M.U4{r0, r1, r2, r3}), Nat.mul(M.u256_radix4(1n+bm), hi_total)) == ab : Nat}
) -> {Nat.is_gt(hi_total, 0n) == Nat.is_le(M.u256_radix4(1n+bm), ab) : Bool}
     & ({Nat.is_gt(hi_total, 0n) == False{} : Bool} -> {M.u256_val(1n+bm, M.U4{r0, r1, r2, r3}) == ab : Nat}):
  (e_eq1, e_eq2) = peq
  +b = {1n+bm : Nat}
  +pv = M.u256_val(b, M.U4{r0, r1, r2, r3})
  h_ov = overflow_from_eq(M.u256_radix4(b), pv, hi_total, ab, e_eq1, u256_val_lt_radix4(bm, M.U4{r0, r1, r2, r3}, h_valid_r))
  (h_ov, hno => mul_no_ov_exact(M.u256_radix4(b), pv, hi_total, ab, e_eq2, hno))

def u256_mul_proof_go(
  +bm: Nat,
  +a0: Nat, +a1: Nat, +a2: Nat, +a3: Nat,
  +b0: Nat, +b1: Nat, +b2: Nat, +b3: Nat
) -> {M.mul_res_overflow(M.u256_mul(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3})) ==
      Nat.is_le(M.u256_radix4(1n+bm), Nat.mul(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3}))) : Bool}
     & ({M.mul_res_overflow(M.u256_mul(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3})) == False{} : Bool} ->
        {M.u256_val(1n+bm, M.mul_res_val(M.u256_mul(1n+bm, M.U4{a0, a1, a2, a3}, M.U4{b0, b1, b2, b3}))) ==
         Nat.mul(M.u256_val(1n+bm, M.U4{a0, a1, a2, a3}), M.u256_val(1n+bm, M.U4{b0, b1, b2, b3})) : Nat}):
  +b = {1n+bm : Nat}
  +p0 = Nat.mul(a0, b0)
  +r0 = Nat.mod(p0, b)
  +c1 = Nat.div(p0, b)
  +k1 = Nat.add(Nat.mul(a0, b1), Nat.mul(a1, b0))
  +p1 = Nat.add(c1, k1)
  +r1 = Nat.mod(p1, b)
  +c2 = Nat.div(p1, b)
  +k2 = Nat.add(Nat.mul(a0, b2), Nat.add(Nat.mul(a1, b1), Nat.mul(a2, b0)))
  +p2 = Nat.add(c2, k2)
  +r2 = Nat.mod(p2, b)
  +c3 = Nat.div(p2, b)
  +k3 = Nat.add(Nat.mul(a0, b3), Nat.add(Nat.mul(a1, b2), Nat.add(Nat.mul(a2, b1), Nat.mul(a3, b0))))
  +p3 = Nat.add(c3, k3)
  +r3 = Nat.mod(p3, b)
  +c4 = Nat.div(p3, b)
  +hi4 = Nat.add(Nat.mul(a1, b3), Nat.add(Nat.mul(a2, b2), Nat.mul(a3, b1)))
  +hi5 = Nat.add(Nat.mul(a2, b3), Nat.mul(a3, b2))
  +hi6 = Nat.mul(a3, b3)
  +hi_tail = Nat.add(hi4, Nat.mul(b, Nat.add(hi5, Nat.mul(b, hi6))))
  +hi_total = Nat.add(c4, hi_tail)
  e_poly = poly_mul4(b, a0, a1, a2, a3, b0, b1, b2, b3)
  e_f0 = carry_fold(bm, p0, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))))
  e_f1 = Equal.cong(Nat, Nat, v => Nat.add(r0, Nat.mul(b, v)),
           Nat.add(c1, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))),
           Nat.add(r1, Nat.mul(b, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
           Equal.trans(Nat,
             Nat.add(c1, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))),
             Nat.add(p1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
             Nat.add(r1, Nat.mul(b, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
             Equal.sym(Nat, Nat.add(p1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
               Nat.add(c1, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))),
               Arith.add_assoc(c1, k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))),
             Equal.trans(Nat,
               Nat.add(p1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
               Nat.add(r1, Nat.mul(b, Nat.add(c2, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))),
               Nat.add(r1, Nat.mul(b, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))),
               carry_fold(bm, p1, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))),
               Equal.cong(Nat, Nat, v => Nat.add(r1, Nat.mul(b, v)),
                 Nat.add(c2, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))),
                 Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))),
                 Equal.sym(Nat, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))),
                   Nat.add(c2, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))),
                   Arith.add_assoc(c2, k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))))))
  e_f2 = Equal.cong(Nat, Nat, v => Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, v)))),
           Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))),
           Nat.add(r2, Nat.mul(b, Nat.add(p3, Nat.mul(b, hi_tail)))),
           Equal.trans(Nat,
             Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))),
             Nat.add(r2, Nat.mul(b, Nat.add(c3, Nat.add(k3, Nat.mul(b, hi_tail))))),
             Nat.add(r2, Nat.mul(b, Nat.add(p3, Nat.mul(b, hi_tail)))),
             carry_fold(bm, p2, Nat.add(k3, Nat.mul(b, hi_tail))),
             Equal.cong(Nat, Nat, v => Nat.add(r2, Nat.mul(b, v)),
               Nat.add(c3, Nat.add(k3, Nat.mul(b, hi_tail))),
               Nat.add(p3, Nat.mul(b, hi_tail)),
               Equal.sym(Nat, Nat.add(p3, Nat.mul(b, hi_tail)), Nat.add(c3, Nat.add(k3, Nat.mul(b, hi_tail))),
                 Arith.add_assoc(c3, k3, Nat.mul(b, hi_tail))))))
  e_f3 = Equal.cong(Nat, Nat, v => Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(r2, Nat.mul(b, v)))))),
           Nat.add(p3, Nat.mul(b, hi_tail)),
           Nat.add(r3, Nat.mul(b, hi_total)),
           carry_fold(bm, p3, hi_tail))
  e_ht = horner4_tail(b, r0, r1, r2, r3, hi_total)
  +ab = Nat.mul(M.u256_val(b, M.U4{a0, a1, a2, a3}), M.u256_val(b, M.U4{b0, b1, b2, b3}))
  +pv = M.u256_val(b, M.U4{r0, r1, r2, r3})
  e_all_fwd = Equal.trans(Nat, ab, Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(r2, Nat.mul(b, Nat.add(r3, Nat.mul(b, hi_total)))))))), Nat.add(pv, Nat.mul(M.u256_radix4(b), hi_total)),
                Equal.trans(Nat, ab, Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(r2, Nat.mul(b, Nat.add(p3, Nat.mul(b, hi_tail)))))))), Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(r2, Nat.mul(b, Nat.add(r3, Nat.mul(b, hi_total)))))))),
                  Equal.trans(Nat, ab, Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))))), Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(r2, Nat.mul(b, Nat.add(p3, Nat.mul(b, hi_tail)))))))),
                    Equal.trans(Nat, ab, Nat.add(r0, Nat.mul(b, Nat.add(c1, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))))), Nat.add(r0, Nat.mul(b, Nat.add(r1, Nat.mul(b, Nat.add(p2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))))),
                      Equal.trans(Nat, ab, Nat.add(p0, Nat.mul(b, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail)))))))), Nat.add(r0, Nat.mul(b, Nat.add(c1, Nat.add(k1, Nat.mul(b, Nat.add(k2, Nat.mul(b, Nat.add(k3, Nat.mul(b, hi_tail))))))))), e_poly, e_f0),
                      e_f1),
                    e_f2),
                  e_f3),
                e_ht)
  e_eq = Equal.sym(Nat, ab, Nat.add(pv, Nat.mul(M.u256_radix4(b), hi_total)), e_all_fwd)
  h_valid_r = Arith.bool_and_intro(Nat.is_lt(r0, b), Bool.and(Nat.is_lt(r1, b), Bool.and(Nat.is_lt(r2, b), Nat.is_lt(r3, b))), Arith.divmod_rem_lt(p0, bm),
                Arith.bool_and_intro(Nat.is_lt(r1, b), Bool.and(Nat.is_lt(r2, b), Nat.is_lt(r3, b)), Arith.divmod_rem_lt(p1, bm),
                  Arith.bool_and_intro(Nat.is_lt(r2, b), Nat.is_lt(r3, b), Arith.divmod_rem_lt(p2, bm), Arith.divmod_rem_lt(p3, bm))))
  u256_mul_fin(bm, r0, r1, r2, r3, hi_total, ab, h_valid_r,
    eq_dup(Nat, Nat.add(pv, Nat.mul(M.u256_radix4(b), hi_total)), ab, e_eq))

def Laws.u256_mul_exact_and_overflow(bm, a, b):
  match a b:
    case M.U4{+a0, +a1, +a2, +a3} M.U4{+b0, +b1, +b2, +b3}:
      u256_mul_proof_go(bm, a0, a1, a2, a3, b0, b1, b2, b3)

# Law 15: amount_decimal_cap_enforced
def Laws.amount_decimal_cap_enforced(k, extra):
  (hlt =>
     Equal.trans(Bool, Nat.is_le(1n+k, 77n), Nat.is_lt(k, 77n), True{},
       Equal.sym(Bool, Nat.is_lt(k, 77n), Nat.is_le(1n+k, 77n), Arith.nat_lt_to_succ_le(k, 77n)), hlt),
   {==})
