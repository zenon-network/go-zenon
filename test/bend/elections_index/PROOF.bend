import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Phase 3 Constructive Proofs (`test/bend/elections_index/PROOF.bend`)
#
# Proves all 13 open universal non-vacuous laws in LAWS.bend (spec/09 §3.4).
# Pure constructive Bend 2.0.40 proofs with strict left-to-right structural termination.

# =============================================================================
# Section 0: Generic Equality, Boolean, Nat & List Helpers
# =============================================================================

law cong:
  for -A: Type
  for -B: Type
  for -a: A
  for -b: A
  for -f: A -> B
  for  e: {a == b : A}
  {f(a) == f(b) : B}

def cong(A, B, a, b, f, e):
  %e : {f(a) == f(_) : B}
  {==}

law sym_t:
  for -x: Bool
  for  e: {x == True{} : Bool}
  {True{} == x : Bool}

def sym_t(x, e):
  Equal.sym(Bool, x, True{}, e)

law sym_f:
  for -x: Bool
  for  e: {x == False{} : Bool}
  {False{} == x : Bool}

def sym_f(x, e):
  Equal.sym(Bool, x, False{}, e)

law pair_k:
  for -A: Type
  for -B: Type
  for -R: Type
  for  p: A & B
  for  k: A -> B -> R
  R

def pair_k(A, B, R, p, k):
  (a, b) = p
  k(a, b)

law dup_k:
  for -A: Type
  for -x: A
  for -y: A
  for -R: Type
  for  e: {x == y : A}
  ({x == y : A} -> {x == y : A} -> R) -> R

def dup_k(A, x, y, R, e):
  %e : ({x == _ : A} -> {x == _ : A} -> R) -> R
  k => k({==}, {==})

law and_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.and(a, b) == True{} : Bool}
  ({a == True{} : Bool} -> {b == True{} : Bool} -> R) -> R

def and_k(a, b, R, h):
  match a:
    case False{}:
      k => Arith.absurd(R, Arith.bool_false_ne_true(h))
    case True{}:
      k => k({==}, h)

law or_false_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.or(a, b) == False{} : Bool}
  ({a == False{} : Bool} -> {b == False{} : Bool} -> R) -> R

def or_false_k(a, b, R, h):
  match a:
    case True{}:
      k => Arith.absurd(R, Arith.bool_true_ne_false(h))
    case False{}:
      k => k({==}, h)

law bool_and_false_l:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_l(a, b, ha):
  %sym_f(a, ha) : {Bool.and(_, b) == False{} : Bool}
  {==}

law bool_and_false_r:
  for a: Bool
  for b: Bool
  for hb: {b == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_r(a, b, hb):
  match a:
    case False{}:
      {==}
    case True{}:
      hb

law bool_or_false_intro:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  for hb: {b == False{} : Bool}
  {Bool.or(a, b) == False{} : Bool}

def bool_or_false_intro(a, b, ha, hb):
  %sym_f(a, ha) : {Bool.or(_, b) == False{} : Bool}
  hb

law bool_or_true_l:
  for a: Bool
  for b: Bool
  for ha: {a == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_l(a, b, ha):
  %sym_t(a, ha) : {Bool.or(_, b) == True{} : Bool}
  {==}

law bool_or_true_r:
  for a: Bool
  for b: Bool
  for hb: {b == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_r(a, b, hb):
  match a:
    case True{}:
      {==}
    case False{}:
      hb

law bool_not_false_intro:
  for b: Bool
  for h: {b == False{} : Bool}
  {Bool.not(b) == True{} : Bool}

def bool_not_false_intro(b, h):
  %sym_f(b, h) : {Bool.not(_) == True{} : Bool}
  {==}

law bool_not_true_eq_false:
  for b: Bool
  for h: {Bool.not(b) == True{} : Bool}
  {b == False{} : Bool}

def bool_not_true_eq_false(b, h):
  match b:
    case False{}:
      {==}
    case True{}:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(h))

law nat_eq_sym:
  for a: Nat
  for b: Nat
  {Nat.is_eq(a, b) == Nat.is_eq(b, a) : Bool}

def nat_eq_sym(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_eq_sym(ap, bp)

law nat_eq_false_sym:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_eq(a, b) == False{} : Bool}
  {Nat.is_eq(b, a) == False{} : Bool}

def nat_eq_false_sym(a, b, h):
  Equal.trans(Bool, Nat.is_eq(b, a), Nat.is_eq(a, b), False{}, nat_eq_sym(b, a), h)

law nat_lt_trans:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for hab: {Nat.is_lt(a, b) == True{} : Bool}
  for hbc: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_lt_trans(a, b, c, hab, hbc):
  Arith.nat_lt_trans_le(a, b, c, hab, Arith.nat_lt_implies_le(b, c, hbc))

law nat_lt_asym:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(b, a) == False{} : Bool}

def nat_lt_asym(a, b, h):
  Arith.nat_lt_false_of_le(b, a, Arith.nat_lt_implies_le(a, b, h))

law cmp_flip_gt:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == GT{} : Cmp}
  {Nat.cmp(b, a) == LT{} : Cmp}

def cmp_flip_gt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == LT{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, EQ{}, GT{}, c => Cmp.is_eq(c), h)))
    case 0n 1n+_:
      Arith.absurd({GT{} == LT{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, LT{}, GT{}, c => Cmp.is_lt(c), h)))
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      cmp_flip_gt(ap, bp, h)

law cmp_flip_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == LT{} : Cmp}
  {Nat.cmp(b, a) == GT{} : Cmp}

def cmp_flip_lt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == GT{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, EQ{}, LT{}, c => Cmp.is_eq(c), h)))
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      Arith.absurd({LT{} == GT{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, GT{}, LT{}, c => Cmp.is_gt(c), h)))
    case 1n+ap 1n+bp:
      cmp_flip_lt(ap, bp, h)

law cmp_flip_eq:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == EQ{} : Cmp}
  {Nat.cmp(b, a) == EQ{} : Cmp}

def cmp_flip_eq(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      Arith.absurd({GT{} == EQ{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, LT{}, EQ{}, c => Cmp.is_lt(c), h)))
    case 1n+_ 0n:
      Arith.absurd({LT{} == EQ{} : Cmp},
        Arith.bool_true_ne_false(cong(Cmp, Bool, GT{}, EQ{}, c => Cmp.is_gt(c), h)))
    case 1n+ap 1n+bp:
      cmp_flip_eq(ap, bp, h)

law and_true_r_false:
  for a: Bool
  for h: {Bool.and(a, True{}) == False{} : Bool}
  {a == False{} : Bool}

def and_true_r_false(a, h):
  match a:
    case False{}:
      {==}
    case True{}:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_true_ne_false(h))

law nat_sub_le_self:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(Nat.sub(a, b), a) == True{} : Bool}

def nat_sub_le_self(a, b):
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.nat_le_refl(ap)
    case 1n+ap 1n+bp:
      Arith.nat_lt_implies_le(Nat.sub(ap, bp), 1n+ap,
        Arith.nat_le_trans_lt(Nat.sub(ap, bp), ap, 1n+ap, nat_sub_le_self(ap, bp), Arith.nat_lt_succ_self(ap)))

law nat_sub_antitone_r:
  for a: Nat
  for b1: Nat
  for b2: Nat
  for h: {Nat.is_le(b1, b2) == True{} : Bool}
  {Nat.is_le(Nat.sub(a, b2), Nat.sub(a, b1)) == True{} : Bool}

def nat_sub_antitone_r(a, b1, b2, h):
  match a b1 b2:
    case 0n _ _:
      {==}
    case 1n+ap 0n b20:
      nat_sub_le_self(1n+ap, b20)
    case 1n+ap 1n+b1p 0n:
      Arith.absurd({Nat.is_le(1n+ap, Nat.sub(ap, b1p)) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+b1p 1n+b2p:
      nat_sub_antitone_r(ap, b1p, b2p, h)

law nat_min_le_l_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(M.nat_min_step(le, a, b), a) == True{} : Bool}

def nat_min_le_l_step(le, a, b, h):
  match le:
    case True{}:
      Arith.nat_le_refl(a)
    case False{}:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, h))

law nat_min_le_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), a) == True{} : Bool}

def nat_min_le_l(a, b):
  nat_min_le_l_step(Nat.is_le(a, b), a, b, {==})

law nat_min_le_r_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(M.nat_min_step(le, a, b), b) == True{} : Bool}

def nat_min_le_r_step(le, a, b, h):
  match le:
    case True{}:
      h
    case False{}:
      Arith.nat_le_refl(b)

law nat_min_le_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), b) == True{} : Bool}

def nat_min_le_r(a, b):
  nat_min_le_r_step(Nat.is_le(a, b), a, b, {==})

law nat_add_lt_compat_l:
  for k: Nat
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}

def nat_add_lt_compat_l(k, a, b, h):
  match k:
    case 0n:
      h
    case 1n+kp:
      nat_add_lt_compat_l(kp, a, b, h)

law nat_add_lt_compat_r:
  for +a: Nat
  for +b: Nat
  for +k: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.add(a, k), Nat.add(b, k)) == True{} : Bool}

def nat_add_lt_compat_r(a, b, k, h):
  Equal.trans(Bool,
    Nat.is_lt(Nat.add(a, k), Nat.add(b, k)),
    Nat.is_lt(Nat.add(k, a), Nat.add(k, b)),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(Nat.add(a, k), Nat.add(b, k)),
      Nat.is_lt(Nat.add(k, a), Nat.add(b, k)),
      Nat.is_lt(Nat.add(k, a), Nat.add(k, b)),
      cong(Nat, Bool, Nat.add(a, k), Nat.add(k, a), x => Nat.is_lt(x, Nat.add(b, k)), Arith.add_comm(a, k)),
      cong(Nat, Bool, Nat.add(b, k), Nat.add(k, b), y => Nat.is_lt(Nat.add(k, a), y), Arith.add_comm(b, k))),
    nat_add_lt_compat_l(k, a, b, h))

law div_floor_bounds:
  for +num: Nat
  for +dp: Nat
  {Nat.is_le(Nat.mul(Nat.div(num, 1n+dp), 1n+dp), num) == True{} : Bool}
  & {Nat.is_lt(num, Nat.mul(1n+Nat.div(num, 1n+dp), 1n+dp)) == True{} : Bool}

def div_floor_bounds(num, dp):
  +d = {1n+dp : Nat}
  +q = Nat.div(num, d)
  +r = Nat.mod(num, d)
  p1 = Equal.trans(Bool,
    Nat.is_le(Nat.mul(q, d), num),
    Nat.is_le(Nat.mul(q, d), Nat.add(Nat.mul(q, d), r)),
    True{},
    cong(Nat, Bool, num, Nat.add(Nat.mul(q, d), r), y => Nat.is_le(Nat.mul(q, d), y),
      Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), num, Arith.divmod_euclid(num, dp))),
    Arith.nat_le_add_r(Nat.mul(q, d), r))
  h_lt2 = Equal.trans(Bool,
    Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
    Nat.is_lt(Nat.add(r, Nat.mul(q, d)), Nat.add(d, Nat.mul(q, d))),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
      Nat.is_lt(Nat.add(r, Nat.mul(q, d)), Nat.add(Nat.mul(q, d), d)),
      Nat.is_lt(Nat.add(r, Nat.mul(q, d)), Nat.add(d, Nat.mul(q, d))),
      cong(Nat, Bool, Nat.add(Nat.mul(q, d), r), Nat.add(r, Nat.mul(q, d)),
        x => Nat.is_lt(x, Nat.add(Nat.mul(q, d), d)), Arith.add_comm(Nat.mul(q, d), r)),
      cong(Nat, Bool, Nat.add(Nat.mul(q, d), d), Nat.add(d, Nat.mul(q, d)),
        y => Nat.is_lt(Nat.add(r, Nat.mul(q, d)), y), Arith.add_comm(Nat.mul(q, d), d))),
    nat_add_lt_compat_r(r, d, Nat.mul(q, d), Arith.divmod_rem_lt(num, dp)))
  p2 = Equal.trans(Bool,
    Nat.is_lt(num, Nat.mul(1n+q, d)),
    Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(num, Nat.mul(1n+q, d)),
      Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.mul(1n+q, d)),
      Nat.is_lt(Nat.add(Nat.mul(q, d), r), Nat.add(Nat.mul(q, d), d)),
      cong(Nat, Bool, num, Nat.add(Nat.mul(q, d), r), x => Nat.is_lt(x, Nat.mul(1n+q, d)),
        Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), num, Arith.divmod_euclid(num, dp))),
      cong(Nat, Bool, Nat.add(d, Nat.mul(q, d)), Nat.add(Nat.mul(q, d), d),
        y => Nat.is_lt(Nat.add(Nat.mul(q, d), r), y), Arith.add_comm(d, Nat.mul(q, d)))),
    h_lt2)
  (p1, p2)

# =============================================================================
# Section 1: Incremental DelegationIndex Equivalence, Spec Sanity & Rollback (Laws 1-3)
# =============================================================================

# --- Map lookup & uniqueness lemmas for pillars, delegs, bals, idx ---

# Pillars
law pillars_has_remove_eq_step:
  for hit: Bool
  for +n: Nat
  for st: Nat
  for act: Bool
  for +p: Nat
  for rest: List<&2, M.PillarRec>
  for hhit: {Nat.is_eq(n, p) == hit : Bool}
  for ih: {M.pillars_has(M.pillars_remove(rest, p), p) == False{} : Bool}
  {M.pillars_has(M.pillars_remove_keep(hit, M.PRec{n, st, act}, M.pillars_remove(rest, p)), p) == False{} : Bool}

def pillars_has_remove_eq_step(hit, n, st, act, p, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(n, p), M.pillars_has(M.pillars_remove(rest, p), p), hhit, ih)

law pillars_has_remove_eq:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  {M.pillars_has(M.pillars_remove(ps, p), p) == False{} : Bool}

def pillars_has_remove_eq(ps, p):
  match ps:
    case Nil{}:
      {==}
    case M.PRec{+n, st, act} <> +rest:
      pillars_has_remove_eq_step(Nat.is_eq(n, p), n, st, act, p, rest, {==}, pillars_has_remove_eq(rest, p))

law pillars_has_remove_false_step:
  for hit: Bool
  for +n: Nat
  for st: Nat
  for act: Bool
  for +p: Nat
  for +q: Nat
  for rest: List<&2, M.PillarRec>
  for hne: {Nat.is_eq(n, q) == False{} : Bool}
  for ih: {M.pillars_has(M.pillars_remove(rest, p), q) == False{} : Bool}
  {M.pillars_has(M.pillars_remove_keep(hit, M.PRec{n, st, act}, M.pillars_remove(rest, p)), q) == False{} : Bool}

def pillars_has_remove_false_step(hit, n, st, act, p, q, rest, hne, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(n, q), M.pillars_has(M.pillars_remove(rest, p), q), hne, ih)

law pillars_has_remove_false:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  for +q: Nat
  for habs: {M.pillars_has(ps, q) == False{} : Bool}
  {M.pillars_has(M.pillars_remove(ps, p), q) == False{} : Bool}

def pillars_has_remove_false(ps, p, q, habs):
  match ps:
    case Nil{}:
      {==}
    case M.PRec{+n, st, act} <> +rest:
      or_false_k(Nat.is_eq(n, q), M.pillars_has(rest, q),
        {M.pillars_has(M.pillars_remove(M.PRec{n, st, act} <> rest, p), q) == False{} : Bool}, habs)(hne => hr =>
          pillars_has_remove_false_step(Nat.is_eq(n, p), n, st, act, p, q, rest, hne,
            pillars_has_remove_false(rest, p, q, hr)))

law pillars_no_dups_remove_step:
  for hit: Bool
  for +n: Nat
  for st: Nat
  for act: Bool
  for +p: Nat
  for +rest: List<&2, M.PillarRec>
  for habs: {M.pillars_has(rest, n) == False{} : Bool}
  for ih: {M.pillars_no_dups(M.pillars_remove(rest, p)) == True{} : Bool}
  {M.pillars_no_dups(M.pillars_remove_keep(hit, M.PRec{n, st, act}, M.pillars_remove(rest, p))) == True{} : Bool}

def pillars_no_dups_remove_step(hit, n, st, act, p, rest, habs, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      Arith.bool_and_intro(
        Bool.not(M.pillars_has(M.pillars_remove(rest, p), n)),
        M.pillars_no_dups(M.pillars_remove(rest, p)),
        bool_not_false_intro(M.pillars_has(M.pillars_remove(rest, p), n), pillars_has_remove_false(rest, p, n, habs)),
        ih)

law pillars_no_dups_remove:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  for hnd: {M.pillars_no_dups(ps) == True{} : Bool}
  {M.pillars_no_dups(M.pillars_remove(ps, p)) == True{} : Bool}

def pillars_no_dups_remove(ps, p, hnd):
  match ps:
    case Nil{}:
      {==}
    case M.PRec{+n, st, act} <> +rest:
      and_k(Bool.not(M.pillars_has(rest, n)), M.pillars_no_dups(rest),
        {M.pillars_no_dups(M.pillars_remove(M.PRec{n, st, act} <> rest, p)) == True{} : Bool}, hnd)(hnot => hndr =>
          pillars_no_dups_remove_step(Nat.is_eq(n, p), n, st, act, p, rest,
            bool_not_true_eq_false(M.pillars_has(rest, n), hnot),
            pillars_no_dups_remove(rest, p, hndr)))

law pillars_no_dups_set:
  for +ps: List<&2, M.PillarRec>
  for +p: Nat
  for st: Nat
  for act: Bool
  for hnd: {M.pillars_no_dups(ps) == True{} : Bool}
  {M.pillars_no_dups(M.pillars_set(ps, p, st, act)) == True{} : Bool}

def pillars_no_dups_set(ps, p, st, act, hnd):
  Arith.bool_and_intro(
    Bool.not(M.pillars_has(M.pillars_remove(ps, p), p)),
    M.pillars_no_dups(M.pillars_remove(ps, p)),
    bool_not_false_intro(M.pillars_has(M.pillars_remove(ps, p), p), pillars_has_remove_eq(ps, p)),
    pillars_no_dups_remove(ps, p, hnd))

law pillar_is_active_remove_ne_step:
  for hit: Bool
  for +n: Nat
  for st: Nat
  for +act: Bool
  for +p: Nat
  for +q: Nat
  for rest: List<&2, M.PillarRec>
  for hhit: {Nat.is_eq(n, p) == hit : Bool}
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  for ih: {M.pillar_is_active(M.pillars_remove(rest, p), q) == M.pillar_is_active(rest, q) : Bool}
  {M.pillar_is_active(M.pillars_remove_keep(hit, M.PRec{n, st, act}, M.pillars_remove(rest, p)), q) ==
   M.pick_bool(Nat.is_eq(n, q), act, M.pillar_is_active(rest, q)) : Bool}

def pillar_is_active_remove_ne_step(hit, n, st, act, p, q, rest, hhit, hne, ih):
  match hit:
    case True{}:
      np_eq = Arith.nat_eq_to_equal(n, p, hhit)
      hnq_f = Equal.trans(Bool, Nat.is_eq(n, q), Nat.is_eq(p, q), False{},
        cong(Nat, Bool, n, p, x => Nat.is_eq(x, q), np_eq), hne)
      %sym_f(Nat.is_eq(n, q), hnq_f) : {M.pillar_is_active(M.pillars_remove(rest, p), q) == M.pick_bool(_, act, M.pillar_is_active(rest, q)) : Bool}
      ih
    case False{}:
      cong(Bool, Bool, M.pillar_is_active(M.pillars_remove(rest, p), q), M.pillar_is_active(rest, q),
        r => M.pick_bool(Nat.is_eq(n, q), act, r), ih)

law pillar_is_active_remove_ne:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  for +q: Nat
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.pillar_is_active(M.pillars_remove(ps, p), q) == M.pillar_is_active(ps, q) : Bool}

def pillar_is_active_remove_ne(ps, p, q, hne):
  match ps:
    case Nil{}:
      {==}
    case M.PRec{+n, st, +act} <> +rest:
      dup_k(Bool, Nat.is_eq(p, q), False{},
        {M.pillar_is_active(M.pillars_remove(M.PRec{n, st, act} <> rest, p), q) ==
         M.pillar_is_active(M.PRec{n, st, act} <> rest, q) : Bool}, hne)(h1 => h2 =>
          pillar_is_active_remove_ne_step(Nat.is_eq(n, p), n, st, act, p, q, rest, {==}, h1,
            pillar_is_active_remove_ne(rest, p, q, h2)))

law pillar_is_active_set_eq:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  for st: Nat
  for act: Bool
  {M.pillar_is_active(M.pillars_set(ps, p, st, act), p) == act : Bool}

def pillar_is_active_set_eq(ps, p, st, act):
  %sym_t(Nat.is_eq(p, p), Arith.nat_eq_refl(p)) : {M.pick_bool(_, act, M.pillar_is_active(M.pillars_remove(ps, p), p)) == act : Bool}
  {==}

law pillar_is_active_set_ne:
  for ps: List<&2, M.PillarRec>
  for +p: Nat
  for +q: Nat
  for st: Nat
  for act: Bool
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.pillar_is_active(M.pillars_set(ps, p, st, act), q) == M.pillar_is_active(ps, q) : Bool}

def pillar_is_active_set_ne(ps, p, q, st, act, hne):
  dup_k(Bool, Nat.is_eq(p, q), False{},
    {M.pillar_is_active(M.pillars_set(ps, p, st, act), q) == M.pillar_is_active(ps, q) : Bool}, hne)(h1 => h2 =>
      %sym_f(Nat.is_eq(p, q), h1) : {M.pick_bool(_, act, M.pillar_is_active(M.pillars_remove(ps, p), q)) == M.pillar_is_active(ps, q) : Bool}
      pillar_is_active_remove_ne(ps, p, q, h2))

# Delegations
law delegs_has_remove_eq_step:
  for hit: Bool
  for +bk: Nat
  for dp: Nat
  for +b: Nat
  for rest: List<&2, M.DelegRec>
  for hhit: {Nat.is_eq(bk, b) == hit : Bool}
  for ih: {M.delegs_has(M.delegs_remove(rest, b), b) == False{} : Bool}
  {M.delegs_has(M.delegs_remove_keep(hit, M.DRec{bk, dp}, M.delegs_remove(rest, b)), b) == False{} : Bool}

def delegs_has_remove_eq_step(hit, bk, dp, b, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(bk, b), M.delegs_has(M.delegs_remove(rest, b), b), hhit, ih)

law delegs_has_remove_eq:
  for ds: List<&2, M.DelegRec>
  for +b: Nat
  {M.delegs_has(M.delegs_remove(ds, b), b) == False{} : Bool}

def delegs_has_remove_eq(ds, b):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, dp} <> +rest:
      delegs_has_remove_eq_step(Nat.is_eq(bk, b), bk, dp, b, rest, {==}, delegs_has_remove_eq(rest, b))

law delegs_has_remove_false_step:
  for hit: Bool
  for +bk: Nat
  for dp: Nat
  for +b: Nat
  for +q: Nat
  for rest: List<&2, M.DelegRec>
  for hne: {Nat.is_eq(bk, q) == False{} : Bool}
  for ih: {M.delegs_has(M.delegs_remove(rest, b), q) == False{} : Bool}
  {M.delegs_has(M.delegs_remove_keep(hit, M.DRec{bk, dp}, M.delegs_remove(rest, b)), q) == False{} : Bool}

def delegs_has_remove_false_step(hit, bk, dp, b, q, rest, hne, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(bk, q), M.delegs_has(M.delegs_remove(rest, b), q), hne, ih)

law delegs_has_remove_false:
  for ds: List<&2, M.DelegRec>
  for +b: Nat
  for +q: Nat
  for habs: {M.delegs_has(ds, q) == False{} : Bool}
  {M.delegs_has(M.delegs_remove(ds, b), q) == False{} : Bool}

def delegs_has_remove_false(ds, b, q, habs):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, dp} <> +rest:
      or_false_k(Nat.is_eq(bk, q), M.delegs_has(rest, q),
        {M.delegs_has(M.delegs_remove(M.DRec{bk, dp} <> rest, b), q) == False{} : Bool}, habs)(hne => hr =>
          delegs_has_remove_false_step(Nat.is_eq(bk, b), bk, dp, b, q, rest, hne,
            delegs_has_remove_false(rest, b, q, hr)))

law delegs_no_dups_remove_step:
  for hit: Bool
  for +bk: Nat
  for dp: Nat
  for +b: Nat
  for +rest: List<&2, M.DelegRec>
  for habs: {M.delegs_has(rest, bk) == False{} : Bool}
  for ih: {M.delegs_no_dups(M.delegs_remove(rest, b)) == True{} : Bool}
  {M.delegs_no_dups(M.delegs_remove_keep(hit, M.DRec{bk, dp}, M.delegs_remove(rest, b))) == True{} : Bool}

def delegs_no_dups_remove_step(hit, bk, dp, b, rest, habs, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      Arith.bool_and_intro(
        Bool.not(M.delegs_has(M.delegs_remove(rest, b), bk)),
        M.delegs_no_dups(M.delegs_remove(rest, b)),
        bool_not_false_intro(M.delegs_has(M.delegs_remove(rest, b), bk), delegs_has_remove_false(rest, b, bk, habs)),
        ih)

law delegs_no_dups_remove:
  for ds: List<&2, M.DelegRec>
  for +b: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.delegs_no_dups(M.delegs_remove(ds, b)) == True{} : Bool}

def delegs_no_dups_remove(ds, b, hnd):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, dp} <> +rest:
      and_k(Bool.not(M.delegs_has(rest, bk)), M.delegs_no_dups(rest),
        {M.delegs_no_dups(M.delegs_remove(M.DRec{bk, dp} <> rest, b)) == True{} : Bool}, hnd)(hnot => hndr =>
          delegs_no_dups_remove_step(Nat.is_eq(bk, b), bk, dp, b, rest,
            bool_not_true_eq_false(M.delegs_has(rest, bk), hnot),
            delegs_no_dups_remove(rest, b, hndr)))

law delegs_no_dups_set:
  for +ds: List<&2, M.DelegRec>
  for +b: Nat
  for dp: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.delegs_no_dups(M.delegs_set(ds, b, dp)) == True{} : Bool}

def delegs_no_dups_set(ds, b, dp, hnd):
  Arith.bool_and_intro(
    Bool.not(M.delegs_has(M.delegs_remove(ds, b), b)),
    M.delegs_no_dups(M.delegs_remove(ds, b)),
    bool_not_false_intro(M.delegs_has(M.delegs_remove(ds, b), b), delegs_has_remove_eq(ds, b)),
    delegs_no_dups_remove(ds, b, hnd))

law delegs_remove_absent:
  for ds: List<&2, M.DelegRec>
  for +b: Nat
  for habs: {M.delegs_has(ds, b) == False{} : Bool}
  {M.delegs_remove(ds, b) == ds : List<&2, M.DelegRec>}

def delegs_remove_absent(ds, b, habs):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, +dp} <> +rest:
      or_false_k(Nat.is_eq(bk, b), M.delegs_has(rest, b),
        {M.delegs_remove(M.DRec{bk, dp} <> rest, b) == M.DRec{bk, dp} <> rest : List<&2, M.DelegRec>}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(bk, b), hne) : {M.delegs_remove_keep(_, M.DRec{bk, dp}, M.delegs_remove(rest, b)) == M.DRec{bk, dp} <> rest : List<&2, M.DelegRec>}
          cong(List<&2, M.DelegRec>, List<&2, M.DelegRec>, M.delegs_remove(rest, b), rest,
            xs => M.DRec{bk, dp} <> xs, delegs_remove_absent(rest, b, hr)))

law deleg_get_absent:
  for ds: List<&2, M.DelegRec>
  for +b: Nat
  for habs: {M.delegs_has(ds, b) == False{} : Bool}
  {M.deleg_get(ds, b) == None{} : Maybe<&2, Nat>}

def deleg_get_absent(ds, b, habs):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, dp} <> +rest:
      or_false_k(Nat.is_eq(bk, b), M.delegs_has(rest, b),
        {M.deleg_get(M.DRec{bk, dp} <> rest, b) == None{} : Maybe<&2, Nat>}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(bk, b), hne) : {M.pick_maybe_nat(_, dp, M.deleg_get(rest, b)) == None{} : Maybe<&2, Nat>}
          deleg_get_absent(rest, b, hr))

# Balances
law bals_has_remove_eq_step:
  for hit: Bool
  for +ad: Nat
  for z: Nat
  for +a: Nat
  for rest: List<&2, M.BalRec>
  for hhit: {Nat.is_eq(ad, a) == hit : Bool}
  for ih: {M.bals_has(M.bals_remove(rest, a), a) == False{} : Bool}
  {M.bals_has(M.bals_remove_keep(hit, M.BRec{ad, z}, M.bals_remove(rest, a)), a) == False{} : Bool}

def bals_has_remove_eq_step(hit, ad, z, a, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(ad, a), M.bals_has(M.bals_remove(rest, a), a), hhit, ih)

law bals_has_remove_eq:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  {M.bals_has(M.bals_remove(bs, a), a) == False{} : Bool}

def bals_has_remove_eq(bs, a):
  match bs:
    case Nil{}:
      {==}
    case M.BRec{+ad, z} <> +rest:
      bals_has_remove_eq_step(Nat.is_eq(ad, a), ad, z, a, rest, {==}, bals_has_remove_eq(rest, a))

law bals_has_remove_false_step:
  for hit: Bool
  for +ad: Nat
  for z: Nat
  for +a: Nat
  for +q: Nat
  for rest: List<&2, M.BalRec>
  for hne: {Nat.is_eq(ad, q) == False{} : Bool}
  for ih: {M.bals_has(M.bals_remove(rest, a), q) == False{} : Bool}
  {M.bals_has(M.bals_remove_keep(hit, M.BRec{ad, z}, M.bals_remove(rest, a)), q) == False{} : Bool}

def bals_has_remove_false_step(hit, ad, z, a, q, rest, hne, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(ad, q), M.bals_has(M.bals_remove(rest, a), q), hne, ih)

law bals_has_remove_false:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  for +q: Nat
  for habs: {M.bals_has(bs, q) == False{} : Bool}
  {M.bals_has(M.bals_remove(bs, a), q) == False{} : Bool}

def bals_has_remove_false(bs, a, q, habs):
  match bs:
    case Nil{}:
      {==}
    case M.BRec{+ad, z} <> +rest:
      or_false_k(Nat.is_eq(ad, q), M.bals_has(rest, q),
        {M.bals_has(M.bals_remove(M.BRec{ad, z} <> rest, a), q) == False{} : Bool}, habs)(hne => hr =>
          bals_has_remove_false_step(Nat.is_eq(ad, a), ad, z, a, q, rest, hne,
            bals_has_remove_false(rest, a, q, hr)))

law bals_no_dups_remove_step:
  for hit: Bool
  for +ad: Nat
  for z: Nat
  for +a: Nat
  for +rest: List<&2, M.BalRec>
  for habs: {M.bals_has(rest, ad) == False{} : Bool}
  for ih: {M.bals_no_dups(M.bals_remove(rest, a)) == True{} : Bool}
  {M.bals_no_dups(M.bals_remove_keep(hit, M.BRec{ad, z}, M.bals_remove(rest, a))) == True{} : Bool}

def bals_no_dups_remove_step(hit, ad, z, a, rest, habs, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      Arith.bool_and_intro(
        Bool.not(M.bals_has(M.bals_remove(rest, a), ad)),
        M.bals_no_dups(M.bals_remove(rest, a)),
        bool_not_false_intro(M.bals_has(M.bals_remove(rest, a), ad), bals_has_remove_false(rest, a, ad, habs)),
        ih)

law bals_no_dups_remove:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  for hnd: {M.bals_no_dups(bs) == True{} : Bool}
  {M.bals_no_dups(M.bals_remove(bs, a)) == True{} : Bool}

def bals_no_dups_remove(bs, a, hnd):
  match bs:
    case Nil{}:
      {==}
    case M.BRec{+ad, z} <> +rest:
      and_k(Bool.not(M.bals_has(rest, ad)), M.bals_no_dups(rest),
        {M.bals_no_dups(M.bals_remove(M.BRec{ad, z} <> rest, a)) == True{} : Bool}, hnd)(hnot => hndr =>
          bals_no_dups_remove_step(Nat.is_eq(ad, a), ad, z, a, rest,
            bool_not_true_eq_false(M.bals_has(rest, ad), hnot),
            bals_no_dups_remove(rest, a, hndr)))

law bals_no_dups_set:
  for +bs: List<&2, M.BalRec>
  for +a: Nat
  for z: Nat
  for hnd: {M.bals_no_dups(bs) == True{} : Bool}
  {M.bals_no_dups(M.bals_set(bs, a, z)) == True{} : Bool}

def bals_no_dups_set(bs, a, z, hnd):
  Arith.bool_and_intro(
    Bool.not(M.bals_has(M.bals_remove(bs, a), a)),
    M.bals_no_dups(M.bals_remove(bs, a)),
    bool_not_false_intro(M.bals_has(M.bals_remove(bs, a), a), bals_has_remove_eq(bs, a)),
    bals_no_dups_remove(bs, a, hnd))

law bal_get_remove_ne_step:
  for hit: Bool
  for +ad: Nat
  for +z: Nat
  for +a: Nat
  for +q: Nat
  for rest: List<&2, M.BalRec>
  for hhit: {Nat.is_eq(ad, a) == hit : Bool}
  for hne: {Nat.is_eq(a, q) == False{} : Bool}
  for ih: {M.bal_get(M.bals_remove(rest, a), q) == M.bal_get(rest, q) : Nat}
  {M.bal_get(M.bals_remove_keep(hit, M.BRec{ad, z}, M.bals_remove(rest, a)), q) ==
   M.pick_nat(Nat.is_eq(ad, q), z, M.bal_get(rest, q)) : Nat}

def bal_get_remove_ne_step(hit, ad, z, a, q, rest, hhit, hne, ih):
  match hit:
    case True{}:
      ad_a = Arith.nat_eq_to_equal(ad, a, hhit)
      haq_f = Equal.trans(Bool, Nat.is_eq(ad, q), Nat.is_eq(a, q), False{},
        cong(Nat, Bool, ad, a, x => Nat.is_eq(x, q), ad_a), hne)
      %sym_f(Nat.is_eq(ad, q), haq_f) : {M.bal_get(M.bals_remove(rest, a), q) == M.pick_nat(_, z, M.bal_get(rest, q)) : Nat}
      ih
    case False{}:
      cong(Nat, Nat, M.bal_get(M.bals_remove(rest, a), q), M.bal_get(rest, q),
        r => M.pick_nat(Nat.is_eq(ad, q), z, r), ih)

law bal_get_remove_ne:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  for +q: Nat
  for hne: {Nat.is_eq(a, q) == False{} : Bool}
  {M.bal_get(M.bals_remove(bs, a), q) == M.bal_get(bs, q) : Nat}

def bal_get_remove_ne(bs, a, q, hne):
  match bs:
    case Nil{}:
      {==}
    case M.BRec{+ad, +z} <> +rest:
      dup_k(Bool, Nat.is_eq(a, q), False{},
        {M.bal_get(M.bals_remove(M.BRec{ad, z} <> rest, a), q) ==
         M.bal_get(M.BRec{ad, z} <> rest, q) : Nat}, hne)(h1 => h2 =>
          bal_get_remove_ne_step(Nat.is_eq(ad, a), ad, z, a, q, rest, {==}, h1, bal_get_remove_ne(rest, a, q, h2)))

law bal_get_set_eq:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  for z: Nat
  {M.bal_get(M.bals_set(bs, a, z), a) == z : Nat}

def bal_get_set_eq(bs, a, z):
  %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) : {M.pick_nat(_, z, M.bal_get(M.bals_remove(bs, a), a)) == z : Nat}
  {==}

law bal_get_set_ne:
  for bs: List<&2, M.BalRec>
  for +a: Nat
  for +q: Nat
  for z: Nat
  for hne: {Nat.is_eq(a, q) == False{} : Bool}
  {M.bal_get(M.bals_set(bs, a, z), q) == M.bal_get(bs, q) : Nat}

def bal_get_set_ne(bs, a, q, z, hne):
  dup_k(Bool, Nat.is_eq(a, q), False{},
    {M.bal_get(M.bals_set(bs, a, z), q) == M.bal_get(bs, q) : Nat}, hne)(h1 => h2 =>
      %sym_f(Nat.is_eq(a, q), h1) : {M.pick_nat(_, z, M.bal_get(M.bals_remove(bs, a), q)) == M.bal_get(bs, q) : Nat}
      bal_get_remove_ne(bs, a, q, h2))

# Weight Index map
law idx_get_remove_eq_step:
  for hit: Bool
  for +n: Nat
  for w: Nat
  for +p: Nat
  for rest: List<&2, M.WeightEntry>
  for hhit: {Nat.is_eq(n, p) == hit : Bool}
  for ih: {M.idx_get_weight(M.idx_remove(rest, p), p) == 0n : Nat}
  {M.idx_get_weight(M.idx_remove_keep(hit, M.WEnt{n, w}, M.idx_remove(rest, p)), p) == 0n : Nat}

def idx_get_remove_eq_step(hit, n, w, p, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      %sym_f(Nat.is_eq(n, p), hhit) : {M.pick_nat(_, w, M.idx_get_weight(M.idx_remove(rest, p), p)) == 0n : Nat}
      ih

law idx_get_remove_eq:
  for idx: List<&2, M.WeightEntry>
  for +p: Nat
  {M.idx_get_weight(M.idx_remove(idx, p), p) == 0n : Nat}

def idx_get_remove_eq(idx, p):
  match idx:
    case Nil{}:
      {==}
    case M.WEnt{+n, w} <> +rest:
      idx_get_remove_eq_step(Nat.is_eq(n, p), n, w, p, rest, {==}, idx_get_remove_eq(rest, p))

law idx_get_remove_ne_step:
  for hit: Bool
  for +n: Nat
  for +w: Nat
  for +p: Nat
  for +q: Nat
  for rest: List<&2, M.WeightEntry>
  for hhit: {Nat.is_eq(n, p) == hit : Bool}
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  for ih: {M.idx_get_weight(M.idx_remove(rest, p), q) == M.idx_get_weight(rest, q) : Nat}
  {M.idx_get_weight(M.idx_remove_keep(hit, M.WEnt{n, w}, M.idx_remove(rest, p)), q) ==
   M.pick_nat(Nat.is_eq(n, q), w, M.idx_get_weight(rest, q)) : Nat}

def idx_get_remove_ne_step(hit, n, w, p, q, rest, hhit, hne, ih):
  match hit:
    case True{}:
      np_eq = Arith.nat_eq_to_equal(n, p, hhit)
      hnq_f = Equal.trans(Bool, Nat.is_eq(n, q), Nat.is_eq(p, q), False{},
        cong(Nat, Bool, n, p, x => Nat.is_eq(x, q), np_eq), hne)
      %sym_f(Nat.is_eq(n, q), hnq_f) : {M.idx_get_weight(M.idx_remove(rest, p), q) == M.pick_nat(_, w, M.idx_get_weight(rest, q)) : Nat}
      ih
    case False{}:
      cong(Nat, Nat, M.idx_get_weight(M.idx_remove(rest, p), q), M.idx_get_weight(rest, q),
        r => M.pick_nat(Nat.is_eq(n, q), w, r), ih)

law idx_get_remove_ne:
  for idx: List<&2, M.WeightEntry>
  for +p: Nat
  for +q: Nat
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.idx_get_weight(M.idx_remove(idx, p), q) == M.idx_get_weight(idx, q) : Nat}

def idx_get_remove_ne(idx, p, q, hne):
  match idx:
    case Nil{}:
      {==}
    case M.WEnt{+n, +w} <> +rest:
      dup_k(Bool, Nat.is_eq(p, q), False{},
        {M.idx_get_weight(M.idx_remove(M.WEnt{n, w} <> rest, p), q) ==
         M.idx_get_weight(M.WEnt{n, w} <> rest, q) : Nat}, hne)(h1 => h2 =>
          idx_get_remove_ne_step(Nat.is_eq(n, p), n, w, p, q, rest, {==}, h1, idx_get_remove_ne(rest, p, q, h2)))

law idx_get_set_eq:
  for idx: List<&2, M.WeightEntry>
  for +p: Nat
  for w: Nat
  {M.idx_get_weight(M.idx_set(idx, p, w), p) == w : Nat}

def idx_get_set_eq(idx, p, w):
  %sym_t(Nat.is_eq(p, p), Arith.nat_eq_refl(p)) : {M.pick_nat(_, w, M.idx_get_weight(M.idx_remove(idx, p), p)) == w : Nat}
  {==}

law idx_get_set_ne:
  for idx: List<&2, M.WeightEntry>
  for +p: Nat
  for +q: Nat
  for w: Nat
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.idx_get_weight(M.idx_set(idx, p, w), q) == M.idx_get_weight(idx, q) : Nat}

def idx_get_set_ne(idx, p, q, w, hne):
  dup_k(Bool, Nat.is_eq(p, q), False{},
    {M.idx_get_weight(M.idx_set(idx, p, w), q) == M.idx_get_weight(idx, q) : Nat}, hne)(h1 => h2 =>
      %sym_f(Nat.is_eq(p, q), h1) : {M.pick_nat(_, w, M.idx_get_weight(M.idx_remove(idx, p), q)) == M.idx_get_weight(idx, q) : Nat}
      idx_get_remove_ne(idx, p, q, h2))

# --- Full-Scan sum_delegated_znn update lemmas ---

law sum_add_if_comm:
  for c1: Bool
  for c2: Bool
  for +v1: Nat
  for +v2: Nat
  for +s: Nat
  {M.sum_add_if(c1, v1, M.sum_add_if(c2, v2, s)) == M.sum_add_if(c2, v2, M.sum_add_if(c1, v1, s)) : Nat}

def sum_add_if_comm(c1, c2, v1, v2, s):
  match c1 c2:
    case False{} False{}:
      {==}
    case False{} True{}:
      {==}
    case True{} False{}:
      {==}
    case True{} True{}:
      Equal.trans(Nat,
        Nat.add(v1, Nat.add(v2, s)),
        Nat.add(Nat.add(v1, v2), s),
        Nat.add(v2, Nat.add(v1, s)),
        Equal.sym(Nat, Nat.add(Nat.add(v1, v2), s), Nat.add(v1, Nat.add(v2, s)), Arith.add_assoc(v1, v2, s)),
        Equal.trans(Nat,
          Nat.add(Nat.add(v1, v2), s),
          Nat.add(Nat.add(v2, v1), s),
          Nat.add(v2, Nat.add(v1, s)),
          cong(Nat, Nat, Nat.add(v1, v2), Nat.add(v2, v1), x => Nat.add(x, s), Arith.add_comm(v1, v2)),
          Arith.add_assoc(v2, v1, s)))

law sum_deleg_remove_step:
  for hit: Bool
  for +bk: Nat
  for +dp: Nat
  for +b: Nat
  for +rest: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +q: Nat
  for hhit: {Nat.is_eq(bk, b) == hit : Bool}
  for habs: {M.delegs_has(rest, bk) == False{} : Bool}
  for ih: {M.sum_add_if(M.maybe_nat_eq(M.deleg_get(rest, b), Some{q}), M.bal_get(bs, b), M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)) == M.sum_delegated_znn(rest, bs, q) : Nat}
  {M.sum_add_if(M.maybe_nat_eq(M.pick_maybe_nat(hit, dp, M.deleg_get(rest, b)), Some{q}), M.bal_get(bs, b),
     M.sum_delegated_znn(M.delegs_remove_keep(hit, M.DRec{bk, dp}, M.delegs_remove(rest, b)), bs, q)) ==
   M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, bs, q)) : Nat}

def sum_deleg_remove_step(hit, bk, dp, b, rest, bs, q, hhit, habs, ih):
  match hit:
    case True{}:
      bk_b = Arith.nat_eq_to_equal(bk, b, hhit)
      dup_k(Nat, bk, b,
        {M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, b), M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)) ==
         M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, bs, q)) : Nat}, bk_b)(e1 => e2 =>
          habs_b = Equal.trans(Bool, M.delegs_has(rest, b), M.delegs_has(rest, bk), False{},
            cong(Nat, Bool, b, bk, x => M.delegs_has(rest, x), Equal.sym(Nat, bk, b, e1)), habs)
          e_rem = delegs_remove_absent(rest, b, habs_b)
          Equal.trans(Nat,
            M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, b), M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)),
            M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)),
            M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, bs, q)),
            cong(Nat, Nat, b, bk, x => M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, x), M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)),
              Equal.sym(Nat, bk, b, e2)),
            cong(List<&2, M.DelegRec>, Nat, M.delegs_remove(rest, b), rest,
              xs => M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(xs, bs, q)), e_rem)))
    case False{}:
      # sum_add_if(cond1, v1, sum_add_if(cond2, v2, s)) == sum_add_if(cond2, v2, sum_add_if(cond1, v1, s))
      +c1 = M.maybe_nat_eq(M.deleg_get(rest, b), Some{q})
      +c2 = Nat.is_eq(dp, q)
      +v1 = M.bal_get(bs, b)
      +v2 = M.bal_get(bs, bk)
      +s0 = M.sum_delegated_znn(M.delegs_remove(rest, b), bs, q)
      Equal.trans(Nat,
        M.sum_add_if(c1, v1, M.sum_add_if(c2, v2, s0)),
        M.sum_add_if(c2, v2, M.sum_add_if(c1, v1, s0)),
        M.sum_add_if(c2, v2, M.sum_delegated_znn(rest, bs, q)),
        sum_add_if_comm(c1, c2, v1, v2, s0),
        cong(Nat, Nat, M.sum_add_if(c1, v1, s0), M.sum_delegated_znn(rest, bs, q),
          r => M.sum_add_if(c2, v2, r), ih))

law sum_deleg_remove:
  for ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +b: Nat
  for +q: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, b), Some{q}), M.bal_get(bs, b), M.sum_delegated_znn(M.delegs_remove(ds, b), bs, q)) ==
   M.sum_delegated_znn(ds, bs, q) : Nat}

def sum_deleg_remove(ds, bs, b, q, hnd):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, +dp} <> +rest:
      and_k(Bool.not(M.delegs_has(rest, bk)), M.delegs_no_dups(rest),
        {M.sum_add_if(M.maybe_nat_eq(M.deleg_get(M.DRec{bk, dp} <> rest, b), Some{q}), M.bal_get(bs, b),
           M.sum_delegated_znn(M.delegs_remove(M.DRec{bk, dp} <> rest, b), bs, q)) ==
         M.sum_delegated_znn(M.DRec{bk, dp} <> rest, bs, q) : Nat}, hnd)(hnot => hndr =>
          sum_deleg_remove_step(Nat.is_eq(bk, b), bk, dp, b, rest, bs, q, {==},
            bool_not_true_eq_false(M.delegs_has(rest, bk), hnot),
            sum_deleg_remove(rest, bs, b, q, hndr)))

# Changing bal_get(bs, addr) from old_b to new_b affects sum_delegated_znn ONLY for deleg_get(ds, addr)
law sum_deleg_bal_set_absent_step:
  for +bk: Nat
  for +dp: Nat
  for +rest: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for hne: {Nat.is_eq(bk, addr) == False{} : Bool}
  for ih: {M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q) == M.sum_delegated_znn(rest, bs, q) : Nat}
  {M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(M.bals_set(bs, addr, z), bk), M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q)) ==
   M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, bs, q)) : Nat}

def sum_deleg_bal_set_absent_step(bk, dp, rest, bs, addr, z, q, hne, ih):
  e_b = bal_get_set_ne(bs, addr, bk, z, nat_eq_false_sym(bk, addr, hne))
  Equal.trans(Nat,
    M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(M.bals_set(bs, addr, z), bk), M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q)),
    M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q)),
    M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), M.sum_delegated_znn(rest, bs, q)),
    cong(Nat, Nat, M.bal_get(M.bals_set(bs, addr, z), bk), M.bal_get(bs, bk),
      v => M.sum_add_if(Nat.is_eq(dp, q), v, M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q)), e_b),
    cong(Nat, Nat, M.sum_delegated_znn(rest, M.bals_set(bs, addr, z), q), M.sum_delegated_znn(rest, bs, q),
      r => M.sum_add_if(Nat.is_eq(dp, q), M.bal_get(bs, bk), r), ih))

law sum_deleg_bal_set_absent:
  for ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for habs: {M.delegs_has(ds, addr) == False{} : Bool}
  {M.sum_delegated_znn(ds, M.bals_set(bs, addr, z), q) == M.sum_delegated_znn(ds, bs, q) : Nat}

def sum_deleg_bal_set_absent(ds, bs, addr, z, q, habs):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+bk, +dp} <> +rest:
      or_false_k(Nat.is_eq(bk, addr), M.delegs_has(rest, addr),
        {M.sum_delegated_znn(M.DRec{bk, dp} <> rest, M.bals_set(bs, addr, z), q) ==
         M.sum_delegated_znn(M.DRec{bk, dp} <> rest, bs, q) : Nat}, habs)(hne => hr =>
          sum_deleg_bal_set_absent_step(bk, dp, rest, bs, addr, z, q, hne,
            sum_deleg_bal_set_absent(rest, bs, addr, z, q, hr)))

law sum_deleg_bal_credit:
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +addr: Nat
  for +amt: Nat
  for +q: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.sum_delegated_znn(ds, M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt)), q) ==
   M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), amt, M.sum_delegated_znn(ds, bs, q)) : Nat}

law sum_add_if_add:
  for c: Bool
  for +a: Nat
  for +b: Nat
  for +s: Nat
  {M.sum_add_if(c, Nat.add(a, b), s) == M.sum_add_if(c, b, M.sum_add_if(c, a, s)) : Nat}

def sum_add_if_add(c, a, b, s):
  match c:
    case False{}:
      {==}
    case True{}:
      Equal.trans(Nat,
        Nat.add(Nat.add(a, b), s),
        Nat.add(Nat.add(b, a), s),
        Nat.add(b, Nat.add(a, s)),
        cong(Nat, Nat, Nat.add(a, b), Nat.add(b, a), x => Nat.add(x, s), Arith.add_comm(a, b)),
        Arith.add_assoc(b, a, s))

def sum_deleg_bal_credit(ds, bs, addr, amt, q, hnd):
  +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
  +dsr = M.delegs_remove(ds, addr)
  +cond = M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q})
  dup_k(Bool, M.delegs_no_dups(ds), True{},
    {M.sum_delegated_znn(ds, bs1, q) == M.sum_add_if(cond, amt, M.sum_delegated_znn(ds, bs, q)) : Nat}, hnd)(hn1 => hn2 =>
      e1 = Equal.sym(Nat,
        M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
        M.sum_delegated_znn(ds, bs1, q),
        sum_deleg_remove(ds, bs1, addr, q, hn1))
      e2 = cong(Nat, Nat, M.bal_get(bs1, addr), Nat.add(M.bal_get(bs, addr), amt),
        v => M.sum_add_if(cond, v, M.sum_delegated_znn(dsr, bs1, q)),
        bal_get_set_eq(bs, addr, Nat.add(M.bal_get(bs, addr), amt)))
      e3 = cong(Nat, Nat, M.sum_delegated_znn(dsr, bs1, q), M.sum_delegated_znn(dsr, bs, q),
        r => M.sum_add_if(cond, Nat.add(M.bal_get(bs, addr), amt), r),
        sum_deleg_bal_set_absent(dsr, bs, addr, Nat.add(M.bal_get(bs, addr), amt), q, delegs_has_remove_eq(ds, addr)))
      e4 = sum_add_if_add(cond, M.bal_get(bs, addr), amt, M.sum_delegated_znn(dsr, bs, q))
      e5 = cong(Nat, Nat, M.sum_add_if(cond, M.bal_get(bs, addr), M.sum_delegated_znn(dsr, bs, q)), M.sum_delegated_znn(ds, bs, q),
        r => M.sum_add_if(cond, amt, r), sum_deleg_remove(ds, bs, addr, q, hn2))
      Equal.trans(Nat, M.sum_delegated_znn(ds, bs1, q),
        M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
        M.sum_add_if(cond, amt, M.sum_delegated_znn(ds, bs, q)),
        e1,
        Equal.trans(Nat,
          M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
          M.sum_add_if(cond, Nat.add(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs1, q)),
          M.sum_add_if(cond, amt, M.sum_delegated_znn(ds, bs, q)),
          e2,
          Equal.trans(Nat,
            M.sum_add_if(cond, Nat.add(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs1, q)),
            M.sum_add_if(cond, Nat.add(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs, q)),
            M.sum_add_if(cond, amt, M.sum_delegated_znn(ds, bs, q)),
            e3,
            Equal.trans(Nat,
              M.sum_add_if(cond, Nat.add(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs, q)),
              M.sum_add_if(cond, amt, M.sum_add_if(cond, M.bal_get(bs, addr), M.sum_delegated_znn(dsr, bs, q))),
              M.sum_add_if(cond, amt, M.sum_delegated_znn(ds, bs, q)),
              e4, e5)))))

law sum_add_if_sub:
  for c: Bool
  for +b: Nat
  for +amt: Nat
  for +s: Nat
  for hle: {Nat.is_le(amt, b) == True{} : Bool}
  {M.sum_add_if(c, Nat.sub(b, amt), s) ==
   M.pick_nat(c, Nat.sub(M.sum_add_if(c, b, s), amt), M.sum_add_if(c, b, s)) : Nat}

def sum_add_if_sub(c, b, amt, s, hle):
  match c:
    case False{}:
      {==}
    case True{}:
      # (b - amt) + s == ((amt + (b - amt)) + s) - amt == (b + s) - amt
      e_bs = Equal.trans(Nat, Nat.add(amt, Nat.add(Nat.sub(b, amt), s)), Nat.add(Nat.add(amt, Nat.sub(b, amt)), s), Nat.add(b, s),
        Equal.sym(Nat, Nat.add(Nat.add(amt, Nat.sub(b, amt)), s), Nat.add(amt, Nat.add(Nat.sub(b, amt), s)),
          Arith.add_assoc(amt, Nat.sub(b, amt), s)),
        cong(Nat, Nat, Nat.add(amt, Nat.sub(b, amt)), b, x => Nat.add(x, s), Arith.nat_le_add_sub(b, amt, hle)))
      Equal.trans(Nat,
        Nat.add(Nat.sub(b, amt), s),
        Nat.sub(Nat.add(amt, Nat.add(Nat.sub(b, amt), s)), amt),
        Nat.sub(Nat.add(b, s), amt),
        Equal.sym(Nat, Nat.sub(Nat.add(amt, Nat.add(Nat.sub(b, amt), s)), amt), Nat.add(Nat.sub(b, amt), s),
          Arith.add_sub_cancel_l(amt, Nat.add(Nat.sub(b, amt), s))),
        cong(Nat, Nat, Nat.add(amt, Nat.add(Nat.sub(b, amt), s)), Nat.add(b, s), x => Nat.sub(x, amt), e_bs))

law sum_deleg_bal_debit:
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +addr: Nat
  for +amt: Nat
  for +q: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hle: {Nat.is_le(amt, M.bal_get(bs, addr)) == True{} : Bool}
  {M.sum_delegated_znn(ds, M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt)), q) ==
   M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}),
     Nat.sub(M.sum_delegated_znn(ds, bs, q), amt),
     M.sum_delegated_znn(ds, bs, q)) : Nat}

def sum_deleg_bal_debit(ds, bs, addr, amt, q, hnd, hle):
  +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
  +dsr = M.delegs_remove(ds, addr)
  +cond = M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q})
  dup_k(Bool, M.delegs_no_dups(ds), True{},
    {M.sum_delegated_znn(ds, bs1, q) ==
     M.pick_nat(cond, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)) : Nat}, hnd)(hn1 => hn2 =>
      e1 = Equal.sym(Nat,
        M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
        M.sum_delegated_znn(ds, bs1, q),
        sum_deleg_remove(ds, bs1, addr, q, hn1))
      e2 = cong(Nat, Nat, M.bal_get(bs1, addr), Nat.sub(M.bal_get(bs, addr), amt),
        v => M.sum_add_if(cond, v, M.sum_delegated_znn(dsr, bs1, q)),
        bal_get_set_eq(bs, addr, Nat.sub(M.bal_get(bs, addr), amt)))
      e3 = cong(Nat, Nat, M.sum_delegated_znn(dsr, bs1, q), M.sum_delegated_znn(dsr, bs, q),
        r => M.sum_add_if(cond, Nat.sub(M.bal_get(bs, addr), amt), r),
        sum_deleg_bal_set_absent(dsr, bs, addr, Nat.sub(M.bal_get(bs, addr), amt), q, delegs_has_remove_eq(ds, addr)))
      e4 = sum_add_if_sub(cond, M.bal_get(bs, addr), amt, M.sum_delegated_znn(dsr, bs, q), hle)
      e5 = cong(Nat, Nat, M.sum_add_if(cond, M.bal_get(bs, addr), M.sum_delegated_znn(dsr, bs, q)), M.sum_delegated_znn(ds, bs, q),
        r => M.pick_nat(cond, Nat.sub(r, amt), r), sum_deleg_remove(ds, bs, addr, q, hn2))
      Equal.trans(Nat, M.sum_delegated_znn(ds, bs1, q),
        M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
        M.pick_nat(cond, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
        e1,
        Equal.trans(Nat,
          M.sum_add_if(cond, M.bal_get(bs1, addr), M.sum_delegated_znn(dsr, bs1, q)),
          M.sum_add_if(cond, Nat.sub(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs1, q)),
          M.pick_nat(cond, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
          e2,
          Equal.trans(Nat,
            M.sum_add_if(cond, Nat.sub(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs1, q)),
            M.sum_add_if(cond, Nat.sub(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs, q)),
            M.pick_nat(cond, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
            e3,
            Equal.trans(Nat,
              M.sum_add_if(cond, Nat.sub(M.bal_get(bs, addr), amt), M.sum_delegated_znn(dsr, bs, q)),
              M.pick_nat(cond, Nat.sub(M.sum_add_if(cond, M.bal_get(bs, addr), M.sum_delegated_znn(dsr, bs, q)), amt),
                M.sum_add_if(cond, M.bal_get(bs, addr), M.sum_delegated_znn(dsr, bs, q))),
              M.pick_nat(cond, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
              e4, e5)))))

# --- System Validity Invariant (CsValid & IdxEqFull & HistValid) ---

def IdxEqFull(cs: M.ChainState, idx: List<&2, M.WeightEntry>) -> Type:
  @+p: Nat -> {M.idx_get_weight(idx, p) == M.full_scan_weight(cs, p) : Nat}

def cs_valid_b(+cs: M.ChainState) -> Bool:
  Bool.and(M.pillars_no_dups(M.cs_pillars(cs)),
    Bool.and(M.delegs_no_dups(M.cs_delegs(cs)), M.bals_no_dups(M.cs_bals(cs))))

def pillars_match_b(entries: List<&2, M.PillarRec>, +cs: M.ChainState, +idx: List<&2, M.WeightEntry>) -> Bool:
  match entries:
    case Nil{}:
      True{}
    case M.PRec{+p, _, _} <> rest:
      Bool.and(Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)), pillars_match_b(rest, cs, idx))

def idx_entries_match_b(entries: List<&2, M.WeightEntry>, +cs: M.ChainState, +idx: List<&2, M.WeightEntry>) -> Bool:
  match entries:
    case Nil{}:
      True{}
    case M.WEnt{+p, _} <> rest:
      Bool.and(Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)), idx_entries_match_b(rest, cs, idx))

def idx_has_entry(entries: List<&2, M.WeightEntry>, +p: Nat) -> Bool:
  match entries:
    case Nil{}:
      False{}
    case M.WEnt{n, _} <> rest:
      Bool.or(Nat.is_eq(n, p), idx_has_entry(rest, p))

def idx_matches_b(+cs: M.ChainState, +idx: List<&2, M.WeightEntry>) -> Bool:
  Bool.and(pillars_match_b(M.cs_pillars(cs), cs, idx), idx_entries_match_b(idx, cs, idx))

def hist_valid_b(hist: List<&2, M.IdxSnap>) -> Bool:
  match hist:
    case Nil{}:
      True{}
    case M.ISnap{+pcs, +pidx} <> rest:
      Bool.and(cs_valid_b(pcs), Bool.and(idx_matches_b(pcs, pidx), hist_valid_b(rest)))

def sys_valid_b(s: M.IdxSys) -> Bool:
  match s:
    case M.Sys{+cs, +idx, hist}:
      Bool.and(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(hist)))

law nat_eq_of_equal:
  for +a: Nat
  for +b: Nat
  for e: {a == b : Nat}
  {Nat.is_eq(a, b) == True{} : Bool}

def nat_eq_of_equal(a, b, e):
  %e : {Nat.is_eq(a, _) == True{} : Bool}
  Arith.nat_eq_refl(a)

law pillar_active_absent_false:
  for ps: List<&2, M.PillarRec>
  for +q: Nat
  for habs: {M.pillars_has(ps, q) == False{} : Bool}
  {M.pillar_is_active(ps, q) == False{} : Bool}

def pillar_active_absent_false(ps, q, habs):
  match ps:
    case Nil{}:
      {==}
    case M.PRec{+n, _, act} <> +rest:
      or_false_k(Nat.is_eq(n, q), M.pillars_has(rest, q),
        {M.pick_bool(Nat.is_eq(n, q), act, M.pillar_is_active(rest, q)) == False{} : Bool}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(n, q), hne) : {M.pick_bool(_, act, M.pillar_is_active(rest, q)) == False{} : Bool}
          pillar_active_absent_false(rest, q, hr))

law idx_get_absent_zero:
  for entries: List<&2, M.WeightEntry>
  for +q: Nat
  for habs: {idx_has_entry(entries, q) == False{} : Bool}
  {M.idx_get_weight(entries, q) == 0n : Nat}

def idx_get_absent_zero(entries, q, habs):
  match entries:
    case Nil{}:
      {==}
    case M.WEnt{+n, w} <> +rest:
      or_false_k(Nat.is_eq(n, q), idx_has_entry(rest, q),
        {M.pick_nat(Nat.is_eq(n, q), w, M.idx_get_weight(rest, q)) == 0n : Nat}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(n, q), hne) : {M.pick_nat(_, w, M.idx_get_weight(rest, q)) == 0n : Nat}
          idx_get_absent_zero(rest, q, hr))

law pillars_match_lookup_step:
  for hit: Bool
  for +p: Nat
  for +rest: List<&2, M.PillarRec>
  for +cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for +q: Nat
  for hhit: {Nat.is_eq(p, q) == hit : Bool}
  for hp: {Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)) == True{} : Bool}
  for hmem: {Bool.or(hit, M.pillars_has(rest, q)) == True{} : Bool}
  for ih: ({M.pillars_has(rest, q) == True{} : Bool} -> {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat})
  {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}

def pillars_match_lookup_step(hit, p, rest, cs, idx, q, hhit, hp, hmem, ih):
  match hit:
    case True{}:
      pq = Arith.nat_eq_to_equal(p, q, hhit)
      %pq : {M.idx_get_weight(idx, _) == M.full_scan_weight(cs, _) : Nat}
      Arith.nat_eq_to_equal(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p), hp)
    case False{}:
      ih(hmem)

law pillars_match_lookup:
  for entries: List<&2, M.PillarRec>
  for +cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for +q: Nat
  for hm: {pillars_match_b(entries, cs, idx) == True{} : Bool}
  for hmem: {M.pillars_has(entries, q) == True{} : Bool}
  {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}

def pillars_match_lookup(entries, cs, idx, q, hm, hmem):
  match entries:
    case Nil{}:
      Arith.absurd({M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}, Arith.bool_false_ne_true(hmem))
    case M.PRec{+p, _, _} <> +rest:
      and_k(Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)), pillars_match_b(rest, cs, idx),
        {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}, hm)(hp => hmr =>
          pillars_match_lookup_step(Nat.is_eq(p, q), p, rest, cs, idx, q, {==}, hp, hmem,
            hr => pillars_match_lookup(rest, cs, idx, q, hmr, hr)))

law idx_entries_match_lookup_step:
  for hit: Bool
  for +p: Nat
  for +rest: List<&2, M.WeightEntry>
  for +cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for +q: Nat
  for hhit: {Nat.is_eq(p, q) == hit : Bool}
  for hp: {Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)) == True{} : Bool}
  for hmem: {Bool.or(hit, idx_has_entry(rest, q)) == True{} : Bool}
  for ih: ({idx_has_entry(rest, q) == True{} : Bool} -> {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat})
  {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}

def idx_entries_match_lookup_step(hit, p, rest, cs, idx, q, hhit, hp, hmem, ih):
  match hit:
    case True{}:
      pq = Arith.nat_eq_to_equal(p, q, hhit)
      %pq : {M.idx_get_weight(idx, _) == M.full_scan_weight(cs, _) : Nat}
      Arith.nat_eq_to_equal(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p), hp)
    case False{}:
      ih(hmem)

law idx_entries_match_lookup:
  for entries: List<&2, M.WeightEntry>
  for +cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for +q: Nat
  for hm: {idx_entries_match_b(entries, cs, idx) == True{} : Bool}
  for hmem: {idx_has_entry(entries, q) == True{} : Bool}
  {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}

def idx_entries_match_lookup(entries, cs, idx, q, hm, hmem):
  match entries:
    case Nil{}:
      Arith.absurd({M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}, Arith.bool_false_ne_true(hmem))
    case M.WEnt{+p, _} <> +rest:
      and_k(Nat.is_eq(M.idx_get_weight(idx, p), M.full_scan_weight(cs, p)), idx_entries_match_b(rest, cs, idx),
        {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}, hm)(hp => hmr =>
          idx_entries_match_lookup_step(Nat.is_eq(p, q), p, rest, cs, idx, q, {==}, hp, hmem,
            hr => idx_entries_match_lookup(rest, cs, idx, q, hmr, hr)))

law idx_matches_b_to_eq_step:
  for has_p: Bool
  for has_i: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +q: Nat
  for hhp: {M.pillars_has(ps, q) == has_p : Bool}
  for hhi: {idx_has_entry(idx, q) == has_i : Bool}
  for hb: {idx_matches_b(M.CState{ps, ds, bs}, idx) == True{} : Bool}
  {M.idx_get_weight(idx, q) == M.full_scan_weight(M.CState{ps, ds, bs}, q) : Nat}

def idx_matches_b_to_eq_step(has_p, has_i, ps, ds, bs, idx, q, hhp, hhi, hb):
  match has_p has_i:
    case True{} _:
      +cs = {M.CState{ps, ds, bs} : M.ChainState}
      hpm = Arith.bool_and_elim_l(pillars_match_b(ps, cs, idx), idx_entries_match_b(idx, cs, idx), hb)
      pillars_match_lookup(ps, cs, idx, q, hpm, hhp)
    case False{} True{}:
      +cs = {M.CState{ps, ds, bs} : M.ChainState}
      him = Arith.bool_and_elim_r(pillars_match_b(ps, cs, idx), idx_entries_match_b(idx, cs, idx), hb)
      idx_entries_match_lookup(idx, cs, idx, q, him, hhi)
    case False{} False{}:
      e_idx0 = idx_get_absent_zero(idx, q, hhi)
      e_actf = pillar_active_absent_false(ps, q, hhp)
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        0n,
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        e_idx0,
        cong(Bool, Nat, False{}, M.pillar_is_active(ps, q), a => M.full_scan_weight_active(a, ds, bs, q),
          sym_f(M.pillar_is_active(ps, q), e_actf)))

law idx_matches_b_to_eq:
  for cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for hb: {idx_matches_b(cs, idx) == True{} : Bool}
  for +q: Nat
  {M.idx_get_weight(idx, q) == M.full_scan_weight(cs, q) : Nat}

def idx_matches_b_to_eq(cs, idx, hb, q):
  match cs:
    case M.CState{+ps, +ds, +bs}:
      idx_matches_b_to_eq_step(M.pillars_has(ps, q), idx_has_entry(idx, q), ps, ds, bs, idx, q, {==}, {==}, hb)

# Step lemma: OpRegister preserves IdxEqFull
law register_eq_step:
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +p: Nat
  for +stake: Nat
  for +q: Nat
  for heqb: {Nat.is_eq(p, q) == eqb : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_set(idx, p, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p))), q) ==
   M.full_scan_weight(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}, q) : Nat}

def register_eq_step(eqb, ps, ds, bs, idx, p, stake, q, heqb, heq):
  match eqb:
    case True{}:
      pq = Arith.nat_eq_to_equal(p, q, heqb)
      %pq : {
        M.idx_get_weight(M.idx_set(idx, p, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p))), _) ==
        M.full_scan_weight(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}, _) : Nat}
      Equal.trans(Nat,
        M.idx_get_weight(M.idx_set(idx, p, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p))), p),
        M.sum_delegated_znn(ds, bs, p),
        M.full_scan_weight_active(M.pillar_is_active(M.pillars_set(ps, p, stake, True{}), p), ds, bs, p),
        idx_get_set_eq(idx, p, M.sum_delegated_znn(ds, bs, p)),
        cong(Bool, Nat, True{}, M.pillar_is_active(M.pillars_set(ps, p, stake, True{}), p),
          a => M.full_scan_weight_active(a, ds, bs, p),
          Equal.sym(Bool, M.pillar_is_active(M.pillars_set(ps, p, stake, True{}), p), True{},
            pillar_is_active_set_eq(ps, p, stake, True{}))))
    case False{}:
      dup_k(Bool, Nat.is_eq(p, q), False{},
        {M.idx_get_weight(M.idx_set(idx, p, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p))), q) ==
         M.full_scan_weight(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}, q) : Nat}, heqb)(h1 => h2 =>
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, p, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p))), q),
            M.idx_get_weight(idx, q),
            M.full_scan_weight(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}, q),
            idx_get_set_ne(idx, p, q, Nat.add(M.idx_register_own_stake(stake), M.sum_delegated_znn(ds, bs, p)), h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx, q),
              M.full_scan_weight(M.CState{ps, ds, bs}, q),
              M.full_scan_weight(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}, q),
              heq(q),
              cong(Bool, Nat, M.pillar_is_active(ps, q), M.pillar_is_active(M.pillars_set(ps, p, stake, True{}), q),
                a => M.full_scan_weight_active(a, ds, bs, q),
                Equal.sym(Bool, M.pillar_is_active(M.pillars_set(ps, p, stake, True{}), q), M.pillar_is_active(ps, q),
                  pillar_is_active_set_ne(ps, p, q, stake, True{}, h2))))))

# Step lemma: OpRevoke preserves IdxEqFull
law revoke_eq_step:
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +p: Nat
  for +q: Nat
  for heqb: {Nat.is_eq(p, q) == eqb : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_revoke_step(M.idx_revoke_remove_enabled(), idx, p), q) ==
   M.full_scan_weight(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}, q) : Nat}

def revoke_eq_step(eqb, ps, ds, bs, idx, p, q, heqb, heq):
  match eqb:
    case True{}:
      pq = Arith.nat_eq_to_equal(p, q, heqb)
      %pq : {
        M.idx_get_weight(M.idx_revoke_step(M.idx_revoke_remove_enabled(), idx, p), _) ==
        M.full_scan_weight(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}, _) : Nat}
      Equal.trans(Nat,
        M.idx_get_weight(M.idx_remove(idx, p), p),
        0n,
        M.full_scan_weight_active(M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), p), ds, bs, p),
        idx_get_remove_eq(idx, p),
        cong(Bool, Nat, False{}, M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), p),
          a => M.full_scan_weight_active(a, ds, bs, p),
          Equal.sym(Bool, M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), p), False{},
            pillar_is_active_set_eq(ps, p, 0n, False{}))))
    case False{}:
      dup_k(Bool, Nat.is_eq(p, q), False{},
        {M.idx_get_weight(M.idx_revoke_step(M.idx_revoke_remove_enabled(), idx, p), q) ==
         M.full_scan_weight(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}, q) : Nat}, heqb)(h1 => h2 =>
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_remove(idx, p), q),
            M.idx_get_weight(idx, q),
            M.full_scan_weight(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}, q),
            idx_get_remove_ne(idx, p, q, h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx, q),
              M.full_scan_weight(M.CState{ps, ds, bs}, q),
              M.full_scan_weight(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}, q),
              heq(q),
              cong(Bool, Nat, M.pillar_is_active(ps, q), M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), q),
                a => M.full_scan_weight_active(a, ds, bs, q),
                Equal.sym(Bool, M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), q), M.pillar_is_active(ps, q),
                  pillar_is_active_set_ne(ps, p, q, 0n, False{}, h2))))))

law full_scan_active_cong_sum:
  for act: Bool
  for ds1: List<&2, M.DelegRec>
  for ds2: List<&2, M.DelegRec>
  for bs: List<&2, M.BalRec>
  for q: Nat
  for e: {M.sum_delegated_znn(ds1, bs, q) == M.sum_delegated_znn(ds2, bs, q) : Nat}
  {M.full_scan_weight_active(act, ds1, bs, q) == M.full_scan_weight_active(act, ds2, bs, q) : Nat}

def full_scan_active_cong_sum(act, ds1, ds2, bs, q, e):
  match act:
    case True{}:
      e
    case False{}:
      {==}

# Step lemma: idx_on_old_deleg matches removing bk from delegs!
law idx_sub_active_eq_step:
  for act: Bool
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +bk: Nat
  for +old_p: Nat
  for +q: Nat
  for hact: {M.pillar_is_active(ps, old_p) == act : Bool}
  for heqb: {Nat.is_eq(old_p, q) == eqb : Bool}
  for hd: {M.deleg_get(ds, bk) == Some{old_p} : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_sub_if_active(act, idx, old_p, M.bal_get(bs, bk)), q) ==
   M.full_scan_weight(M.CState{ps, M.delegs_remove(ds, bk), bs}, q) : Nat}

def idx_sub_active_eq_step(act, eqb, ps, ds, bs, idx, bk, old_p, q, hact, heqb, hd, hnd, heq):
  match act eqb:
    case True{} True{}:
      +b = M.bal_get(bs, bk)
      oq = Arith.nat_eq_to_equal(old_p, q, heqb)
      %oq : {
        M.idx_get_weight(M.idx_set(idx, old_p, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b)), _) ==
        M.full_scan_weight_active(M.pillar_is_active(ps, _), M.delegs_remove(ds, bk), bs, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, old_p), True{},
        {M.idx_get_weight(M.idx_set(idx, old_p, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b)), old_p) ==
         M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p) : Nat}, hact)(ha1 => ha2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{old_p}), M.maybe_nat_eq(Some{old_p}, Some{old_p}), True{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), Some{old_p}, m => M.maybe_nat_eq(m, Some{old_p}), hd),
            Arith.nat_eq_refl(old_p))
          e_sum = Equal.trans(Nat,
            Nat.add(b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)),
            M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{old_p}), b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)),
            M.sum_delegated_znn(ds, bs, old_p),
            cong(Bool, Nat, True{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{old_p}),
              c => M.sum_add_if(c, b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)),
              Equal.sym(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{old_p}), True{}, e_cond)),
            sum_deleg_remove(ds, bs, bk, old_p, hnd))
          e_w = Equal.trans(Nat,
            M.idx_get_weight(idx, old_p),
            M.full_scan_weight_active(M.pillar_is_active(ps, old_p), ds, bs, old_p),
            M.sum_delegated_znn(ds, bs, old_p),
            heq(old_p),
            cong(Bool, Nat, M.pillar_is_active(ps, old_p), True{}, a => M.full_scan_weight_active(a, ds, bs, old_p), ha1))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, old_p, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b)), old_p),
            Nat.sub(M.sum_delegated_znn(ds, bs, old_p), b),
            M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p),
            Equal.trans(Nat,
              M.idx_get_weight(M.idx_set(idx, old_p, Nat.sub(M.idx_get_weight(idx, old_p), b)), old_p),
              Nat.sub(M.idx_get_weight(idx, old_p), b),
              Nat.sub(M.sum_delegated_znn(ds, bs, old_p), b),
              idx_get_set_eq(idx, old_p, Nat.sub(M.idx_get_weight(idx, old_p), b)),
              cong(Nat, Nat, M.idx_get_weight(idx, old_p), M.sum_delegated_znn(ds, bs, old_p), x => Nat.sub(x, b), e_w)),
            Equal.trans(Nat,
              Nat.sub(M.sum_delegated_znn(ds, bs, old_p), b),
              M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p),
              M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p),
              Equal.trans(Nat,
                Nat.sub(M.sum_delegated_znn(ds, bs, old_p), b),
                Nat.sub(Nat.add(b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)), b),
                M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p),
                cong(Nat, Nat, M.sum_delegated_znn(ds, bs, old_p), Nat.add(b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)),
                  x => Nat.sub(x, b), Equal.sym(Nat, Nat.add(b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p)), M.sum_delegated_znn(ds, bs, old_p), e_sum)),
                Arith.add_sub_cancel_l(b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, old_p))),
              cong(Bool, Nat, True{}, M.pillar_is_active(ps, old_p),
                a => M.full_scan_weight_active(a, M.delegs_remove(ds, bk), bs, old_p),
                Equal.sym(Bool, M.pillar_is_active(ps, old_p), True{}, ha2)))))
    case True{} False{}:
      +b = M.bal_get(bs, bk)
      dup_k(Bool, Nat.is_eq(old_p, q), False{},
        {M.idx_get_weight(M.idx_set(idx, old_p, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b)), q) ==
         M.full_scan_weight(M.CState{ps, M.delegs_remove(ds, bk), bs}, q) : Nat}, heqb)(h1 => h2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), M.maybe_nat_eq(Some{old_p}, Some{q}), False{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), Some{old_p}, m => M.maybe_nat_eq(m, Some{q}), hd), h2)
          e_sum = Equal.trans(Nat,
            M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q),
            M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
            M.sum_delegated_znn(ds, bs, q),
            cong(Bool, Nat, False{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}),
              c => M.sum_add_if(c, b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
              Equal.sym(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), False{}, e_cond)),
            sum_deleg_remove(ds, bs, bk, q, hnd))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, old_p, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b)), q),
            M.idx_get_weight(idx, q),
            M.full_scan_weight(M.CState{ps, M.delegs_remove(ds, bk), bs}, q),
            idx_get_set_ne(idx, old_p, q, M.idx_redelegate_sub_old(M.idx_get_weight(idx, old_p), b), h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), M.delegs_remove(ds, bk), bs, q),
              heq(q),
              full_scan_active_cong_sum(M.pillar_is_active(ps, q), ds, M.delegs_remove(ds, bk), bs, q,
                Equal.sym(Nat, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q), M.sum_delegated_znn(ds, bs, q), e_sum)))))
    case False{} True{}:
      oq = Arith.nat_eq_to_equal(old_p, q, heqb)
      %oq : {
        M.idx_get_weight(idx, _) == M.full_scan_weight_active(M.pillar_is_active(ps, _), M.delegs_remove(ds, bk), bs, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, old_p), False{},
        {M.idx_get_weight(idx, old_p) == M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p) : Nat}, hact)(ha1 => ha2 =>
          Equal.trans(Nat,
            M.idx_get_weight(idx, old_p),
            M.full_scan_weight_active(M.pillar_is_active(ps, old_p), ds, bs, old_p),
            M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p),
            heq(old_p),
            Equal.trans(Nat,
              M.full_scan_weight_active(M.pillar_is_active(ps, old_p), ds, bs, old_p),
              0n,
              M.full_scan_weight_active(M.pillar_is_active(ps, old_p), M.delegs_remove(ds, bk), bs, old_p),
              cong(Bool, Nat, M.pillar_is_active(ps, old_p), False{}, a => M.full_scan_weight_active(a, ds, bs, old_p), ha1),
              cong(Bool, Nat, False{}, M.pillar_is_active(ps, old_p), a => M.full_scan_weight_active(a, M.delegs_remove(ds, bk), bs, old_p),
                Equal.sym(Bool, M.pillar_is_active(ps, old_p), False{}, ha2)))))
    case False{} False{}:
      +b = M.bal_get(bs, bk)
      e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), M.maybe_nat_eq(Some{old_p}, Some{q}), False{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), Some{old_p}, m => M.maybe_nat_eq(m, Some{q}), hd), heqb)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        cong(Bool, Nat, False{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}),
          c => M.sum_add_if(c, b, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
          Equal.sym(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), False{}, e_cond)),
        sum_deleg_remove(ds, bs, bk, q, hnd))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), M.delegs_remove(ds, bk), bs, q),
        heq(q),
        full_scan_active_cong_sum(M.pillar_is_active(ps, q), ds, M.delegs_remove(ds, bk), bs, q,
          Equal.sym(Nat, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q), M.sum_delegated_znn(ds, bs, q), e_sum)))

law idx_on_old_deleg_eq:
  for old_opt: Maybe<&2, Nat>
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +bk: Nat
  for +q: Nat
  for hd: {M.deleg_get(ds, bk) == old_opt : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_on_old_deleg(old_opt, ps, idx, M.bal_get(bs, bk)), q) ==
   M.full_scan_weight(M.CState{ps, M.delegs_remove(ds, bk), bs}, q) : Nat}

def idx_on_old_deleg_eq(old_opt, ps, ds, bs, idx, bk, q, hd, hnd, heq):
  match old_opt:
    case None{}:
      e_cond = cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), None{}, m => M.maybe_nat_eq(m, Some{q}), hd)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), M.bal_get(bs, bk), M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        cong(Bool, Nat, False{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}),
          c => M.sum_add_if(c, M.bal_get(bs, bk), M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q)),
          Equal.sym(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{q}), False{}, e_cond)),
        sum_deleg_remove(ds, bs, bk, q, hnd))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), M.delegs_remove(ds, bk), bs, q),
        heq(q),
        full_scan_active_cong_sum(M.pillar_is_active(ps, q), ds, M.delegs_remove(ds, bk), bs, q,
          Equal.sym(Nat, M.sum_delegated_znn(M.delegs_remove(ds, bk), bs, q), M.sum_delegated_znn(ds, bs, q), e_sum)))
    case Some{+old_p}:
      idx_sub_active_eq_step(M.pillar_is_active(ps, old_p), Nat.is_eq(old_p, q),
        ps, ds, bs, idx, bk, old_p, q, {==}, {==}, hd, hnd, heq)

# Step lemma: adding DRec{bk, np} onto ds_rem matches idx_add_if_active
law idx_add_deleg_step:
  for act: Bool
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +dsr: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx1: List<&2, M.WeightEntry>
  for +bk: Nat
  for +np: Nat
  for +q: Nat
  for hact: {M.pillar_is_active(ps, np) == act : Bool}
  for heqb: {Nat.is_eq(np, q) == eqb : Bool}
  for heq1: IdxEqFull(M.CState{ps, dsr, bs}, idx1)
  {M.idx_get_weight(M.idx_add_if_active(act, idx1, np, M.bal_get(bs, bk)), q) ==
   M.full_scan_weight(M.CState{ps, M.DRec{bk, np} <> dsr, bs}, q) : Nat}

def idx_add_deleg_step(act, eqb, ps, dsr, bs, idx1, bk, np, q, hact, heqb, heq1):
  match act eqb:
    case True{} True{}:
      +b = M.bal_get(bs, bk)
      nq = Arith.nat_eq_to_equal(np, q, heqb)
      %nq : {
        M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), _) ==
        M.full_scan_weight_active(M.pillar_is_active(ps, _), M.DRec{bk, np} <> dsr, bs, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, np), True{},
        {M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), np) ==
         M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np) : Nat}, hact)(ha1 => ha2 =>
          e_w1 = Equal.trans(Nat,
            M.idx_get_weight(idx1, np),
            M.full_scan_weight_active(M.pillar_is_active(ps, np), dsr, bs, np),
            M.sum_delegated_znn(dsr, bs, np),
            heq1(np),
            cong(Bool, Nat, M.pillar_is_active(ps, np), True{}, a => M.full_scan_weight_active(a, dsr, bs, np), ha1))
          e_sum = Equal.trans(Nat,
            Nat.add(M.sum_delegated_znn(dsr, bs, np), b),
            Nat.add(b, M.sum_delegated_znn(dsr, bs, np)),
            M.sum_add_if(Nat.is_eq(np, np), b, M.sum_delegated_znn(dsr, bs, np)),
            Arith.add_comm(M.sum_delegated_znn(dsr, bs, np), b),
            cong(Bool, Nat, True{}, Nat.is_eq(np, np), c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, np)),
              sym_t(Nat.is_eq(np, np), Arith.nat_eq_refl(np))))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), np),
            Nat.add(M.sum_delegated_znn(dsr, bs, np), b),
            M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np),
            Equal.trans(Nat,
              M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), np),
              Nat.add(M.idx_get_weight(idx1, np), b),
              Nat.add(M.sum_delegated_znn(dsr, bs, np), b),
              idx_get_set_eq(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)),
              cong(Nat, Nat, M.idx_get_weight(idx1, np), M.sum_delegated_znn(dsr, bs, np), x => Nat.add(x, b), e_w1)),
            Equal.trans(Nat,
              Nat.add(M.sum_delegated_znn(dsr, bs, np), b),
              M.sum_add_if(Nat.is_eq(np, np), b, M.sum_delegated_znn(dsr, bs, np)),
              M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np),
              e_sum,
              cong(Bool, Nat, True{}, M.pillar_is_active(ps, np),
                a => M.full_scan_weight_active(a, M.DRec{bk, np} <> dsr, bs, np),
                Equal.sym(Bool, M.pillar_is_active(ps, np), True{}, ha2)))))
    case True{} False{}:
      +b = M.bal_get(bs, bk)
      dup_k(Bool, Nat.is_eq(np, q), False{},
        {M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), q) ==
         M.full_scan_weight(M.CState{ps, M.DRec{bk, np} <> dsr, bs}, q) : Nat}, heqb)(h1 => h2 =>
          e_sum = cong(Bool, Nat, False{}, Nat.is_eq(np, q),
            c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, q)),
            sym_f(Nat.is_eq(np, q), h2))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx1, np, Nat.add(M.idx_get_weight(idx1, np), b)), q),
            M.idx_get_weight(idx1, q),
            M.full_scan_weight(M.CState{ps, M.DRec{bk, np} <> dsr, bs}, q),
            idx_get_set_ne(idx1, np, q, Nat.add(M.idx_get_weight(idx1, np), b), h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx1, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), dsr, bs, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), M.DRec{bk, np} <> dsr, bs, q),
              heq1(q),
              full_scan_active_cong_sum(M.pillar_is_active(ps, q), dsr, M.DRec{bk, np} <> dsr, bs, q, e_sum))))
    case False{} True{}:
      nq = Arith.nat_eq_to_equal(np, q, heqb)
      %nq : {
        M.idx_get_weight(idx1, _) == M.full_scan_weight_active(M.pillar_is_active(ps, _), M.DRec{bk, np} <> dsr, bs, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, np), False{},
        {M.idx_get_weight(idx1, np) == M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np) : Nat}, hact)(ha1 => ha2 =>
          Equal.trans(Nat,
            M.idx_get_weight(idx1, np),
            M.full_scan_weight_active(M.pillar_is_active(ps, np), dsr, bs, np),
            M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np),
            heq1(np),
            Equal.trans(Nat,
              M.full_scan_weight_active(M.pillar_is_active(ps, np), dsr, bs, np),
              0n,
              M.full_scan_weight_active(M.pillar_is_active(ps, np), M.DRec{bk, np} <> dsr, bs, np),
              cong(Bool, Nat, M.pillar_is_active(ps, np), False{}, a => M.full_scan_weight_active(a, dsr, bs, np), ha1),
              cong(Bool, Nat, False{}, M.pillar_is_active(ps, np), a => M.full_scan_weight_active(a, M.DRec{bk, np} <> dsr, bs, np),
                Equal.sym(Bool, M.pillar_is_active(ps, np), False{}, ha2)))))
    case False{} False{}:
      +b = M.bal_get(bs, bk)
      e_sum = cong(Bool, Nat, False{}, Nat.is_eq(np, q),
        c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, q)),
        sym_f(Nat.is_eq(np, q), heqb))
      Equal.trans(Nat,
        M.idx_get_weight(idx1, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), dsr, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), M.DRec{bk, np} <> dsr, bs, q),
        heq1(q),
        full_scan_active_cong_sum(M.pillar_is_active(ps, q), dsr, M.DRec{bk, np} <> dsr, bs, q, e_sum))

# Step lemma: apply_credit_znn preserves SysValid
law full_scan_active_cong_bs:
  for act: Bool
  for ds: List<&2, M.DelegRec>
  for bs1: List<&2, M.BalRec>
  for bs2: List<&2, M.BalRec>
  for q: Nat
  for e: {M.sum_delegated_znn(ds, bs1, q) == M.sum_delegated_znn(ds, bs2, q) : Nat}
  {M.full_scan_weight_active(act, ds, bs1, q) == M.full_scan_weight_active(act, ds, bs2, q) : Nat}

def full_scan_active_cong_bs(act, ds, bs1, bs2, q, e):
  match act:
    case True{}:
      e
    case False{}:
      {==}

law credit_idx_step:
  for act: Bool
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +addr: Nat
  for +amt: Nat
  for +dp: Nat
  for +q: Nat
  for hact: {M.pillar_is_active(ps, dp) == act : Bool}
  for heqb: {Nat.is_eq(dp, q) == eqb : Bool}
  for hd: {M.deleg_get(ds, addr) == Some{dp} : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_credit_if_active(act, idx, dp, amt), q) ==
   M.full_scan_weight(M.CState{ps, ds, M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))}, q) : Nat}

def credit_idx_step(act, eqb, ps, ds, bs, idx, addr, amt, dp, q, hact, heqb, hd, hnd, heq):
  match act eqb:
    case True{} True{}:
      +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
      dq = Arith.nat_eq_to_equal(dp, q, heqb)
      %dq : {
        M.idx_get_weight(M.idx_set(idx, dp, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt)), _) ==
        M.full_scan_weight_active(M.pillar_is_active(ps, _), ds, bs1, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, dp), True{},
        {M.idx_get_weight(M.idx_set(idx, dp, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt)), dp) ==
         M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp) : Nat}, hact)(ha1 => ha2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), M.maybe_nat_eq(Some{dp}, Some{dp}), True{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{dp}), hd),
            Arith.nat_eq_refl(dp))
          e_sum = Equal.trans(Nat,
            M.sum_delegated_znn(ds, bs1, dp),
            M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), amt, M.sum_delegated_znn(ds, bs, dp)),
            Nat.add(amt, M.sum_delegated_znn(ds, bs, dp)),
            sum_deleg_bal_credit(ds, bs, addr, amt, dp, hnd),
            cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), True{},
              c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs, dp)), e_cond))
          e_w = Equal.trans(Nat,
            M.idx_get_weight(idx, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
            M.sum_delegated_znn(ds, bs, dp),
            heq(dp),
            cong(Bool, Nat, M.pillar_is_active(ps, dp), True{}, a => M.full_scan_weight_active(a, ds, bs, dp), ha1))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, dp, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt)), dp),
            Nat.add(M.sum_delegated_znn(ds, bs, dp), amt),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
            Equal.trans(Nat,
              M.idx_get_weight(M.idx_set(idx, dp, Nat.add(M.idx_get_weight(idx, dp), amt)), dp),
              Nat.add(M.idx_get_weight(idx, dp), amt),
              Nat.add(M.sum_delegated_znn(ds, bs, dp), amt),
              idx_get_set_eq(idx, dp, Nat.add(M.idx_get_weight(idx, dp), amt)),
              cong(Nat, Nat, M.idx_get_weight(idx, dp), M.sum_delegated_znn(ds, bs, dp), x => Nat.add(x, amt), e_w)),
            Equal.trans(Nat,
              Nat.add(M.sum_delegated_znn(ds, bs, dp), amt),
              M.sum_delegated_znn(ds, bs1, dp),
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
              Equal.trans(Nat,
                Nat.add(M.sum_delegated_znn(ds, bs, dp), amt),
                Nat.add(amt, M.sum_delegated_znn(ds, bs, dp)),
                M.sum_delegated_znn(ds, bs1, dp),
                Arith.add_comm(M.sum_delegated_znn(ds, bs, dp), amt),
                Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, dp), Nat.add(amt, M.sum_delegated_znn(ds, bs, dp)), e_sum)),
              cong(Bool, Nat, True{}, M.pillar_is_active(ps, dp),
                a => M.full_scan_weight_active(a, ds, bs1, dp),
                Equal.sym(Bool, M.pillar_is_active(ps, dp), True{}, ha2)))))
    case True{} False{}:
      +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
      dup_k(Bool, Nat.is_eq(dp, q), False{},
        {M.idx_get_weight(M.idx_set(idx, dp, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt)), q) ==
         M.full_scan_weight(M.CState{ps, ds, bs1}, q) : Nat}, heqb)(h1 => h2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), M.maybe_nat_eq(Some{dp}, Some{q}), False{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{q}), hd), h2)
          e_sum = Equal.trans(Nat,
            M.sum_delegated_znn(ds, bs1, q),
            M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), amt, M.sum_delegated_znn(ds, bs, q)),
            M.sum_delegated_znn(ds, bs, q),
            sum_deleg_bal_credit(ds, bs, addr, amt, q, hnd),
            cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
              c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs, q)), e_cond))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, dp, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt)), q),
            M.idx_get_weight(idx, q),
            M.full_scan_weight(M.CState{ps, ds, bs1}, q),
            idx_get_set_ne(idx, dp, q, M.idx_transfer_credit_to(M.idx_get_weight(idx, dp), amt), h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
              heq(q),
              full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
                Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))))
    case False{} True{}:
      +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
      dq = Arith.nat_eq_to_equal(dp, q, heqb)
      %dq : {
        M.idx_get_weight(idx, _) == M.full_scan_weight_active(M.pillar_is_active(ps, _), ds, bs1, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, dp), False{},
        {M.idx_get_weight(idx, dp) == M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp) : Nat}, hact)(ha1 => ha2 =>
          Equal.trans(Nat,
            M.idx_get_weight(idx, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
            heq(dp),
            Equal.trans(Nat,
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
              0n,
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
              cong(Bool, Nat, M.pillar_is_active(ps, dp), False{}, a => M.full_scan_weight_active(a, ds, bs, dp), ha1),
              cong(Bool, Nat, False{}, M.pillar_is_active(ps, dp), a => M.full_scan_weight_active(a, ds, bs1, dp),
                Equal.sym(Bool, M.pillar_is_active(ps, dp), False{}, ha2)))))
    case False{} False{}:
      +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
      e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), M.maybe_nat_eq(Some{dp}, Some{q}), False{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{q}), hd), heqb)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, q),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), amt, M.sum_delegated_znn(ds, bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        sum_deleg_bal_credit(ds, bs, addr, amt, q, hnd),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
          c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs, q)), e_cond))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
        heq(q),
        full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
          Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))

law credit_idx_eq:
  for d_opt: Maybe<&2, Nat>
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +addr: Nat
  for +amt: Nat
  for +q: Nat
  for hd: {M.deleg_get(ds, addr) == d_opt : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_on_credit_deleg(d_opt, ps, idx, amt), q) ==
   M.full_scan_weight(M.CState{ps, ds, M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))}, q) : Nat}

def credit_idx_eq(d_opt, ps, ds, bs, idx, addr, amt, q, hd, hnd, heq):
  match d_opt:
    case None{}:
      +bs1 = M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))
      e_cond = cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), None{}, m => M.maybe_nat_eq(m, Some{q}), hd)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, q),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), amt, M.sum_delegated_znn(ds, bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        sum_deleg_bal_credit(ds, bs, addr, amt, q, hnd),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
          c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs, q)), e_cond))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
        heq(q),
        full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
          Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))
    case Some{+dp}:
      credit_idx_step(M.pillar_is_active(ps, dp), Nat.is_eq(dp, q),
        ps, ds, bs, idx, addr, amt, dp, q, {==}, {==}, hd, hnd, heq)

# Step lemma: apply_debit_znn preserves IdxEqFull when amt <= bal(addr)
law debit_idx_step:
  for act: Bool
  for eqb: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +addr: Nat
  for +amt: Nat
  for +dp: Nat
  for +q: Nat
  for hact: {M.pillar_is_active(ps, dp) == act : Bool}
  for heqb: {Nat.is_eq(dp, q) == eqb : Bool}
  for hd: {M.deleg_get(ds, addr) == Some{dp} : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hle: {Nat.is_le(amt, M.bal_get(bs, addr)) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_debit_if_active(act, idx, dp, amt), q) ==
   M.full_scan_weight(M.CState{ps, ds, M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))}, q) : Nat}

def debit_idx_step(act, eqb, ps, ds, bs, idx, addr, amt, dp, q, hact, heqb, hd, hnd, hle, heq):
  match act eqb:
    case True{} True{}:
      +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
      dq = Arith.nat_eq_to_equal(dp, q, heqb)
      %dq : {
        M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), _) ==
        M.full_scan_weight_active(M.pillar_is_active(ps, _), ds, bs1, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, dp), True{},
        {M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), dp) ==
         M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp) : Nat}, hact)(ha1 => ha2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), M.maybe_nat_eq(Some{dp}, Some{dp}), True{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{dp}), hd),
            Arith.nat_eq_refl(dp))
          e_sum = Equal.trans(Nat,
            M.sum_delegated_znn(ds, bs1, dp),
            M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt), M.sum_delegated_znn(ds, bs, dp)),
            Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt),
            sum_deleg_bal_debit(ds, bs, addr, amt, dp, hnd, hle),
            cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{dp}), True{},
              c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt), M.sum_delegated_znn(ds, bs, dp)), e_cond))
          e_w = Equal.trans(Nat,
            M.idx_get_weight(idx, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
            M.sum_delegated_znn(ds, bs, dp),
            heq(dp),
            cong(Bool, Nat, M.pillar_is_active(ps, dp), True{}, a => M.full_scan_weight_active(a, ds, bs, dp), ha1))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), dp),
            Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
            Equal.trans(Nat,
              M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), dp),
              Nat.sub(M.idx_get_weight(idx, dp), amt),
              Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt),
              idx_get_set_eq(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)),
              cong(Nat, Nat, M.idx_get_weight(idx, dp), M.sum_delegated_znn(ds, bs, dp), x => Nat.sub(x, amt), e_w)),
            Equal.trans(Nat,
              Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt),
              M.sum_delegated_znn(ds, bs1, dp),
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
              Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, dp), Nat.sub(M.sum_delegated_znn(ds, bs, dp), amt), e_sum),
              cong(Bool, Nat, True{}, M.pillar_is_active(ps, dp),
                a => M.full_scan_weight_active(a, ds, bs1, dp),
                Equal.sym(Bool, M.pillar_is_active(ps, dp), True{}, ha2)))))
    case True{} False{}:
      +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
      dup_k(Bool, Nat.is_eq(dp, q), False{},
        {M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), q) ==
         M.full_scan_weight(M.CState{ps, ds, bs1}, q) : Nat}, heqb)(h1 => h2 =>
          e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), M.maybe_nat_eq(Some{dp}, Some{q}), False{},
            cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{q}), hd), h2)
          e_sum = Equal.trans(Nat,
            M.sum_delegated_znn(ds, bs1, q),
            M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
            M.sum_delegated_znn(ds, bs, q),
            sum_deleg_bal_debit(ds, bs, addr, amt, q, hnd, hle),
            cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
              c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)), e_cond))
          Equal.trans(Nat,
            M.idx_get_weight(M.idx_set(idx, dp, Nat.sub(M.idx_get_weight(idx, dp), amt)), q),
            M.idx_get_weight(idx, q),
            M.full_scan_weight(M.CState{ps, ds, bs1}, q),
            idx_get_set_ne(idx, dp, q, Nat.sub(M.idx_get_weight(idx, dp), amt), h1),
            Equal.trans(Nat,
              M.idx_get_weight(idx, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
              M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
              heq(q),
              full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
                Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))))
    case False{} True{}:
      +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
      dq = Arith.nat_eq_to_equal(dp, q, heqb)
      %dq : {
        M.idx_get_weight(idx, _) == M.full_scan_weight_active(M.pillar_is_active(ps, _), ds, bs1, _) : Nat}
      dup_k(Bool, M.pillar_is_active(ps, dp), False{},
        {M.idx_get_weight(idx, dp) == M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp) : Nat}, hact)(ha1 => ha2 =>
          Equal.trans(Nat,
            M.idx_get_weight(idx, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
            M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
            heq(dp),
            Equal.trans(Nat,
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs, dp),
              0n,
              M.full_scan_weight_active(M.pillar_is_active(ps, dp), ds, bs1, dp),
              cong(Bool, Nat, M.pillar_is_active(ps, dp), False{}, a => M.full_scan_weight_active(a, ds, bs, dp), ha1),
              cong(Bool, Nat, False{}, M.pillar_is_active(ps, dp), a => M.full_scan_weight_active(a, ds, bs1, dp),
                Equal.sym(Bool, M.pillar_is_active(ps, dp), False{}, ha2)))))
    case False{} False{}:
      +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
      e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), M.maybe_nat_eq(Some{dp}, Some{q}), False{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), Some{dp}, m => M.maybe_nat_eq(m, Some{q}), hd), heqb)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, q),
        M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        sum_deleg_bal_debit(ds, bs, addr, amt, q, hnd, hle),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
          c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)), e_cond))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
        heq(q),
        full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
          Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))

law debit_idx_eq:
  for d_opt: Maybe<&2, Nat>
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for +addr: Nat
  for +amt: Nat
  for +q: Nat
  for hd: {M.deleg_get(ds, addr) == d_opt : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hle: {Nat.is_le(amt, M.bal_get(bs, addr)) == True{} : Bool}
  for heq: IdxEqFull(M.CState{ps, ds, bs}, idx)
  {M.idx_get_weight(M.idx_on_debit_deleg(d_opt, ps, idx, amt), q) ==
   M.full_scan_weight(M.CState{ps, ds, M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))}, q) : Nat}

def debit_idx_eq(d_opt, ps, ds, bs, idx, addr, amt, q, hd, hnd, hle, heq):
  match d_opt:
    case None{}:
      +bs1 = M.bals_set(bs, addr, Nat.sub(M.bal_get(bs, addr), amt))
      e_cond = cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, addr), None{}, m => M.maybe_nat_eq(m, Some{q}), hd)
      e_sum = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, q),
        M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)),
        M.sum_delegated_znn(ds, bs, q),
        sum_deleg_bal_debit(ds, bs, addr, amt, q, hnd, hle),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, addr), Some{q}), False{},
          c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, q), amt), M.sum_delegated_znn(ds, bs, q)), e_cond))
      Equal.trans(Nat,
        M.idx_get_weight(idx, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs, q),
        M.full_scan_weight_active(M.pillar_is_active(ps, q), ds, bs1, q),
        heq(q),
        full_scan_active_cong_bs(M.pillar_is_active(ps, q), ds, bs, bs1, q,
          Equal.sym(Nat, M.sum_delegated_znn(ds, bs1, q), M.sum_delegated_znn(ds, bs, q), e_sum)))
    case Some{+dp}:
      debit_idx_step(M.pillar_is_active(ps, dp), Nat.is_eq(dp, q),
        ps, ds, bs, idx, addr, amt, dp, q, {==}, {==}, hd, hnd, hle, heq)

# Combine all 8 ChainOps via pure Bool invariant sys_valid_b

law transfer_cs_valid_step:
  for ok: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for hist: List<&2, M.IdxSnap>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hcs: {cs_valid_b(M.CState{ps, ds, bs}) == True{} : Bool}
  {cs_valid_b(M.sys_cs(M.apply_transfer_step(ok, M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt))) == True{} : Bool}

def transfer_cs_valid_step(ok, ps, ds, bs, idx, hist, from, to, amt, hcs):
  match ok:
    case False{}:
      hcs
    case True{}:
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{ps, ds, M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
          Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt))}) == True{} : Bool}, hcs)(hp => hdb =>
            and_k(M.delegs_no_dups(ds), M.bals_no_dups(bs),
              {cs_valid_b(M.CState{ps, ds, M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
                Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt))}) == True{} : Bool}, hdb)(hd => hb =>
                  +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
                  hb1 = bals_no_dups_set(bs, from, Nat.sub(M.bal_get(bs, from), amt), hb)
                  hb2 = bals_no_dups_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt), hb1)
                  Arith.bool_and_intro(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt)))),
                    hp, Arith.bool_and_intro(M.delegs_no_dups(ds), M.bals_no_dups(M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))), hd, hb2))))

law transfer_eq_step:
  for ok: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for hist: List<&2, M.IdxSnap>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +q: Nat
  for hok: {Nat.is_le(amt, M.bal_get(bs, from)) == ok : Bool}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hm: {idx_matches_b(M.CState{ps, ds, bs}, idx) == True{} : Bool}
  {M.idx_get_weight(M.sys_idx(M.apply_transfer_step(ok, M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt)), q) ==
   M.full_scan_weight(M.sys_cs(M.apply_transfer_step(ok, M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt)), q) : Nat}

def transfer_eq_step(ok, ps, ds, bs, idx, hist, from, to, amt, q, hok, hnd, hm):
  match ok:
    case False{}:
      idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, q)
    case True{}:
      +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
      +idx1 = M.idx_on_debit_deleg(M.deleg_get(ds, from), ps, idx, amt)
      dup_k(Bool, M.delegs_no_dups(ds), True{},
        {M.idx_get_weight(M.idx_on_credit_deleg(M.deleg_get(ds, to), ps, idx1, amt), q) ==
         M.full_scan_weight(M.CState{ps, ds, M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))}, q) : Nat}, hnd)(hd1 => hd2 =>
          credit_idx_eq(M.deleg_get(ds, to), ps, ds, bs1, idx1, to, amt, q, {==}, hd1,
            r => debit_idx_eq(M.deleg_get(ds, from), ps, ds, bs, idx, from, amt, r, {==}, hd2, hok,
              x => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, x))))

law rollback_sys_valid:
  for +cs: M.ChainState
  for +idx: List<&2, M.WeightEntry>
  for hist: List<&2, M.IdxSnap>
  for hs: {sys_valid_b(M.Sys{cs, idx, hist}) == True{} : Bool}
  {sys_valid_b(M.apply_rollback(cs, idx, hist)) == True{} : Bool}

def rollback_sys_valid(cs, idx, hist, hs):
  match hist:
    case Nil{}:
      hs
    case M.ISnap{+pcs, +pidx} <> +rest:
      Arith.bool_and_elim_r(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest),
        Arith.bool_and_elim_r(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest)), hs))

law sys_valid_b_extract_eq:
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  for +p: Nat
  {M.idx_get_weight(M.sys_idx(s), p) == M.full_scan_weight(M.sys_cs(s), p) : Nat}

def sys_valid_b_extract_eq(s, hs, p):
  match s:
    case M.Sys{+cs, +idx, +hist}:
      hm = Arith.bool_and_elim_l(idx_matches_b(cs, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(hist)), hs))
      idx_matches_b_to_eq(cs, idx, hm, p)

law op_eq_pointwise:
  for +op: M.ChainOp
  for +s: M.IdxSys
  for +q: Nat
  for hs: {sys_valid_b(s) == True{} : Bool}
  {M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), q) ==
   M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), q) : Nat}

def op_eq_pointwise(op, s, q, hs):
  match op s:
    case M.OpRegister{+p, +stake} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
      register_eq_step(Nat.is_eq(p, q), ps, ds, bs, idx, p, stake, q, {==},
        r => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, r))
    case M.OpRevoke{+p} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
      revoke_eq_step(Nat.is_eq(p, q), ps, ds, bs, idx, p, q, {==},
        r => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, r))
    case M.OpDelegate{+bk, +np} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      and_k(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)),
        {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, np}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) ==
         M.full_scan_weight(M.sys_cs(M.apply_op(M.OpDelegate{bk, np}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) : Nat}, hs)(hcs => hmh =>
          hd_nd = Arith.bool_and_elim_l(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            Arith.bool_and_elim_r(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)), hcs))
          hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist), hmh)
          +b = M.bal_get(bs, bk)
          +idx1 = M.idx_on_old_deleg(M.deleg_get(ds, bk), ps, idx, b)
          +dsr = M.delegs_remove(ds, bk)
          idx_add_deleg_step(M.pillar_is_active(ps, np), Nat.is_eq(np, q), ps, dsr, bs, idx1, bk, np, q, {==}, {==},
            r => idx_on_old_deleg_eq(M.deleg_get(ds, bk), ps, ds, bs, idx, bk, r, {==}, hd_nd,
              x => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, x))))
    case M.OpUndelegate{+bk} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      and_k(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)),
        {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpUndelegate{bk}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) ==
         M.full_scan_weight(M.sys_cs(M.apply_op(M.OpUndelegate{bk}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) : Nat}, hs)(hcs => hmh =>
          hd_nd = Arith.bool_and_elim_l(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            Arith.bool_and_elim_r(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)), hcs))
          hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist), hmh)
          idx_on_old_deleg_eq(M.deleg_get(ds, bk), ps, ds, bs, idx, bk, q, {==}, hd_nd,
            x => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, x)))
    case M.OpCreditZnn{+addr, +amt} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      and_k(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)),
        {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpCreditZnn{addr, amt}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) ==
         M.full_scan_weight(M.sys_cs(M.apply_op(M.OpCreditZnn{addr, amt}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) : Nat}, hs)(hcs => hmh =>
          hd_nd = Arith.bool_and_elim_l(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            Arith.bool_and_elim_r(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)), hcs))
          hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist), hmh)
          credit_idx_eq(M.deleg_get(ds, addr), ps, ds, bs, idx, addr, amt, q, {==}, hd_nd,
            x => idx_matches_b_to_eq(M.CState{ps, ds, bs}, idx, hm, x)))
    case M.OpTransferZnn{+from, +to, +amt} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      and_k(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)),
        {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpTransferZnn{from, to, amt}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) ==
         M.full_scan_weight(M.sys_cs(M.apply_op(M.OpTransferZnn{from, to, amt}, M.Sys{M.CState{ps, ds, bs}, idx, hist})), q) : Nat}, hs)(hcs => hmh =>
          hd_nd = Arith.bool_and_elim_l(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            Arith.bool_and_elim_r(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)), hcs))
          hm = Arith.bool_and_elim_l(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist), hmh)
          transfer_eq_step(Nat.is_le(amt, M.bal_get(bs, from)), ps, ds, bs, idx, hist, from, to, amt, q, {==}, hd_nd, hm))
    case M.OpCommit{} M.Sys{+cs, +idx, +hist}:
      hm = Arith.bool_and_elim_l(idx_matches_b(cs, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(hist)), hs))
      idx_matches_b_to_eq(cs, idx, hm, q)
    case M.OpRollback{} M.Sys{+cs, +idx, +hist}:
      sys_valid_b_extract_eq(M.apply_rollback(cs, idx, hist), rollback_sys_valid(cs, idx, hist, hs), q)

law pillars_match_after_op:
  for entries: List<&2, M.PillarRec>
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {pillars_match_b(entries, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s))) == True{} : Bool}

def pillars_match_after_op(entries, op, s, hs):
  match entries:
    case Nil{}:
      {==}
    case M.PRec{+p, _, _} <> +rest:
      dup_k(Bool, sys_valid_b(s), True{},
        {Bool.and(Nat.is_eq(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p)),
           pillars_match_b(rest, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s)))) == True{} : Bool}, hs)(hs1 => hs2 =>
          Arith.bool_and_intro(
            Nat.is_eq(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p)),
            pillars_match_b(rest, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s))),
            nat_eq_of_equal(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p),
              op_eq_pointwise(op, s, p, hs1)),
            pillars_match_after_op(rest, op, s, hs2)))

law idx_match_after_op:
  for entries: List<&2, M.WeightEntry>
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {idx_entries_match_b(entries, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s))) == True{} : Bool}

def idx_match_after_op(entries, op, s, hs):
  match entries:
    case Nil{}:
      {==}
    case M.WEnt{+p, _} <> +rest:
      dup_k(Bool, sys_valid_b(s), True{},
        {Bool.and(Nat.is_eq(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p)),
           idx_entries_match_b(rest, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s)))) == True{} : Bool}, hs)(hs1 => hs2 =>
          Arith.bool_and_intro(
            Nat.is_eq(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p)),
            idx_entries_match_b(rest, M.sys_cs(M.apply_op(op, s)), M.sys_idx(M.apply_op(op, s))),
            nat_eq_of_equal(M.idx_get_weight(M.sys_idx(M.apply_op(op, s)), p), M.full_scan_weight(M.sys_cs(M.apply_op(op, s)), p),
              op_eq_pointwise(op, s, p, hs1)),
            idx_match_after_op(rest, op, s, hs2)))

law op_cs_valid:
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {cs_valid_b(M.sys_cs(M.apply_op(op, s))) == True{} : Bool}

def op_cs_valid(op, s, hs):
  match op s:
    case M.OpRegister{+p, +stake} M.Sys{M.CState{+ps, +ds, +bs}, idx, hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{M.pillars_set(ps, p, stake, True{}), ds, bs}) == True{} : Bool}, hcs)(hp => hdb =>
          Arith.bool_and_intro(M.pillars_no_dups(M.pillars_set(ps, p, stake, True{})), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
            pillars_no_dups_set(ps, p, stake, True{}, hp), hdb))
    case M.OpRevoke{+p} M.Sys{M.CState{+ps, +ds, +bs}, idx, hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{M.pillars_set(ps, p, 0n, False{}), ds, bs}) == True{} : Bool}, hcs)(hp => hdb =>
          Arith.bool_and_intro(M.pillars_no_dups(M.pillars_set(ps, p, 0n, False{})), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
            pillars_no_dups_set(ps, p, 0n, False{}, hp), hdb))
    case M.OpDelegate{+bk, +np} M.Sys{M.CState{+ps, +ds, +bs}, idx, hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{ps, M.delegs_set(ds, bk, np), bs}) == True{} : Bool}, hcs)(hp => hdb =>
          and_k(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            {cs_valid_b(M.CState{ps, M.delegs_set(ds, bk, np), bs}) == True{} : Bool}, hdb)(hd => hb =>
              Arith.bool_and_intro(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(M.delegs_set(ds, bk, np)), M.bals_no_dups(bs)),
                hp, Arith.bool_and_intro(M.delegs_no_dups(M.delegs_set(ds, bk, np)), M.bals_no_dups(bs), delegs_no_dups_set(ds, bk, np, hd), hb))))
    case M.OpUndelegate{+bk} M.Sys{M.CState{+ps, +ds, +bs}, idx, hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{ps, M.delegs_remove(ds, bk), bs}) == True{} : Bool}, hcs)(hp => hdb =>
          and_k(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            {cs_valid_b(M.CState{ps, M.delegs_remove(ds, bk), bs}) == True{} : Bool}, hdb)(hd => hb =>
              Arith.bool_and_intro(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(M.delegs_remove(ds, bk)), M.bals_no_dups(bs)),
                hp, Arith.bool_and_intro(M.delegs_no_dups(M.delegs_remove(ds, bk)), M.bals_no_dups(bs), delegs_no_dups_remove(ds, bk, hd), hb))))
    case M.OpCreditZnn{+addr, +amt} M.Sys{M.CState{+ps, +ds, +bs}, idx, hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      and_k(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(bs)),
        {cs_valid_b(M.CState{ps, ds, M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))}) == True{} : Bool}, hcs)(hp => hdb =>
          and_k(M.delegs_no_dups(ds), M.bals_no_dups(bs),
            {cs_valid_b(M.CState{ps, ds, M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))}) == True{} : Bool}, hdb)(hd => hb =>
              Arith.bool_and_intro(M.pillars_no_dups(ps), Bool.and(M.delegs_no_dups(ds), M.bals_no_dups(M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt)))),
                hp, Arith.bool_and_intro(M.delegs_no_dups(ds), M.bals_no_dups(M.bals_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt))),
                  hd, bals_no_dups_set(bs, addr, Nat.add(M.bal_get(bs, addr), amt), hb)))))
    case M.OpTransferZnn{+from, +to, +amt} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      hcs = Arith.bool_and_elim_l(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs)
      transfer_cs_valid_step(Nat.is_le(amt, M.bal_get(bs, from)), ps, ds, bs, idx, hist, from, to, amt, hcs)
    case M.OpCommit{} M.Sys{+cs, +idx, hist}:
      Arith.bool_and_elim_l(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(hist)), hs)
    case M.OpRollback{} M.Sys{+cs, +idx, hist}:
      match hist:
        case Nil{}:
          Arith.bool_and_elim_l(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), True{}), hs)
        case M.ISnap{+pcs, +pidx} <> +rest:
          hh = Arith.bool_and_elim_r(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest),
            Arith.bool_and_elim_r(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest)), hs))
          Arith.bool_and_elim_l(cs_valid_b(pcs), Bool.and(idx_matches_b(pcs, pidx), hist_valid_b(rest)), hh)

law transfer_hist_unchanged:
  for ok: Bool
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +idx: List<&2, M.WeightEntry>
  for hist: List<&2, M.IdxSnap>
  for from: Nat
  for to: Nat
  for amt: Nat
  {M.sys_hist(M.apply_transfer_step(ok, M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt)) == hist : List<&2, M.IdxSnap>}

def transfer_hist_unchanged(ok, ps, ds, bs, idx, hist, from, to, amt):
  match ok:
    case False{}:
      {==}
    case True{}:
      {==}

law op_hist_valid:
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {hist_valid_b(M.sys_hist(M.apply_op(op, s))) == True{} : Bool}

def op_hist_valid(op, s, hs):
  match op s:
    case M.OpRegister{_, _} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
    case M.OpRevoke{_} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
    case M.OpDelegate{_, _} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
    case M.OpUndelegate{_} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
    case M.OpCreditZnn{_, _} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
    case M.OpTransferZnn{+from, +to, +amt} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      hh = Arith.bool_and_elim_r(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist),
        Arith.bool_and_elim_r(cs_valid_b(M.CState{ps, ds, bs}), Bool.and(idx_matches_b(M.CState{ps, ds, bs}, idx), hist_valid_b(hist)), hs))
      Equal.trans(Bool,
        hist_valid_b(M.sys_hist(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt))),
        hist_valid_b(hist),
        True{},
        cong(List<&2, M.IdxSnap>, Bool,
          M.sys_hist(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), M.Sys{M.CState{ps, ds, bs}, idx, hist}, from, to, amt)),
          hist, h => hist_valid_b(h),
          transfer_hist_unchanged(Nat.is_le(amt, M.bal_get(bs, from)), ps, ds, bs, idx, hist, from, to, amt)),
        hh)
    case M.OpCommit{} M.Sys{+cs, +idx, +hist}:
      hs
    case M.OpRollback{} M.Sys{+cs, +idx, hist}:
      match hist:
        case Nil{}:
          {==}
        case M.ISnap{+pcs, +pidx} <> +rest:
          hh = Arith.bool_and_elim_r(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest),
            Arith.bool_and_elim_r(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(M.ISnap{pcs, pidx} <> rest)), hs))
          Arith.bool_and_elim_r(idx_matches_b(pcs, pidx), hist_valid_b(rest),
            Arith.bool_and_elim_r(cs_valid_b(pcs), Bool.and(idx_matches_b(pcs, pidx), hist_valid_b(rest)), hh))

law sys_valid_b_assemble:
  for +s: M.IdxSys
  for hcs: {cs_valid_b(M.sys_cs(s)) == True{} : Bool}
  for hm: {idx_matches_b(M.sys_cs(s), M.sys_idx(s)) == True{} : Bool}
  for hh: {hist_valid_b(M.sys_hist(s)) == True{} : Bool}
  {sys_valid_b(s) == True{} : Bool}

def sys_valid_b_assemble(s, hcs, hm, hh):
  match s:
    case M.Sys{+cs, +idx, hist}:
      Arith.bool_and_intro(cs_valid_b(cs), Bool.and(idx_matches_b(cs, idx), hist_valid_b(hist)), hcs,
        Arith.bool_and_intro(idx_matches_b(cs, idx), hist_valid_b(hist), hm, hh))

law sys_valid_b_apply_op:
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {sys_valid_b(M.apply_op(op, s)) == True{} : Bool}

def sys_valid_b_apply_op(op, s, hs):
  +s1 = M.apply_op(op, s)
  dup_k(Bool, sys_valid_b(s), True{}, {sys_valid_b(s1) == True{} : Bool}, hs)(h1 => h234 =>
    dup_k(Bool, sys_valid_b(s), True{}, {sys_valid_b(s1) == True{} : Bool}, h234)(h2 => h34 =>
      dup_k(Bool, sys_valid_b(s), True{}, {sys_valid_b(s1) == True{} : Bool}, h34)(h3 => h4 =>
        hcs = op_cs_valid(op, s, h1)
        hpm = pillars_match_after_op(M.cs_pillars(M.sys_cs(s1)), op, s, h2)
        him = idx_match_after_op(M.sys_idx(s1), op, s, h3)
        hm = Arith.bool_and_intro(pillars_match_b(M.cs_pillars(M.sys_cs(s1)), M.sys_cs(s1), M.sys_idx(s1)),
          idx_entries_match_b(M.sys_idx(s1), M.sys_cs(s1), M.sys_idx(s1)), hpm, him)
        hh = op_hist_valid(op, s, h4)
        sys_valid_b_assemble(s1, hcs, hm, hh))))

law sys_valid_b_run_ops:
  for ops: List<&2, M.ChainOp>
  for +s: M.IdxSys
  for hs: {sys_valid_b(s) == True{} : Bool}
  {sys_valid_b(M.run_ops(ops, s)) == True{} : Bool}

def sys_valid_b_run_ops(ops, s, hs):
  match ops:
    case Nil{}:
      hs
    case +op <> rest:
      sys_valid_b_run_ops(rest, M.apply_op(op, s), sys_valid_b_apply_op(op, s, hs))

# Law 1: delegation_index_matches_full_scan
def Laws.delegation_index_matches_full_scan(ops, p):
  sys_valid_b_extract_eq(M.run_ops(ops, M.empty_sys()),
    sys_valid_b_run_ops(ops, M.empty_sys(), {==}), p)

# Law 2: full_scan_delegation_spec_sanity
law full_scan_fresh_deleg:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +bk: Nat
  for +p1: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for ha1: {M.pillar_is_active(ps, p1) == True{} : Bool}
  for hd: {M.deleg_get(ds, bk) == None{} : Maybe<&2, Nat>}
  {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p1), bs}, p1) ==
   Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p1), M.bal_get(bs, bk)) : Nat}

def full_scan_fresh_deleg(ps, ds, bs, bk, p1, hnd, ha1, hd):
  +b = M.bal_get(bs, bk)
  +dsr = M.delegs_remove(ds, bk)
  %sym_t(M.pillar_is_active(ps, p1), ha1) : {
    M.full_scan_weight_active(_, M.delegs_set(ds, bk, p1), bs, p1) ==
    Nat.add(M.full_scan_weight_active(_, ds, bs, p1), b) : Nat}
  %sym_t(Nat.is_eq(p1, p1), Arith.nat_eq_refl(p1)) : {
    M.sum_add_if(_, b, M.sum_delegated_znn(dsr, bs, p1)) ==
    Nat.add(M.sum_delegated_znn(ds, bs, p1), b) : Nat}
  e_cond = cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), None{}, m => M.maybe_nat_eq(m, Some{p1}), hd)
  e_sum = Equal.trans(Nat,
    M.sum_delegated_znn(dsr, bs, p1),
    M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}), b, M.sum_delegated_znn(dsr, bs, p1)),
    M.sum_delegated_znn(ds, bs, p1),
    cong(Bool, Nat, False{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}),
      c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, p1)),
      sym_f(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}), e_cond)),
    sum_deleg_remove(ds, bs, bk, p1, hnd))
  Equal.trans(Nat,
    Nat.add(b, M.sum_delegated_znn(dsr, bs, p1)),
    Nat.add(b, M.sum_delegated_znn(ds, bs, p1)),
    Nat.add(M.sum_delegated_znn(ds, bs, p1), b),
    cong(Nat, Nat, M.sum_delegated_znn(dsr, bs, p1), M.sum_delegated_znn(ds, bs, p1), x => Nat.add(b, x), e_sum),
    Arith.add_comm(b, M.sum_delegated_znn(ds, bs, p1)))

law full_scan_redeleg_p1:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +bk: Nat
  for +p1: Nat
  for +p2: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  for ha1: {M.pillar_is_active(ps, p1) == True{} : Bool}
  for hd: {M.deleg_get(ds, bk) == Some{p1} : Maybe<&2, Nat>}
  {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) ==
   Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), M.bal_get(bs, bk)) : Nat}

def full_scan_redeleg_p1(ps, ds, bs, bk, p1, p2, hnd, hne, ha1, hd):
  +b = M.bal_get(bs, bk)
  +dsr = M.delegs_remove(ds, bk)
  %sym_t(M.pillar_is_active(ps, p1), ha1) : {
    M.full_scan_weight_active(_, M.delegs_set(ds, bk, p2), bs, p1) ==
    Nat.sub(M.full_scan_weight_active(_, ds, bs, p1), b) : Nat}
  %sym_f(Nat.is_eq(p2, p1), nat_eq_false_sym(p1, p2, hne)) : {
    M.sum_add_if(_, b, M.sum_delegated_znn(dsr, bs, p1)) ==
    Nat.sub(M.sum_delegated_znn(ds, bs, p1), b) : Nat}
  e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}), M.maybe_nat_eq(Some{p1}, Some{p1}), True{},
    cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), Some{p1}, m => M.maybe_nat_eq(m, Some{p1}), hd),
    Arith.nat_eq_refl(p1))
  e_sum = Equal.trans(Nat,
    Nat.add(b, M.sum_delegated_znn(dsr, bs, p1)),
    M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}), b, M.sum_delegated_znn(dsr, bs, p1)),
    M.sum_delegated_znn(ds, bs, p1),
    cong(Bool, Nat, True{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}),
      c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, p1)),
      sym_t(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p1}), e_cond)),
    sum_deleg_remove(ds, bs, bk, p1, hnd))
  Equal.trans(Nat,
    M.sum_delegated_znn(dsr, bs, p1),
    Nat.sub(Nat.add(b, M.sum_delegated_znn(dsr, bs, p1)), b),
    Nat.sub(M.sum_delegated_znn(ds, bs, p1), b),
    Equal.sym(Nat, Nat.sub(Nat.add(b, M.sum_delegated_znn(dsr, bs, p1)), b), M.sum_delegated_znn(dsr, bs, p1),
      Arith.add_sub_cancel_l(b, M.sum_delegated_znn(dsr, bs, p1))),
    cong(Nat, Nat, Nat.add(b, M.sum_delegated_znn(dsr, bs, p1)), M.sum_delegated_znn(ds, bs, p1),
      x => Nat.sub(x, b), e_sum))

law full_scan_redeleg_p2:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +bk: Nat
  for +p1: Nat
  for +p2: Nat
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  for ha2: {M.pillar_is_active(ps, p2) == True{} : Bool}
  for hd: {M.deleg_get(ds, bk) == Some{p1} : Maybe<&2, Nat>}
  {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) ==
   Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), M.bal_get(bs, bk)) : Nat}

def full_scan_redeleg_p2(ps, ds, bs, bk, p1, p2, hnd, hne, ha2, hd):
  +b = M.bal_get(bs, bk)
  +dsr = M.delegs_remove(ds, bk)
  %sym_t(M.pillar_is_active(ps, p2), ha2) : {
    M.full_scan_weight_active(_, M.delegs_set(ds, bk, p2), bs, p2) ==
    Nat.add(M.full_scan_weight_active(_, ds, bs, p2), b) : Nat}
  %sym_t(Nat.is_eq(p2, p2), Arith.nat_eq_refl(p2)) : {
    M.sum_add_if(_, b, M.sum_delegated_znn(dsr, bs, p2)) ==
    Nat.add(M.sum_delegated_znn(ds, bs, p2), b) : Nat}
  e_cond = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p2}), M.maybe_nat_eq(Some{p1}, Some{p2}), False{},
    cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, bk), Some{p1}, m => M.maybe_nat_eq(m, Some{p2}), hd),
    hne)
  e_sum = Equal.trans(Nat,
    M.sum_delegated_znn(dsr, bs, p2),
    M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p2}), b, M.sum_delegated_znn(dsr, bs, p2)),
    M.sum_delegated_znn(ds, bs, p2),
    cong(Bool, Nat, False{}, M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p2}),
      c => M.sum_add_if(c, b, M.sum_delegated_znn(dsr, bs, p2)),
      sym_f(M.maybe_nat_eq(M.deleg_get(ds, bk), Some{p2}), e_cond)),
    sum_deleg_remove(ds, bs, bk, p2, hnd))
  Equal.trans(Nat,
    Nat.add(b, M.sum_delegated_znn(dsr, bs, p2)),
    Nat.add(b, M.sum_delegated_znn(ds, bs, p2)),
    Nat.add(M.sum_delegated_znn(ds, bs, p2), b),
    cong(Nat, Nat, M.sum_delegated_znn(dsr, bs, p2), M.sum_delegated_znn(ds, bs, p2), x => Nat.add(b, x), e_sum),
    Arith.add_comm(b, M.sum_delegated_znn(ds, bs, p2)))

law op_revoke_idx_eq:
  for s: M.IdxSys
  for +p: Nat
  {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpRevoke{p}, s)), p) == 0n : Nat}

def op_revoke_idx_eq(s, p):
  match s:
    case M.Sys{M.CState{_, _, _}, +idx, _}:
      idx_get_remove_eq(idx, p)

law op_revoke_idx_ne:
  for s: M.IdxSys
  for +p: Nat
  for +q: Nat
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpRevoke{p}, s)), q) == M.idx_get_weight(M.sys_idx(s), q) : Nat}

def op_revoke_idx_ne(s, p, q, hne):
  match s:
    case M.Sys{M.CState{_, _, _}, +idx, _}:
      idx_get_remove_ne(idx, p, q, hne)

law op_revoke_fs_eq:
  for s: M.IdxSys
  for +p: Nat
  {M.full_scan_weight(M.sys_cs(M.apply_op(M.OpRevoke{p}, s)), p) == 0n : Nat}

def op_revoke_fs_eq(s, p):
  match s:
    case M.Sys{M.CState{+ps, ds, bs}, _, _}:
      cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), p), False{},
        a => M.full_scan_weight_active(a, ds, bs, p),
        pillar_is_active_set_eq(ps, p, 0n, False{}))

law op_revoke_fs_ne:
  for s: M.IdxSys
  for +p: Nat
  for +q: Nat
  for hne: {Nat.is_eq(p, q) == False{} : Bool}
  {M.full_scan_weight(M.sys_cs(M.apply_op(M.OpRevoke{p}, s)), q) == M.full_scan_weight(M.sys_cs(s), q) : Nat}

def op_revoke_fs_ne(s, p, q, hne):
  match s:
    case M.Sys{M.CState{+ps, ds, bs}, _, _}:
      cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p, 0n, False{}), q), M.pillar_is_active(ps, q),
        a => M.full_scan_weight_active(a, ds, bs, q),
        pillar_is_active_set_ne(ps, p, q, 0n, False{}, hne))

law op_fresh_deleg_go:
  for s: M.IdxSys
  for +bk: Nat
  for +p1: Nat
  for ha1: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), p1) == True{} : Bool}
  for hd: {M.deleg_get(M.cs_delegs(M.sys_cs(s)), bk) == None{} : Maybe<&2, Nat>}
  {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p1}, s)), p1) ==
   Nat.add(M.idx_get_weight(M.sys_idx(s), p1), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}
  & ({M.delegs_no_dups(M.cs_delegs(M.sys_cs(s))) == True{} : Bool} ->
     {M.full_scan_weight(M.sys_cs(M.apply_op(M.OpDelegate{bk, p1}, s)), p1) ==
      Nat.add(M.full_scan_weight(M.sys_cs(s), p1), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat})

def op_fresh_deleg_go(s, bk, p1, ha1, hd):
  match s:
    case M.Sys{M.CState{+ps, +ds, +bs}, +idx, hist}:
      +b = M.bal_get(bs, bk)
      +idx1 = M.idx_on_old_deleg(M.deleg_get(ds, bk), ps, idx, b)
      +idx2 = M.idx_add_if_active(M.pillar_is_active(ps, p1), idx1, p1, b)
      +idx2_clean = M.idx_set(idx, p1, Nat.add(M.idx_get_weight(idx, p1), b))
      dup_k(Bool, M.pillar_is_active(ps, p1), True{},
        {M.idx_get_weight(idx2, p1) == Nat.add(M.idx_get_weight(idx, p1), b) : Nat}
        & ({M.delegs_no_dups(ds) == True{} : Bool} ->
           {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p1), bs}, p1) ==
            Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}), ha1)(ha1_i => ha1_f =>
        dup_k(Maybe<&2, Nat>, M.deleg_get(ds, bk), None{},
          {M.idx_get_weight(idx2, p1) == Nat.add(M.idx_get_weight(idx, p1), b) : Nat}
          & ({M.delegs_no_dups(ds) == True{} : Bool} ->
             {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p1), bs}, p1) ==
              Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}), hd)(hd_i => hd_f =>
          e_idx1 = cong(Maybe<&2, Nat>, List<&2, M.WeightEntry>, M.deleg_get(ds, bk), None{},
            m => M.idx_on_old_deleg(m, ps, idx, b), hd_i)
          e_idx2 = Equal.trans(List<&2, M.WeightEntry>,
            idx2,
            M.idx_add_if_active(True{}, idx1, p1, b),
            idx2_clean,
            cong(Bool, List<&2, M.WeightEntry>, M.pillar_is_active(ps, p1), True{},
              a => M.idx_add_if_active(a, idx1, p1, b), ha1_i),
            cong(List<&2, M.WeightEntry>, List<&2, M.WeightEntry>, idx1, idx,
              ix => M.idx_set(ix, p1, Nat.add(M.idx_get_weight(ix, p1), b)), e_idx1))
          r_idx = Equal.trans(Nat,
            M.idx_get_weight(idx2, p1),
            M.idx_get_weight(idx2_clean, p1),
            Nat.add(M.idx_get_weight(idx, p1), b),
            cong(List<&2, M.WeightEntry>, Nat, idx2, idx2_clean, ix => M.idx_get_weight(ix, p1), e_idx2),
            idx_get_set_eq(idx, p1, Nat.add(M.idx_get_weight(idx, p1), b)))
          (r_idx, hnd => full_scan_fresh_deleg(ps, ds, bs, bk, p1, hnd, ha1_f, hd_f))))

law redelegate_moves_go:
  for s: M.IdxSys
  for +bk: Nat
  for +p1: Nat
  for +p2: Nat
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  for ha1: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), p1) == True{} : Bool}
  for ha2: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), p2) == True{} : Bool}
  for hd: {M.deleg_get(M.cs_delegs(M.sys_cs(s)), bk) == Some{p1} : Maybe<&2, Nat>}
  {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s)), p1) ==
   Nat.sub(M.idx_get_weight(M.sys_idx(s), p1), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}
  & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s)), p2) ==
     Nat.add(M.idx_get_weight(M.sys_idx(s), p2), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}

def redelegate_moves_go(s, bk, p1, p2, hne, ha1, ha2, hd):
  match s:
    case M.Sys{M.CState{+ps, +ds, +bs}, +idx, hist}:
      +b = M.bal_get(bs, bk)
      +idx1 = M.idx_on_old_deleg(M.deleg_get(ds, bk), ps, idx, b)
      +idx1_clean = M.idx_set(idx, p1, M.idx_redelegate_sub_old(M.idx_get_weight(idx, p1), b))
      e_idx1 = Equal.trans(List<&2, M.WeightEntry>,
        idx1,
        M.idx_sub_if_active(M.pillar_is_active(ps, p1), idx, p1, b),
        idx1_clean,
        cong(Maybe<&2, Nat>, List<&2, M.WeightEntry>, M.deleg_get(ds, bk), Some{p1},
          m => M.idx_on_old_deleg(m, ps, idx, b), hd),
        cong(Bool, List<&2, M.WeightEntry>, M.pillar_is_active(ps, p1), True{},
          a => M.idx_sub_if_active(a, idx, p1, b), ha1))
      +idx2 = M.idx_add_if_active(M.pillar_is_active(ps, p2), idx1, p2, b)
      +idx2_clean = M.idx_set(idx1_clean, p2, Nat.add(M.idx_get_weight(idx1_clean, p2), b))
      e_idx2 = Equal.trans(List<&2, M.WeightEntry>,
        idx2,
        M.idx_add_if_active(True{}, idx1, p2, b),
        idx2_clean,
        cong(Bool, List<&2, M.WeightEntry>, M.pillar_is_active(ps, p2), True{},
          a => M.idx_add_if_active(a, idx1, p2, b), ha2),
        cong(List<&2, M.WeightEntry>, List<&2, M.WeightEntry>, idx1, idx1_clean,
          ix => M.idx_set(ix, p2, Nat.add(M.idx_get_weight(ix, p2), b)), e_idx1))
      dup_k(List<&2, M.WeightEntry>, idx2, idx2_clean,
        {M.idx_get_weight(idx2, p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
        & {M.idx_get_weight(idx2, p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}, e_idx2)(ei1 => ei2 =>
          dup_k(Bool, Nat.is_eq(p1, p2), False{},
            {M.idx_get_weight(idx2, p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
            & {M.idx_get_weight(idx2, p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}, hne)(hn1 => hn2 =>
              r1 = Equal.trans(Nat,
                M.idx_get_weight(idx2, p1),
                M.idx_get_weight(idx2_clean, p1),
                Nat.sub(M.idx_get_weight(idx, p1), b),
                cong(List<&2, M.WeightEntry>, Nat, idx2, idx2_clean, ix => M.idx_get_weight(ix, p1), ei1),
                Equal.trans(Nat,
                  M.idx_get_weight(idx2_clean, p1),
                  M.idx_get_weight(idx1_clean, p1),
                  Nat.sub(M.idx_get_weight(idx, p1), b),
                  idx_get_set_ne(idx1_clean, p2, p1, Nat.add(M.idx_get_weight(idx1_clean, p2), b), nat_eq_false_sym(p1, p2, hn1)),
                  idx_get_set_eq(idx, p1, Nat.sub(M.idx_get_weight(idx, p1), b))))
              r2 = Equal.trans(Nat,
                M.idx_get_weight(idx2, p2),
                M.idx_get_weight(idx2_clean, p2),
                Nat.add(M.idx_get_weight(idx, p2), b),
                cong(List<&2, M.WeightEntry>, Nat, idx2, idx2_clean, ix => M.idx_get_weight(ix, p2), ei2),
                Equal.trans(Nat,
                  M.idx_get_weight(idx2_clean, p2),
                  Nat.add(M.idx_get_weight(idx1_clean, p2), b),
                  Nat.add(M.idx_get_weight(idx, p2), b),
                  idx_get_set_eq(idx1_clean, p2, Nat.add(M.idx_get_weight(idx1_clean, p2), b)),
                  cong(Nat, Nat, M.idx_get_weight(idx1_clean, p2), M.idx_get_weight(idx, p2), x => Nat.add(x, b),
                    idx_get_set_ne(idx, p1, p2, M.idx_redelegate_sub_old(M.idx_get_weight(idx, p1), b), hn2))))
              (r1, r2)))

law op_redeleg_go:
  for s: M.IdxSys
  for +bk: Nat
  for +p1: Nat
  for +p2: Nat
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  for ha1: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), p1) == True{} : Bool}
  for ha2: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), p2) == True{} : Bool}
  for hd: {M.deleg_get(M.cs_delegs(M.sys_cs(s)), bk) == Some{p1} : Maybe<&2, Nat>}
  {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s)), p1) ==
   Nat.sub(M.idx_get_weight(M.sys_idx(s), p1), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}
  & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s)), p2) ==
     Nat.add(M.idx_get_weight(M.sys_idx(s), p2), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}
  & ({M.delegs_no_dups(M.cs_delegs(M.sys_cs(s))) == True{} : Bool} ->
     ({M.full_scan_weight(M.sys_cs(M.apply_op(M.OpDelegate{bk, p2}, s)), p1) ==
       Nat.sub(M.full_scan_weight(M.sys_cs(s), p1), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}
      & {M.full_scan_weight(M.sys_cs(M.apply_op(M.OpDelegate{bk, p2}, s)), p2) ==
         Nat.add(M.full_scan_weight(M.sys_cs(s), p2), M.bal_get(M.cs_bals(M.sys_cs(s)), bk)) : Nat}))

def op_redeleg_go(s, bk, p1, p2, hne, ha1, ha2, hd):
  match s:
    case M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      +s0 = {M.Sys{M.CState{ps, ds, bs}, idx, hist} : M.IdxSys}
      +b = M.bal_get(bs, bk)
      dup_k(Bool, Nat.is_eq(p1, p2), False{},
        {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
        & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}
        & ({M.delegs_no_dups(ds) == True{} : Bool} ->
           ({M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
            & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat})), hne)(hne_i => hne_f =>
        dup_k(Bool, M.pillar_is_active(ps, p1), True{},
          {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
          & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}
          & ({M.delegs_no_dups(ds) == True{} : Bool} ->
             ({M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
              & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat})), ha1)(ha1_i => ha1_f =>
          dup_k(Bool, M.pillar_is_active(ps, p2), True{},
            {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
            & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}
            & ({M.delegs_no_dups(ds) == True{} : Bool} ->
               ({M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat})), ha2)(ha2_i => ha2_f =>
            dup_k(Maybe<&2, Nat>, M.deleg_get(ds, bk), Some{p1},
              {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
              & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}
              & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                 ({M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                  & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat})), hd)(hd_i => hd_f =>
              pair_k(
                {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat},
                {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat},
                {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p1) == Nat.sub(M.idx_get_weight(idx, p1), b) : Nat}
                & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpDelegate{bk, p2}, s0)), p2) == Nat.add(M.idx_get_weight(idx, p2), b) : Nat}
                & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                   ({M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                    & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat})),
                redelegate_moves_go(s0, bk, p1, p2, hne_i, ha1_i, ha2_i, hd_i),
                ri1 => ri2 =>
                  (ri1,
                   (ri2,
                    hnd =>
                      dup_k(Bool, M.delegs_no_dups(ds), True{},
                        {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                        & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat}, hnd)(hnd1 => hnd2 =>
                        dup_k(Bool, Nat.is_eq(p1, p2), False{},
                          {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                          & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat}, hne_f)(hne1 => hne2 =>
                          dup_k(Maybe<&2, Nat>, M.deleg_get(ds, bk), Some{p1},
                            {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), b) : Nat}
                            & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), b) : Nat}, hd_f)(hd1 => hd2 =>
                            (full_scan_redeleg_p1(ps, ds, bs, bk, p1, p2, hnd1, hne1, ha1_f, hd1),
                             full_scan_redeleg_p2(ps, ds, bs, bk, p1, p2, hnd2, hne2, ha2_f, hd2))))))))))))

law op_transfer_bals:
  for +bs: List<&2, M.BalRec>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hne_a: {Nat.is_eq(from, to) == False{} : Bool}
  {M.bal_get(M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
     Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt)), from) ==
   Nat.sub(M.bal_get(bs, from), amt) : Nat}
  & {M.bal_get(M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
       Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt)), to) ==
     Nat.add(M.bal_get(bs, to), amt) : Nat}

def op_transfer_bals(bs, from, to, amt, hne_a):
  +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
  +bs2 = M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))
  dup_k(Bool, Nat.is_eq(from, to), False{},
    {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
    & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}, hne_a)(hna1 => hna2 =>
      rb1 = Equal.trans(Nat,
        M.bal_get(bs2, from),
        M.bal_get(bs1, from),
        Nat.sub(M.bal_get(bs, from), amt),
        bal_get_set_ne(bs1, to, from, Nat.add(M.bal_get(bs1, to), amt), nat_eq_false_sym(from, to, hna1)),
        bal_get_set_eq(bs, from, Nat.sub(M.bal_get(bs, from), amt)))
      rb2 = Equal.trans(Nat,
        M.bal_get(bs2, to),
        Nat.add(M.bal_get(bs1, to), amt),
        Nat.add(M.bal_get(bs, to), amt),
        bal_get_set_eq(bs1, to, Nat.add(M.bal_get(bs1, to), amt)),
        cong(Nat, Nat, M.bal_get(bs1, to), M.bal_get(bs, to), x => Nat.add(x, amt),
          bal_get_set_ne(bs, from, to, Nat.sub(M.bal_get(bs, from), amt), hna2)))
      (rb1, rb2))

law op_transfer_idx:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +idx: List<&2, M.WeightEntry>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +pf: Nat
  for +pt: Nat
  for hne_p: {Nat.is_eq(pf, pt) == False{} : Bool}
  for haf: {M.pillar_is_active(ps, pf) == True{} : Bool}
  for hat: {M.pillar_is_active(ps, pt) == True{} : Bool}
  for hdf: {M.deleg_get(ds, from) == Some{pf} : Maybe<&2, Nat>}
  for hdt: {M.deleg_get(ds, to) == Some{pt} : Maybe<&2, Nat>}
  {M.idx_get_weight(M.idx_on_credit_deleg(M.deleg_get(ds, to), ps,
     M.idx_on_debit_deleg(M.deleg_get(ds, from), ps, idx, amt), amt), pf) ==
   Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
  & {M.idx_get_weight(M.idx_on_credit_deleg(M.deleg_get(ds, to), ps,
       M.idx_on_debit_deleg(M.deleg_get(ds, from), ps, idx, amt), amt), pt) ==
     Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}

def op_transfer_idx(ps, ds, idx, from, to, amt, pf, pt, hne_p, haf, hat, hdf, hdt):
  +idx1 = M.idx_on_debit_deleg(M.deleg_get(ds, from), ps, idx, amt)
  +idx1_clean = M.idx_set(idx, pf, Nat.sub(M.idx_get_weight(idx, pf), amt))
  e_idx1 = Equal.trans(List<&2, M.WeightEntry>,
    idx1,
    M.idx_debit_if_active(M.pillar_is_active(ps, pf), idx, pf, amt),
    idx1_clean,
    cong(Maybe<&2, Nat>, List<&2, M.WeightEntry>, M.deleg_get(ds, from), Some{pf},
      m => M.idx_on_debit_deleg(m, ps, idx, amt), hdf),
    cong(Bool, List<&2, M.WeightEntry>, M.pillar_is_active(ps, pf), True{},
      a => M.idx_debit_if_active(a, idx, pf, amt), haf))
  +idx2 = M.idx_on_credit_deleg(M.deleg_get(ds, to), ps, idx1, amt)
  +idx2_clean = M.idx_set(idx1_clean, pt, M.idx_transfer_credit_to(M.idx_get_weight(idx1_clean, pt), amt))
  e_idx2 = Equal.trans(List<&2, M.WeightEntry>,
    idx2,
    M.idx_credit_if_active(M.pillar_is_active(ps, pt), idx1, pt, amt),
    idx2_clean,
    cong(Maybe<&2, Nat>, List<&2, M.WeightEntry>, M.deleg_get(ds, to), Some{pt},
      m => M.idx_on_credit_deleg(m, ps, idx1, amt), hdt),
    Equal.trans(List<&2, M.WeightEntry>,
      M.idx_credit_if_active(M.pillar_is_active(ps, pt), idx1, pt, amt),
      M.idx_credit_if_active(True{}, idx1, pt, amt),
      idx2_clean,
      cong(Bool, List<&2, M.WeightEntry>, M.pillar_is_active(ps, pt), True{},
        a => M.idx_credit_if_active(a, idx1, pt, amt), hat),
      cong(List<&2, M.WeightEntry>, List<&2, M.WeightEntry>, idx1, idx1_clean,
        ix => M.idx_set(ix, pt, M.idx_transfer_credit_to(M.idx_get_weight(ix, pt), amt)), e_idx1)))
  dup_k(List<&2, M.WeightEntry>, idx2, idx2_clean,
    {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
    & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}, e_idx2)(ei1 => ei2 =>
      dup_k(Bool, Nat.is_eq(pf, pt), False{},
        {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
        & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}, hne_p)(hn1 => hn2 =>
          r1 = Equal.trans(Nat,
            M.idx_get_weight(idx2, pf),
            M.idx_get_weight(idx2_clean, pf),
            Nat.sub(M.idx_get_weight(idx, pf), amt),
            cong(List<&2, M.WeightEntry>, Nat, idx2, idx2_clean, ix => M.idx_get_weight(ix, pf), ei1),
            Equal.trans(Nat,
              M.idx_get_weight(idx2_clean, pf),
              M.idx_get_weight(idx1_clean, pf),
              Nat.sub(M.idx_get_weight(idx, pf), amt),
              idx_get_set_ne(idx1_clean, pt, pf, M.idx_transfer_credit_to(M.idx_get_weight(idx1_clean, pt), amt), nat_eq_false_sym(pf, pt, hn1)),
              idx_get_set_eq(idx, pf, Nat.sub(M.idx_get_weight(idx, pf), amt))))
          r2 = Equal.trans(Nat,
            M.idx_get_weight(idx2, pt),
            M.idx_get_weight(idx2_clean, pt),
            Nat.add(M.idx_get_weight(idx, pt), amt),
            cong(List<&2, M.WeightEntry>, Nat, idx2, idx2_clean, ix => M.idx_get_weight(ix, pt), ei2),
            Equal.trans(Nat,
              M.idx_get_weight(idx2_clean, pt),
              Nat.add(M.idx_get_weight(idx1_clean, pt), amt),
              Nat.add(M.idx_get_weight(idx, pt), amt),
              idx_get_set_eq(idx1_clean, pt, Nat.add(M.idx_get_weight(idx1_clean, pt), amt)),
              cong(Nat, Nat, M.idx_get_weight(idx1_clean, pt), M.idx_get_weight(idx, pt), x => Nat.add(x, amt),
                idx_get_set_ne(idx, pf, pt, Nat.sub(M.idx_get_weight(idx, pf), amt), hn2))))
          (r1, r2)))

law op_transfer_fs_p1:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +pf: Nat
  for +pt: Nat
  for hne_p: {Nat.is_eq(pf, pt) == False{} : Bool}
  for hbal: {Nat.is_le(amt, M.bal_get(bs, from)) == True{} : Bool}
  for haf: {M.pillar_is_active(ps, pf) == True{} : Bool}
  for hdf: {M.deleg_get(ds, from) == Some{pf} : Maybe<&2, Nat>}
  for hdt: {M.deleg_get(ds, to) == Some{pt} : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.full_scan_weight(M.CState{ps, ds, M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
     Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt))}, pf) ==
   Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}

def op_transfer_fs_p1(ps, ds, bs, from, to, amt, pf, pt, hne_p, hbal, haf, hdf, hdt, hnd):
  +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
  +bs2 = M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))
  %sym_t(M.pillar_is_active(ps, pf), haf) : {
    M.full_scan_weight_active(_, ds, bs2, pf) ==
    Nat.sub(M.full_scan_weight_active(_, ds, bs, pf), amt) : Nat}
  dup_k(Bool, M.delegs_no_dups(ds), True{},
    {M.sum_delegated_znn(ds, bs2, pf) == Nat.sub(M.sum_delegated_znn(ds, bs, pf), amt) : Nat}, hnd)(hnd1 => hnd2 =>
      e_c_to = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, to), Some{pf}), M.maybe_nat_eq(Some{pt}, Some{pf}), False{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, to), Some{pt}, m => M.maybe_nat_eq(m, Some{pf}), hdt),
        nat_eq_false_sym(pf, pt, hne_p))
      e_sum2 = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs2, pf),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, to), Some{pf}), amt, M.sum_delegated_znn(ds, bs1, pf)),
        M.sum_delegated_znn(ds, bs1, pf),
        sum_deleg_bal_credit(ds, bs1, to, amt, pf, hnd1),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, to), Some{pf}), False{},
          c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs1, pf)), e_c_to))
      e_c_from = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, from), Some{pf}), M.maybe_nat_eq(Some{pf}, Some{pf}), True{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, from), Some{pf}, m => M.maybe_nat_eq(m, Some{pf}), hdf),
        Arith.nat_eq_refl(pf))
      e_sum1 = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, pf),
        M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, from), Some{pf}), Nat.sub(M.sum_delegated_znn(ds, bs, pf), amt), M.sum_delegated_znn(ds, bs, pf)),
        Nat.sub(M.sum_delegated_znn(ds, bs, pf), amt),
        sum_deleg_bal_debit(ds, bs, from, amt, pf, hnd2, hbal),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, from), Some{pf}), True{},
          c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, pf), amt), M.sum_delegated_znn(ds, bs, pf)), e_c_from))
      Equal.trans(Nat, M.sum_delegated_znn(ds, bs2, pf), M.sum_delegated_znn(ds, bs1, pf),
        Nat.sub(M.sum_delegated_znn(ds, bs, pf), amt), e_sum2, e_sum1))

law op_transfer_fs_p2:
  for +ps: List<&2, M.PillarRec>
  for +ds: List<&2, M.DelegRec>
  for +bs: List<&2, M.BalRec>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +pf: Nat
  for +pt: Nat
  for hne_p: {Nat.is_eq(pf, pt) == False{} : Bool}
  for hbal: {Nat.is_le(amt, M.bal_get(bs, from)) == True{} : Bool}
  for hat: {M.pillar_is_active(ps, pt) == True{} : Bool}
  for hdf: {M.deleg_get(ds, from) == Some{pf} : Maybe<&2, Nat>}
  for hdt: {M.deleg_get(ds, to) == Some{pt} : Maybe<&2, Nat>}
  for hnd: {M.delegs_no_dups(ds) == True{} : Bool}
  {M.full_scan_weight(M.CState{ps, ds, M.bals_set(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to,
     Nat.add(M.bal_get(M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt)), to), amt))}, pt) ==
   Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}

def op_transfer_fs_p2(ps, ds, bs, from, to, amt, pf, pt, hne_p, hbal, hat, hdf, hdt, hnd):
  +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
  +bs2 = M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))
  %sym_t(M.pillar_is_active(ps, pt), hat) : {
    M.full_scan_weight_active(_, ds, bs2, pt) ==
    Nat.add(M.full_scan_weight_active(_, ds, bs, pt), amt) : Nat}
  dup_k(Bool, M.delegs_no_dups(ds), True{},
    {M.sum_delegated_znn(ds, bs2, pt) == Nat.add(M.sum_delegated_znn(ds, bs, pt), amt) : Nat}, hnd)(hnd1 => hnd2 =>
      e_c_to = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, to), Some{pt}), M.maybe_nat_eq(Some{pt}, Some{pt}), True{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, to), Some{pt}, m => M.maybe_nat_eq(m, Some{pt}), hdt),
        Arith.nat_eq_refl(pt))
      e_sum2 = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs2, pt),
        M.sum_add_if(M.maybe_nat_eq(M.deleg_get(ds, to), Some{pt}), amt, M.sum_delegated_znn(ds, bs1, pt)),
        Nat.add(amt, M.sum_delegated_znn(ds, bs1, pt)),
        sum_deleg_bal_credit(ds, bs1, to, amt, pt, hnd1),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, to), Some{pt}), True{},
          c => M.sum_add_if(c, amt, M.sum_delegated_znn(ds, bs1, pt)), e_c_to))
      e_c_from = Equal.trans(Bool, M.maybe_nat_eq(M.deleg_get(ds, from), Some{pt}), M.maybe_nat_eq(Some{pf}, Some{pt}), False{},
        cong(Maybe<&2, Nat>, Bool, M.deleg_get(ds, from), Some{pf}, m => M.maybe_nat_eq(m, Some{pt}), hdf),
        hne_p)
      e_sum1 = Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs1, pt),
        M.pick_nat(M.maybe_nat_eq(M.deleg_get(ds, from), Some{pt}), Nat.sub(M.sum_delegated_znn(ds, bs, pt), amt), M.sum_delegated_znn(ds, bs, pt)),
        M.sum_delegated_znn(ds, bs, pt),
        sum_deleg_bal_debit(ds, bs, from, amt, pt, hnd2, hbal),
        cong(Bool, Nat, M.maybe_nat_eq(M.deleg_get(ds, from), Some{pt}), False{},
          c => M.pick_nat(c, Nat.sub(M.sum_delegated_znn(ds, bs, pt), amt), M.sum_delegated_znn(ds, bs, pt)), e_c_from))
      Equal.trans(Nat,
        M.sum_delegated_znn(ds, bs2, pt),
        Nat.add(amt, M.sum_delegated_znn(ds, bs, pt)),
        Nat.add(M.sum_delegated_znn(ds, bs, pt), amt),
        Equal.trans(Nat,
          M.sum_delegated_znn(ds, bs2, pt),
          Nat.add(amt, M.sum_delegated_znn(ds, bs1, pt)),
          Nat.add(amt, M.sum_delegated_znn(ds, bs, pt)),
          e_sum2,
          cong(Nat, Nat, M.sum_delegated_znn(ds, bs1, pt), M.sum_delegated_znn(ds, bs, pt), x => Nat.add(amt, x), e_sum1)),
        Arith.add_comm(amt, M.sum_delegated_znn(ds, bs, pt))))

law op_transfer_go:
  for s: M.IdxSys
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for +pf: Nat
  for +pt: Nat
  for hne_a: {Nat.is_eq(from, to) == False{} : Bool}
  for hne_p: {Nat.is_eq(pf, pt) == False{} : Bool}
  for hbal: {Nat.is_le(amt, M.bal_get(M.cs_bals(M.sys_cs(s)), from)) == True{} : Bool}
  for haf: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), pf) == True{} : Bool}
  for hat: {M.pillar_is_active(M.cs_pillars(M.sys_cs(s)), pt) == True{} : Bool}
  for hdf: {M.deleg_get(M.cs_delegs(M.sys_cs(s)), from) == Some{pf} : Maybe<&2, Nat>}
  for hdt: {M.deleg_get(M.cs_delegs(M.sys_cs(s)), to) == Some{pt} : Maybe<&2, Nat>}
  {M.bal_get(M.cs_bals(M.sys_cs(M.apply_op(M.OpTransferZnn{from, to, amt}, s))), from) ==
   Nat.sub(M.bal_get(M.cs_bals(M.sys_cs(s)), from), amt) : Nat}
  & {M.bal_get(M.cs_bals(M.sys_cs(M.apply_op(M.OpTransferZnn{from, to, amt}, s))), to) ==
     Nat.add(M.bal_get(M.cs_bals(M.sys_cs(s)), to), amt) : Nat}
  & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpTransferZnn{from, to, amt}, s)), pf) ==
     Nat.sub(M.idx_get_weight(M.sys_idx(s), pf), amt) : Nat}
  & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpTransferZnn{from, to, amt}, s)), pt) ==
     Nat.add(M.idx_get_weight(M.sys_idx(s), pt), amt) : Nat}
  & ({M.delegs_no_dups(M.cs_delegs(M.sys_cs(s))) == True{} : Bool} ->
     ({M.full_scan_weight(M.sys_cs(M.apply_op(M.OpTransferZnn{from, to, amt}, s)), pf) ==
       Nat.sub(M.full_scan_weight(M.sys_cs(s), pf), amt) : Nat}
      & {M.full_scan_weight(M.sys_cs(M.apply_op(M.OpTransferZnn{from, to, amt}, s)), pt) ==
         Nat.add(M.full_scan_weight(M.sys_cs(s), pt), amt) : Nat}))

def op_transfer_go(s, from, to, amt, pf, pt, hne_a, hne_p, hbal, haf, hat, hdf, hdt):
  match s:
    case M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      +s0 = {M.Sys{M.CState{ps, ds, bs}, idx, hist} : M.IdxSys}
      +bs1 = M.bals_set(bs, from, Nat.sub(M.bal_get(bs, from), amt))
      +bs2 = M.bals_set(bs1, to, Nat.add(M.bal_get(bs1, to), amt))
      +idx2 = M.idx_on_credit_deleg(M.deleg_get(ds, to), ps, M.idx_on_debit_deleg(M.deleg_get(ds, from), ps, idx, amt), amt)
      dup_k(Bool, Nat.is_le(amt, M.bal_get(bs, from)), True{},
        {M.bal_get(M.cs_bals(M.sys_cs(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt))), from) ==
         Nat.sub(M.bal_get(bs, from), amt) : Nat}
        & {M.bal_get(M.cs_bals(M.sys_cs(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt))), to) ==
           Nat.add(M.bal_get(bs, to), amt) : Nat}
        & {M.idx_get_weight(M.sys_idx(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt)), pf) ==
           Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
        & {M.idx_get_weight(M.sys_idx(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt)), pt) ==
           Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
        & ({M.delegs_no_dups(ds) == True{} : Bool} ->
           ({M.full_scan_weight(M.sys_cs(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt)), pf) ==
             Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
            & {M.full_scan_weight(M.sys_cs(M.apply_transfer_step(Nat.is_le(amt, M.bal_get(bs, from)), s0, from, to, amt)), pt) ==
               Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), hbal)(hbal_step => hbal_fs =>
        %sym_t(Nat.is_le(amt, M.bal_get(bs, from)), hbal_step) :
          {M.bal_get(M.cs_bals(M.sys_cs(M.apply_transfer_step(_, s0, from, to, amt))), from) ==
           Nat.sub(M.bal_get(bs, from), amt) : Nat}
          & {M.bal_get(M.cs_bals(M.sys_cs(M.apply_transfer_step(_, s0, from, to, amt))), to) ==
             Nat.add(M.bal_get(bs, to), amt) : Nat}
          & {M.idx_get_weight(M.sys_idx(M.apply_transfer_step(_, s0, from, to, amt)), pf) ==
             Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
          & {M.idx_get_weight(M.sys_idx(M.apply_transfer_step(_, s0, from, to, amt)), pt) ==
             Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
          & ({M.delegs_no_dups(ds) == True{} : Bool} ->
             ({M.full_scan_weight(M.sys_cs(M.apply_transfer_step(_, s0, from, to, amt)), pf) ==
               Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
              & {M.full_scan_weight(M.sys_cs(M.apply_transfer_step(_, s0, from, to, amt)), pt) ==
                 Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}))
        dup_k(Bool, Nat.is_eq(pf, pt), False{},
          {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
          & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
          & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
          & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
          & ({M.delegs_no_dups(ds) == True{} : Bool} ->
             ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
              & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), hne_p)(hnp_i => hnp_f =>
          dup_k(Bool, M.pillar_is_active(ps, pf), True{},
            {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
            & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
            & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
            & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
            & ({M.delegs_no_dups(ds) == True{} : Bool} ->
               ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), haf)(haf_i => haf_f =>
            dup_k(Bool, M.pillar_is_active(ps, pt), True{},
              {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
              & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
              & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
              & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
              & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                 ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                  & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), hat)(hat_i => hat_f =>
              dup_k(Maybe<&2, Nat>, M.deleg_get(ds, from), Some{pf},
                {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
                & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
                & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
                & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
                & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                   ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                    & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), hdf)(hdf_i => hdf_f =>
                dup_k(Maybe<&2, Nat>, M.deleg_get(ds, to), Some{pt},
                  {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
                  & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
                  & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
                  & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
                  & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                     ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                      & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})), hdt)(hdt_i => hdt_f =>
                  pair_k(
                    {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat},
                    {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat},
                    {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
                    & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
                    & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
                    & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
                    & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                       ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                        & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})),
                    op_transfer_bals(bs, from, to, amt, hne_a),
                    rb1 => rb2 =>
                      pair_k(
                        {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat},
                        {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat},
                        {M.bal_get(bs2, from) == Nat.sub(M.bal_get(bs, from), amt) : Nat}
                        & {M.bal_get(bs2, to) == Nat.add(M.bal_get(bs, to), amt) : Nat}
                        & {M.idx_get_weight(idx2, pf) == Nat.sub(M.idx_get_weight(idx, pf), amt) : Nat}
                        & {M.idx_get_weight(idx2, pt) == Nat.add(M.idx_get_weight(idx, pt), amt) : Nat}
                        & ({M.delegs_no_dups(ds) == True{} : Bool} ->
                           ({M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                            & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat})),
                        op_transfer_idx(ps, ds, idx, from, to, amt, pf, pt, hnp_i, haf_i, hat_i, hdf_i, hdt_i),
                        ri1 => ri2 =>
                          (rb1,
                           (rb2,
                            (ri1,
                             (ri2,
                              hnd =>
                                dup_k(Bool, M.delegs_no_dups(ds), True{},
                                  {M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                                  & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}, hnd)(hnd1 => hnd2 =>
                                  dup_k(Bool, Nat.is_eq(pf, pt), False{},
                                    {M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                                    & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}, hnp_f)(hnp1 => hnp2 =>
                                    dup_k(Bool, Nat.is_le(amt, M.bal_get(bs, from)), True{},
                                      {M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                                      & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}, hbal_fs)(hb1 => hb2 =>
                                      dup_k(Maybe<&2, Nat>, M.deleg_get(ds, from), Some{pf},
                                        {M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                                        & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}, hdf_f)(hdf1 => hdf2 =>
                                        dup_k(Maybe<&2, Nat>, M.deleg_get(ds, to), Some{pt},
                                          {M.full_scan_weight(M.CState{ps, ds, bs2}, pf) == Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, pf), amt) : Nat}
                                          & {M.full_scan_weight(M.CState{ps, ds, bs2}, pt) == Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, pt), amt) : Nat}, hdt_f)(hdt1 => hdt2 =>
                                          (op_transfer_fs_p1(ps, ds, bs, from, to, amt, pf, pt, hnp1, hb1, haf_f, hdf1, hdt1, hnd1),
                                           op_transfer_fs_p2(ps, ds, bs, from, to, amt, pf, pt, hnp2, hb2, hat_f, hdf2, hdt2, hnd2)))))))))))))))))))

def Laws.full_scan_delegation_spec_sanity(ps, ds, bs, bk, to, p1, p2, stake, amt, s):
  (cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p1, stake, True{}), p1), True{},
     a => M.full_scan_weight_active(a, Nil{}, bs, p1),
     pillar_is_active_set_eq(ps, p1, stake, True{})),
   (cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p1, 0n, False{}), p1), False{},
      a => M.full_scan_weight_active(a, ds, bs, p1),
      pillar_is_active_set_eq(ps, p1, 0n, False{})),
    (hne =>
       cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p1, 0n, False{}), p2), M.pillar_is_active(ps, p2),
         a => M.full_scan_weight_active(a, ds, bs, p2),
         pillar_is_active_set_ne(ps, p1, p2, 0n, False{}, hne)),
     (hnd => ha1 => hd =>
        full_scan_fresh_deleg(ps, ds, bs, bk, p1, hnd, ha1, hd),
      (hnd => hne => ha1 => ha2 => hd =>
         dup_k(Bool, M.delegs_no_dups(ds), True{},
           {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) ==
            Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), M.bal_get(bs, bk)) : Nat}
           & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) ==
              Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), M.bal_get(bs, bk)) : Nat}, hnd)(hnd1 => hnd2 =>
           dup_k(Bool, Nat.is_eq(p1, p2), False{},
             {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) ==
              Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), M.bal_get(bs, bk)) : Nat}
             & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) ==
                Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), M.bal_get(bs, bk)) : Nat}, hne)(hne1 => hne2 =>
             dup_k(Maybe<&2, Nat>, M.deleg_get(ds, bk), Some{p1},
               {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p1) ==
                Nat.sub(M.full_scan_weight(M.CState{ps, ds, bs}, p1), M.bal_get(bs, bk)) : Nat}
               & {M.full_scan_weight(M.CState{ps, M.delegs_set(ds, bk, p2), bs}, p2) ==
                  Nat.add(M.full_scan_weight(M.CState{ps, ds, bs}, p2), M.bal_get(bs, bk)) : Nat}, hd)(hd1 => hd2 =>
               (full_scan_redeleg_p1(ps, ds, bs, bk, p1, p2, hnd1, hne1, ha1, hd1),
                full_scan_redeleg_p2(ps, ds, bs, bk, p1, p2, hnd2, hne2, ha2, hd2))))),
       (Equal.trans(Nat,
          M.idx_get_weight(M.idx_set(M.sys_idx(s), p1, Nat.add(M.idx_register_own_stake(stake), 0n)), p1),
          Nat.add(M.idx_register_own_stake(stake), 0n),
          0n,
          idx_get_set_eq(M.sys_idx(s), p1, Nat.add(M.idx_register_own_stake(stake), 0n)),
          {==}),
        (cong(Bool, Nat, M.pillar_is_active(M.pillars_set(ps, p1, stake, True{}), p1), True{},
           a => M.full_scan_weight_active(a, Nil{}, bs, p1),
           pillar_is_active_set_eq(ps, p1, stake, True{})),
         (op_revoke_idx_eq(s, p1),
          (hne => op_revoke_idx_ne(s, p1, p2, hne),
           (op_revoke_fs_eq(s, p1),
            (hne => op_revoke_fs_ne(s, p1, p2, hne),
             (ha1 => hd => op_fresh_deleg_go(s, bk, p1, ha1, hd),
              (hne => ha1 => ha2 => hd => op_redeleg_go(s, bk, p1, p2, hne, ha1, ha2, hd),
               hne_a => hne_p => hbal => haf => hat => hdf => hdt =>
                 op_transfer_go(s, bk, to, amt, p1, p2, hne_a, hne_p, hbal, haf, hat, hdf, hdt))))))))))))))

# Law 3: delegation_index_rollback_restores_exact_weights
law flat_op_preserves_hist:
  for +op: M.ChainOp
  for +s: M.IdxSys
  for hflat: {M.is_flat_op(op) == True{} : Bool}
  {M.sys_hist(M.apply_op(op, s)) == M.sys_hist(s) : List<&2, M.IdxSnap>}

def flat_op_preserves_hist(op, s, hflat):
  match op s:
    case M.OpRegister{_, _} M.Sys{M.CState{_, _, _}, _, _}:
      {==}
    case M.OpRevoke{_} M.Sys{M.CState{_, _, _}, _, _}:
      {==}
    case M.OpDelegate{_, _} M.Sys{M.CState{_, _, _}, _, _}:
      {==}
    case M.OpUndelegate{_} M.Sys{M.CState{_, _, _}, _, _}:
      {==}
    case M.OpCreditZnn{_, _} M.Sys{M.CState{_, _, _}, _, _}:
      {==}
    case M.OpTransferZnn{+from, +to, +amt} M.Sys{M.CState{+ps, +ds, +bs}, +idx, +hist}:
      transfer_hist_unchanged(Nat.is_le(amt, M.bal_get(bs, from)), ps, ds, bs, idx, hist, from, to, amt)
    case M.OpCommit{} M.Sys{+cs, +idx, +hist}:
      Arith.absurd({M.ISnap{cs, idx} <> hist == hist : List<&2, M.IdxSnap>}, Arith.bool_false_ne_true(hflat))
    case M.OpRollback{} M.Sys{+cs, +idx, +hist}:
      Arith.absurd({M.sys_hist(M.apply_rollback(cs, idx, hist)) == hist : List<&2, M.IdxSnap>}, Arith.bool_false_ne_true(hflat))

law flat_muts_preserves_hist:
  for muts: List<&2, M.ChainOp>
  for +s: M.IdxSys
  for hflat: {M.is_flat_muts(muts) == True{} : Bool}
  {M.sys_hist(M.run_ops(muts, s)) == M.sys_hist(s) : List<&2, M.IdxSnap>}

def flat_muts_preserves_hist(muts, s, hflat):
  match muts:
    case Nil{}:
      {==}
    case +op <> +rest:
      and_k(M.is_flat_op(op), M.is_flat_muts(rest),
        {M.sys_hist(M.run_ops(rest, M.apply_op(op, s))) == M.sys_hist(s) : List<&2, M.IdxSnap>}, hflat)(hop => hrest =>
          Equal.trans(List<&2, M.IdxSnap>,
            M.sys_hist(M.run_ops(rest, M.apply_op(op, s))),
            M.sys_hist(M.apply_op(op, s)),
            M.sys_hist(s),
            flat_muts_preserves_hist(rest, M.apply_op(op, s), hrest),
            flat_op_preserves_hist(op, s, hop)))

law rollback_restores_top_snap:
  for s1: M.IdxSys
  for +cs0: M.ChainState
  for +idx0: List<&2, M.WeightEntry>
  for +hist0: List<&2, M.IdxSnap>
  for +p: Nat
  for hh: {M.sys_hist(s1) == M.ISnap{cs0, idx0} <> hist0 : List<&2, M.IdxSnap>}
  {M.sys_cs(M.apply_op(M.OpRollback{}, s1)) == cs0 : M.ChainState}
  & {M.idx_get_weight(M.sys_idx(M.apply_op(M.OpRollback{}, s1)), p) == M.idx_get_weight(idx0, p) : Nat}
  & {M.sys_hist(M.apply_op(M.OpRollback{}, s1)) == hist0 : List<&2, M.IdxSnap>}

def rollback_restores_top_snap(s1, cs0, idx0, hist0, p, hh):
  match s1:
    case M.Sys{+cs1, +idx1, +hist1}:
      %Equal.sym(List<&2, M.IdxSnap>, hist1, M.ISnap{cs0, idx0} <> hist0, hh) :
        {M.sys_cs(M.apply_rollback(cs1, idx1, _)) == cs0 : M.ChainState}
        & {M.idx_get_weight(M.sys_idx(M.apply_rollback(cs1, idx1, _)), p) == M.idx_get_weight(idx0, p) : Nat}
        & {M.sys_hist(M.apply_rollback(cs1, idx1, _)) == hist0 : List<&2, M.IdxSnap>}
      ({==}, ({==}, {==}))

def Laws.delegation_index_rollback_restores_exact_weights(s, muts, p, hflat):
  match s:
    case M.Sys{+cs0, +idx0, +hist0}:
      +s_com = {M.Sys{cs0, idx0, M.ISnap{cs0, idx0} <> hist0} : M.IdxSys}
      rollback_restores_top_snap(M.run_ops(muts, s_com), cs0, idx0, hist0, p,
        flat_muts_preserves_hist(muts, s_com, hflat))

# =============================================================================
# Section 2: SortPDByWeight Strict Total Order & Sorting (Law 4)
# =============================================================================

law pd_before_irrefl:
  for +a: M.PillarDeleg
  {M.pd_before(a, a) == False{} : Bool}

def pd_before_irrefl(a):
  match a:
    case M.PD{+na, +wa}:
      %Equal.sym(Cmp, Nat.cmp(wa, wa), EQ{}, Arith.cmp_refl(wa)) : {
        Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, na))) == False{} : Bool}
      Arith.nat_lt_irrefl(na)

law pd_before_asym_step:
  for cw: Cmp
  for +na: Nat
  for +wa: Nat
  for +nb: Nat
  for +wb: Nat
  for hcw: {Nat.cmp(wa, wb) == cw : Cmp}
  for hab: {M.pd_before(M.PD{na, wa}, M.PD{nb, wb}) == True{} : Bool}
  {M.pd_before(M.PD{nb, wb}, M.PD{na, wa}) == False{} : Bool}

def pd_before_asym_step(cw, na, wa, nb, wb, hcw, hab):
  match cw:
    case GT{}:
      h_lt = cmp_flip_gt(wa, wb, hcw)
      %Equal.sym(Cmp, Nat.cmp(wb, wa), LT{}, h_lt) : {
        Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(nb, na))) == False{} : Bool}
      {==}
    case EQ{}:
      dup_k(Cmp, Nat.cmp(wa, wb), EQ{},
        {M.pd_before(M.PD{nb, wb}, M.PD{na, wa}) == False{} : Bool}, hcw)(hc1 => hc2 =>
          h_eq_rev = cmp_flip_eq(wa, wb, hc1)
          h_lt_ab = Equal.trans(Bool, M.sort_pd_tie_lt(na, nb),
            Bool.or(Cmp.is_gt(Nat.cmp(wa, wb)), Bool.and(Cmp.is_eq(Nat.cmp(wa, wb)), M.sort_pd_tie_lt(na, nb))),
            True{},
            Equal.sym(Bool,
              Bool.or(Cmp.is_gt(Nat.cmp(wa, wb)), Bool.and(Cmp.is_eq(Nat.cmp(wa, wb)), M.sort_pd_tie_lt(na, nb))),
              M.sort_pd_tie_lt(na, nb),
              cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hc2)),
            hab)
          %Equal.sym(Cmp, Nat.cmp(wb, wa), EQ{}, h_eq_rev) : {
            Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(nb, na))) == False{} : Bool}
          nat_lt_asym(na, nb, h_lt_ab))
    case LT{}:
      hf = Equal.trans(Bool, False{},
        Bool.or(Cmp.is_gt(Nat.cmp(wa, wb)), Bool.and(Cmp.is_eq(Nat.cmp(wa, wb)), M.sort_pd_tie_lt(na, nb))),
        True{},
        Equal.sym(Bool,
          Bool.or(Cmp.is_gt(Nat.cmp(wa, wb)), Bool.and(Cmp.is_eq(Nat.cmp(wa, wb)), M.sort_pd_tie_lt(na, nb))),
          False{},
          cong(Cmp, Bool, Nat.cmp(wa, wb), LT{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hcw)),
        hab)
      Arith.absurd({M.pd_before(M.PD{nb, wb}, M.PD{na, wa}) == False{} : Bool}, Arith.bool_false_ne_true(hf))

law pd_before_asym:
  for +a: M.PillarDeleg
  for +b: M.PillarDeleg
  for hab: {M.pd_before(a, b) == True{} : Bool}
  {M.pd_before(b, a) == False{} : Bool}

def pd_before_asym(a, b, hab):
  match a b:
    case M.PD{+na, +wa} M.PD{+nb, +wb}:
      pd_before_asym_step(Nat.cmp(wa, wb), na, wa, nb, wb, {==}, hab)

law cmp_gt_of_lt_rev:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(b, a) == True{} : Bool}
  {Nat.cmp(a, b) == GT{} : Cmp}

law cmp_lt_of_is_lt:
  for c: Cmp
  for h: {Cmp.is_lt(c) == True{} : Bool}
  {c == LT{} : Cmp}

def cmp_lt_of_is_lt(c, h):
  match c:
    case LT{}:
      {==}
    case EQ{}:
      Arith.absurd({EQ{} == LT{} : Cmp}, Arith.bool_false_ne_true(h))
    case GT{}:
      Arith.absurd({GT{} == LT{} : Cmp}, Arith.bool_false_ne_true(h))

def cmp_gt_of_lt_rev(a, b, h):
  cmp_flip_lt(b, a, cmp_lt_of_is_lt(Nat.cmp(b, a), h))

law pd_before_trans_step:
  for c1: Cmp
  for c2: Cmp
  for +na: Nat
  for +wa: Nat
  for +nb: Nat
  for +wb: Nat
  for +nc: Nat
  for +wc: Nat
  for hc1: {Nat.cmp(wa, wb) == c1 : Cmp}
  for hc2: {Nat.cmp(wb, wc) == c2 : Cmp}
  for hab: {M.pd_before(M.PD{na, wa}, M.PD{nb, wb}) == True{} : Bool}
  for hbc: {M.pd_before(M.PD{nb, wb}, M.PD{nc, wc}) == True{} : Bool}
  {M.pd_before(M.PD{na, wa}, M.PD{nc, wc}) == True{} : Bool}

def pd_before_trans_step(c1, c2, na, wa, nb, wb, nc, wc, hc1, hc2, hab, hbc):
  match c1 c2:
    case LT{} _:
      hf = Equal.trans(Bool, False{}, M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), True{},
        Equal.sym(Bool, M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), False{},
          cong(Cmp, Bool, Nat.cmp(wa, wb), LT{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hc1)),
        hab)
      Arith.absurd({M.pd_before(M.PD{na, wa}, M.PD{nc, wc}) == True{} : Bool}, Arith.bool_false_ne_true(hf))
    case _ LT{}:
      hf = Equal.trans(Bool, False{}, M.pd_before(M.PD{nb, wb}, M.PD{nc, wc}), True{},
        Equal.sym(Bool, M.pd_before(M.PD{nb, wb}, M.PD{nc, wc}), False{},
          cong(Cmp, Bool, Nat.cmp(wb, wc), LT{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(nb, nc))), hc2)),
        hbc)
      Arith.absurd({M.pd_before(M.PD{na, wa}, M.PD{nc, wc}) == True{} : Bool}, Arith.bool_false_ne_true(hf))
    case GT{} GT{}:
      h_wc_wb = cong(Cmp, Bool, Nat.cmp(wc, wb), LT{}, c => Cmp.is_lt(c), cmp_flip_gt(wb, wc, hc2))
      h_wb_wa = cong(Cmp, Bool, Nat.cmp(wb, wa), LT{}, c => Cmp.is_lt(c), cmp_flip_gt(wa, wb, hc1))
      h_gt_ac = cmp_gt_of_lt_rev(wa, wc, nat_lt_trans(wc, wb, wa, h_wc_wb, h_wb_wa))
      %Equal.sym(Cmp, Nat.cmp(wa, wc), GT{}, h_gt_ac) : {
        Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, nc))) == True{} : Bool}
      {==}
    case GT{} EQ{}:
      wb_wc = Arith.nat_eq_to_equal(wb, wc, cong(Cmp, Bool, Nat.cmp(wb, wc), EQ{}, c => Cmp.is_eq(c), hc2))
      h_gt_ac = Equal.trans(Cmp, Nat.cmp(wa, wc), Nat.cmp(wa, wb), GT{},
        cong(Nat, Cmp, wc, wb, y => Nat.cmp(wa, y), Equal.sym(Nat, wb, wc, wb_wc)), hc1)
      %Equal.sym(Cmp, Nat.cmp(wa, wc), GT{}, h_gt_ac) : {
        Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, nc))) == True{} : Bool}
      {==}
    case EQ{} GT{}:
      wa_wb = Arith.nat_eq_to_equal(wa, wb, cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{}, c => Cmp.is_eq(c), hc1))
      h_gt_ac = Equal.trans(Cmp, Nat.cmp(wa, wc), Nat.cmp(wb, wc), GT{},
        cong(Nat, Cmp, wa, wb, x => Nat.cmp(x, wc), wa_wb), hc2)
      %Equal.sym(Cmp, Nat.cmp(wa, wc), GT{}, h_gt_ac) : {
        Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, nc))) == True{} : Bool}
      {==}
    case EQ{} EQ{}:
      dup_k(Cmp, Nat.cmp(wa, wb), EQ{},
        {M.pd_before(M.PD{na, wa}, M.PD{nc, wc}) == True{} : Bool}, hc1)(hc1a => hc1b =>
          dup_k(Cmp, Nat.cmp(wb, wc), EQ{},
            {M.pd_before(M.PD{na, wa}, M.PD{nc, wc}) == True{} : Bool}, hc2)(hc2a => hc2b =>
              wa_wb = Arith.nat_eq_to_equal(wa, wb, cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{}, c => Cmp.is_eq(c), hc1a))
              h_eq_ac = Equal.trans(Cmp, Nat.cmp(wa, wc), Nat.cmp(wb, wc), EQ{},
                cong(Nat, Cmp, wa, wb, x => Nat.cmp(x, wc), wa_wb), hc2a)
              h_nab = Equal.trans(Bool, M.sort_pd_tie_lt(na, nb), M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), True{},
                Equal.sym(Bool, M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.sort_pd_tie_lt(na, nb),
                  cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hc1b)),
                hab)
              h_nbc = Equal.trans(Bool, M.sort_pd_tie_lt(nb, nc), M.pd_before(M.PD{nb, wb}, M.PD{nc, wc}), True{},
                Equal.sym(Bool, M.pd_before(M.PD{nb, wb}, M.PD{nc, wc}), M.sort_pd_tie_lt(nb, nc),
                  cong(Cmp, Bool, Nat.cmp(wb, wc), EQ{}, c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(nb, nc))), hc2b)),
                hbc)
              %Equal.sym(Cmp, Nat.cmp(wa, wc), EQ{}, h_eq_ac) : {
                Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, nc))) == True{} : Bool}
              nat_lt_trans(na, nb, nc, h_nab, h_nbc)))

law pd_before_trans:
  for +a: M.PillarDeleg
  for +b: M.PillarDeleg
  for +c: M.PillarDeleg
  for hab: {M.pd_before(a, b) == True{} : Bool}
  for hbc: {M.pd_before(b, c) == True{} : Bool}
  {M.pd_before(a, c) == True{} : Bool}

def pd_before_trans(a, b, c, hab, hbc):
  match a b c:
    case M.PD{+na, +wa} M.PD{+nb, +wb} M.PD{+nc, +wc}:
      pd_before_trans_step(Nat.cmp(wa, wb), Nat.cmp(wb, wc), na, wa, nb, wb, nc, wc, {==}, {==}, hab, hbc)

# SortPDByWeight length & sortedness lemmas
law pd_insert_len_step:
  for bf: Bool
  for x: M.PillarDeleg
  for y: M.PillarDeleg
  for +rest: List<&2, M.PillarDeleg>
  for ih: {List.length(&2, M.PillarDeleg, M.pd_insert(x, rest)) == 1n+List.length(&2, M.PillarDeleg, rest) : Nat}
  {List.length(&2, M.PillarDeleg, M.pd_insert_step(bf, x, y, M.pd_insert(x, rest), rest)) ==
   2n+List.length(&2, M.PillarDeleg, rest) : Nat}

def pd_insert_len_step(bf, x, y, rest, ih):
  match bf:
    case True{}:
      {==}
    case False{}:
      cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.pd_insert(x, rest)), 1n+List.length(&2, M.PillarDeleg, rest),
        k => 1n+k, ih)

law pd_insert_len:
  for +x: M.PillarDeleg
  for ys: List<&2, M.PillarDeleg>
  {List.length(&2, M.PillarDeleg, M.pd_insert(x, ys)) == 1n+List.length(&2, M.PillarDeleg, ys) : Nat}

def pd_insert_len(x, ys):
  match ys:
    case Nil{}:
      {==}
    case +y <> +rest:
      pd_insert_len_step(M.pd_before(x, y), x, y, rest, pd_insert_len(x, rest))

law pd_sorted_cons_insert_head:
  for bf: Bool
  for +x: M.PillarDeleg
  for +y: M.PillarDeleg
  for +z: M.PillarDeleg
  for +r2: List<&2, M.PillarDeleg>
  for hxy: {M.pd_before(x, y) == False{} : Bool}
  for hzy: {M.pd_before(z, y) == False{} : Bool}
  for h_ins: {M.pd_is_sorted(M.pd_insert_step(bf, x, z, M.pd_insert(x, r2), r2)) == True{} : Bool}
  {M.pd_is_sorted(y <> M.pd_insert_step(bf, x, z, M.pd_insert(x, r2), r2)) == True{} : Bool}

def pd_sorted_cons_insert_head(bf, x, y, z, r2, hxy, hzy, h_ins):
  match bf:
    case True{}:
      Arith.bool_and_intro(Bool.not(M.pd_before(x, y)), M.pd_is_sorted(x <> z <> r2),
        bool_not_false_intro(M.pd_before(x, y), hxy), h_ins)
    case False{}:
      Arith.bool_and_intro(Bool.not(M.pd_before(z, y)), M.pd_is_sorted(z <> M.pd_insert(x, r2)),
        bool_not_false_intro(M.pd_before(z, y), hzy), h_ins)

law pd_insert_sorted_step:
  for bf: Bool
  for +x: M.PillarDeleg
  for +y: M.PillarDeleg
  for rest: List<&2, M.PillarDeleg>
  for hbf: {M.pd_before(x, y) == bf : Bool}
  for hys: {M.pd_is_sorted(y <> rest) == True{} : Bool}
  for ih: ({M.pd_is_sorted(rest) == True{} : Bool} -> {M.pd_is_sorted(M.pd_insert(x, rest)) == True{} : Bool})
  {M.pd_is_sorted(M.pd_insert_step(bf, x, y, M.pd_insert(x, rest), rest)) == True{} : Bool}

def pd_insert_sorted_step(bf, x, y, rest, hbf, hys, ih):
  match bf rest:
    case True{} _:
      Arith.bool_and_intro(Bool.not(M.pd_before(y, x)), M.pd_is_sorted(y <> rest),
        bool_not_false_intro(M.pd_before(y, x), pd_before_asym(x, y, hbf)), hys)
    case False{} Nil{}:
      Arith.bool_and_intro(Bool.not(M.pd_before(x, y)), True{},
        bool_not_false_intro(M.pd_before(x, y), hbf), {==})
    case False{} +z <> +r2:
      and_k(Bool.not(M.pd_before(z, y)), M.pd_is_sorted(z <> r2),
        {M.pd_is_sorted(y <> M.pd_insert(x, z <> r2)) == True{} : Bool}, hys)(hzy_not => hzr =>
          pd_sorted_cons_insert_head(M.pd_before(x, z), x, y, z, r2, hbf,
            bool_not_true_eq_false(M.pd_before(z, y), hzy_not), ih(hzr)))

law pd_insert_sorted:
  for +x: M.PillarDeleg
  for ys: List<&2, M.PillarDeleg>
  for hys: {M.pd_is_sorted(ys) == True{} : Bool}
  {M.pd_is_sorted(M.pd_insert(x, ys)) == True{} : Bool}

def pd_insert_sorted(x, ys, hys):
  match ys:
    case Nil{}:
      {==}
    case +y <> +rest:
      pd_insert_sorted_step(M.pd_before(x, y), x, y, rest, {==}, hys, h => pd_insert_sorted(x, rest, h))

law sort_pd_len:
  for xs: List<&2, M.PillarDeleg>
  {List.length(&2, M.PillarDeleg, M.sort_pd_by_weight(xs)) == List.length(&2, M.PillarDeleg, xs) : Nat}

def sort_pd_len(xs):
  match xs:
    case Nil{}:
      {==}
    case +x <> +rest:
      Equal.trans(Nat,
        List.length(&2, M.PillarDeleg, M.pd_insert(x, M.sort_pd_by_weight(rest))),
        1n+List.length(&2, M.PillarDeleg, M.sort_pd_by_weight(rest)),
        1n+List.length(&2, M.PillarDeleg, rest),
        pd_insert_len(x, M.sort_pd_by_weight(rest)),
        cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.sort_pd_by_weight(rest)), List.length(&2, M.PillarDeleg, rest),
          k => 1n+k, sort_pd_len(rest)))

law sort_pd_sorted:
  for xs: List<&2, M.PillarDeleg>
  {M.pd_is_sorted(M.sort_pd_by_weight(xs)) == True{} : Bool}

def sort_pd_sorted(xs):
  match xs:
    case Nil{}:
      {==}
    case +x <> +rest:
      pd_insert_sorted(x, M.sort_pd_by_weight(rest), sort_pd_sorted(rest))

law pd_before_total_eq_step:
  for cn: Cmp
  for +na: Nat
  for +wa: Nat
  for +nb: Nat
  for +wb: Nat
  for hcw: {Nat.cmp(wa, wb) == EQ{} : Cmp}
  for hcn: {Nat.cmp(na, nb) == cn : Cmp}
  for hne_n: {Nat.is_eq(na, nb) == False{} : Bool}
  {Bool.or(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa})) == True{} : Bool}

def pd_before_total_eq_step(cn, na, wa, nb, wb, hcw, hcn, hne_n):
  match cn:
    case LT{}:
      h_lt = cong(Cmp, Bool, Nat.cmp(na, nb), LT{}, c => Cmp.is_lt(c), hcn)
      h_ab = Equal.trans(Bool,
        M.pd_before(M.PD{na, wa}, M.PD{nb, wb}),
        M.sort_pd_tie_lt(na, nb),
        True{},
        cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{},
          c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hcw),
        h_lt)
      bool_or_true_l(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa}), h_ab)
    case GT{}:
      h_eq_rev = cmp_flip_eq(wa, wb, hcw)
      h_lt_rev = cong(Cmp, Bool, Nat.cmp(nb, na), LT{}, c => Cmp.is_lt(c), cmp_flip_gt(na, nb, hcn))
      h_ba = Equal.trans(Bool,
        M.pd_before(M.PD{nb, wb}, M.PD{na, wa}),
        M.sort_pd_tie_lt(nb, na),
        True{},
        cong(Cmp, Bool, Nat.cmp(wb, wa), EQ{},
          c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(nb, na))), h_eq_rev),
        h_lt_rev)
      bool_or_true_r(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa}), h_ba)
    case EQ{}:
      h_eq_t = cong(Cmp, Bool, Nat.cmp(na, nb), EQ{}, c => Cmp.is_eq(c), hcn)
      hf = Equal.trans(Bool, True{}, Nat.is_eq(na, nb), False{}, sym_t(Nat.is_eq(na, nb), h_eq_t), hne_n)
      Arith.absurd(
        {Bool.or(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa})) == True{} : Bool},
        Arith.bool_true_ne_false(hf))

law pd_before_total_step:
  for cw: Cmp
  for +na: Nat
  for +wa: Nat
  for +nb: Nat
  for +wb: Nat
  for hcw: {Nat.cmp(wa, wb) == cw : Cmp}
  for hne: {M.pd_eq(M.PD{na, wa}, M.PD{nb, wb}) == False{} : Bool}
  {Bool.or(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa})) == True{} : Bool}

def pd_before_total_step(cw, na, wa, nb, wb, hcw, hne):
  match cw:
    case GT{}:
      h_ab = cong(Cmp, Bool, Nat.cmp(wa, wb), GT{},
        c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(na, nb))), hcw)
      bool_or_true_l(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa}), h_ab)
    case LT{}:
      h_gt_rev = cmp_flip_lt(wa, wb, hcw)
      h_ba = cong(Cmp, Bool, Nat.cmp(wb, wa), GT{},
        c => Bool.or(Cmp.is_gt(c), Bool.and(Cmp.is_eq(c), M.sort_pd_tie_lt(nb, na))), h_gt_rev)
      bool_or_true_r(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa}), h_ba)
    case EQ{}:
      dup_k(Cmp, Nat.cmp(wa, wb), EQ{},
        {Bool.or(M.pd_before(M.PD{na, wa}, M.PD{nb, wb}), M.pd_before(M.PD{nb, wb}, M.PD{na, wa})) == True{} : Bool}, hcw)(hc1 => hc2 =>
          h_weq = cong(Cmp, Bool, Nat.cmp(wa, wb), EQ{}, c => Cmp.is_eq(c), hc1)
          h_and_t = Equal.trans(Bool,
            Bool.and(Nat.is_eq(na, nb), True{}),
            Bool.and(Nat.is_eq(na, nb), Nat.is_eq(wa, wb)),
            False{},
            cong(Bool, Bool, True{}, Nat.is_eq(wa, wb), b => Bool.and(Nat.is_eq(na, nb), b), sym_t(Nat.is_eq(wa, wb), h_weq)),
            hne)
          hne_n = and_true_r_false(Nat.is_eq(na, nb), h_and_t)
          pd_before_total_eq_step(Nat.cmp(na, nb), na, wa, nb, wb, hc2, {==}, hne_n))

law pd_before_total:
  for +a: M.PillarDeleg
  for +b: M.PillarDeleg
  for hne: {M.pd_eq(a, b) == False{} : Bool}
  {Bool.or(M.pd_before(a, b), M.pd_before(b, a)) == True{} : Bool}

def pd_before_total(a, b, hne):
  match a b:
    case M.PD{+na, +wa} M.PD{+nb, +wb}:
      pd_before_total_step(Nat.cmp(wa, wb), na, wa, nb, wb, {==}, hne)

# Law 4: sort_pd_by_weight_spec
def Laws.sort_pd_by_weight_spec(a, b, c, wa, wb, na, nb, xs):
  (pd_before_irrefl(a),
   (hab => pd_before_asym(a, b, hab),
    (hab => hbc => pd_before_trans(a, b, c, hab, hbc),
     (hne => pd_before_total(a, b, hne),
      (hgt => bool_or_true_l(Nat.is_gt(wa, wb), Bool.and(Nat.is_eq(wa, wb), M.sort_pd_tie_lt(na, nb)), hgt),
       (hlt =>
          %Equal.sym(Cmp, Nat.cmp(wa, wa), EQ{}, Arith.cmp_refl(wa)) : {
            Bool.or(Cmp.is_gt(_), Bool.and(Cmp.is_eq(_), M.sort_pd_tie_lt(na, nb))) == True{} : Bool}
          hlt,
        (sort_pd_len(xs),
         sort_pd_sorted(xs))))))))

# =============================================================================
# Section 3: SelectProducers Partitioning & GroupB Preservation (Law 5)
# =============================================================================

law apply_perm_pd_len:
  for idxs: List<&2, Nat>
  for +xs: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  {List.length(&2, M.PillarDeleg, M.apply_perm_pd(idxs, xs, fb)) == List.length(&2, Nat, idxs) : Nat}

def apply_perm_pd_len(idxs, xs, fb):
  match idxs:
    case Nil{}:
      {==}
    case _ <> rest:
      cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.apply_perm_pd(rest, xs, fb)), List.length(&2, Nat, rest),
        k => 1n+k, apply_perm_pd_len(rest, xs, fb))

law select_branch_exact:
  for is_full: Bool
  for +top_k: Nat
  for +rand_k: Nat
  for +sorted: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for perm_a: List<&2, Nat>
  for perm_b: List<&2, Nat>
  for perm_shuf: List<&2, Nat>
  for hshuf: {List.length(&2, Nat, perm_shuf) == Nat.add(top_k, rand_k) : Nat}
  {M.sres_is_empty_err(M.select_producers_branch(is_full, top_k, rand_k, sorted, fb, perm_a, perm_b, perm_shuf)) == False{} : Bool}
  & {List.length(&2, M.PillarDeleg, M.sres_producers(M.select_producers_branch(is_full, top_k, rand_k, sorted, fb, perm_a, perm_b, perm_shuf))) ==
     Nat.add(top_k, rand_k) : Nat}

def select_branch_exact(is_full, top_k, rand_k, sorted, fb, perm_a, perm_b, perm_shuf, hshuf):
  match is_full:
    case True{}:
      +n_total = Nat.add(top_k, rand_k)
      +groupA = M.list_take_pd(n_total, sorted)
      groupB0 = M.list_drop_pd(n_total, sorted)
      +permA_elems = M.apply_perm_pd(perm_a, groupA, fb)
      picked_top = M.list_take_pd(top_k, permA_elems)
      unselected_top = M.list_drop_pd(top_k, permA_elems)
      +groupB = M.select_build_groupB(groupB0, unselected_top)
      picked_rand = M.list_take_pd(rand_k, M.apply_perm_pd(perm_b, groupB, fb))
      +combined = List.append(&2, M.PillarDeleg, picked_top, picked_rand)
      ({==},
       Equal.trans(Nat,
         List.length(&2, M.PillarDeleg, M.apply_perm_pd(perm_shuf, combined, fb)),
         List.length(&2, Nat, perm_shuf),
         n_total,
         apply_perm_pd_len(perm_shuf, combined, fb), hshuf))
    case False{}:
      +n_total = Nat.add(top_k, rand_k)
      +permed = M.apply_perm_pd(perm_a, sorted, fb)
      +filled = M.repeat_fill_pd(n_total, permed, fb)
      ({==},
       Equal.trans(Nat,
         List.length(&2, M.PillarDeleg, M.apply_perm_pd(perm_shuf, filled, fb)),
         List.length(&2, Nat, perm_shuf),
         n_total,
         apply_perm_pd_len(perm_shuf, filled, fb), hshuf))

law select_nonempty_exact:
  for +top_k: Nat
  for +rand_k: Nat
  for sorted: List<&2, M.PillarDeleg>
  for +n_pre: Nat
  for hlen: {List.length(&2, M.PillarDeleg, sorted) == 1n+n_pre : Nat}
  for perm_a: List<&2, Nat>
  for perm_b: List<&2, Nat>
  for perm_shuf: List<&2, Nat>
  for hshuf: {List.length(&2, Nat, perm_shuf) == Nat.add(top_k, rand_k) : Nat}
  {M.sres_is_empty_err(M.select_producers_nonempty(top_k, rand_k, sorted, perm_a, perm_b, perm_shuf)) == False{} : Bool}
  & {List.length(&2, M.PillarDeleg, M.sres_producers(M.select_producers_nonempty(top_k, rand_k, sorted, perm_a, perm_b, perm_shuf))) ==
     Nat.add(top_k, rand_k) : Nat}

def select_nonempty_exact(top_k, rand_k, sorted, n_pre, hlen, perm_a, perm_b, perm_shuf, hshuf):
  match sorted:
    case Nil{}:
      Arith.absurd(
        {True{} == False{} : Bool} & {0n == Nat.add(top_k, rand_k) : Nat},
        Arith.nat_zero_ne_succ(n_pre, hlen))
    case +hd <> +tl:
      +all_s = {hd <> tl : List<&2, M.PillarDeleg>}
      select_branch_exact(
        Nat.is_le(Nat.add(top_k, rand_k), List.length(&2, M.PillarDeleg, all_s)),
        top_k, rand_k, all_s, hd, perm_a, perm_b, perm_shuf, hshuf)

law list_take_pd_len:
  for n: Nat
  for xs: List<&2, M.PillarDeleg>
  for hle: {Nat.is_le(n, List.length(&2, M.PillarDeleg, xs)) == True{} : Bool}
  {List.length(&2, M.PillarDeleg, M.list_take_pd(n, xs)) == n : Nat}

def list_take_pd_len(n, xs, hle):
  match n xs:
    case 0n _:
      {==}
    case 1n+np Nil{}:
      Arith.absurd({0n == 1n+np : Nat}, Arith.bool_false_ne_true(hle))
    case 1n+np _ <> rest:
      cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.list_take_pd(np, rest)), np, k => 1n+k,
        list_take_pd_len(np, rest, hle))

law list_drop_pd_len:
  for n: Nat
  for xs: List<&2, M.PillarDeleg>
  {List.length(&2, M.PillarDeleg, M.list_drop_pd(n, xs)) == Nat.sub(List.length(&2, M.PillarDeleg, xs), n) : Nat}

def list_drop_pd_len(n, xs):
  match n xs:
    case 0n ys:
      Equal.sym(Nat, Nat.sub(List.length(&2, M.PillarDeleg, ys), 0n), List.length(&2, M.PillarDeleg, ys),
        Arith.sub_zero_r(List.length(&2, M.PillarDeleg, ys)))
    case 1n+_ Nil{}:
      {==}
    case 1n+np _ <> rest:
      list_drop_pd_len(np, rest)

law list_append_pd_len:
  for a: List<&2, M.PillarDeleg>
  for b: List<&2, M.PillarDeleg>
  {List.length(&2, M.PillarDeleg, List.append(&2, M.PillarDeleg, a, b)) ==
   Nat.add(List.length(&2, M.PillarDeleg, a), List.length(&2, M.PillarDeleg, b)) : Nat}

def list_append_pd_len(a, b):
  match a:
    case Nil{}:
      {==}
    case _ <> rest:
      cong(Nat, Nat,
        List.length(&2, M.PillarDeleg, List.append(&2, M.PillarDeleg, rest, b)),
        Nat.add(List.length(&2, M.PillarDeleg, rest), List.length(&2, M.PillarDeleg, b)),
        k => 1n+k, list_append_pd_len(rest, b))

law select_partition_conservation:
  for +top_k: Nat
  for +rand_k: Nat
  for +sorted: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for +perm_a: List<&2, Nat>
  for hlen_s: {Nat.is_le(Nat.add(top_k, rand_k), List.length(&2, M.PillarDeleg, sorted)) == True{} : Bool}
  for hlen_pa: {List.length(&2, Nat, perm_a) == Nat.add(top_k, rand_k) : Nat}
  {List.length(&2, M.PillarDeleg, M.list_take_pd(top_k, M.apply_perm_pd(perm_a, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb))) == top_k : Nat}
  & {List.length(&2, M.PillarDeleg,
       M.select_build_groupB(
         M.list_drop_pd(Nat.add(top_k, rand_k), sorted),
         M.list_drop_pd(top_k, M.apply_perm_pd(perm_a, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb)))) ==
     Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), Nat.add(top_k, rand_k)), rand_k) : Nat}

def select_partition_conservation(top_k, rand_k, sorted, fb, perm_a, hlen_s, hlen_pa):
  +n_total = Nat.add(top_k, rand_k)
  +groupA = M.list_take_pd(n_total, sorted)
  +groupB0 = M.list_drop_pd(n_total, sorted)
  +permA_elems = M.apply_perm_pd(perm_a, groupA, fb)
  e_pa_len = Equal.trans(Nat,
    List.length(&2, M.PillarDeleg, permA_elems),
    List.length(&2, Nat, perm_a),
    n_total,
    apply_perm_pd_len(perm_a, groupA, fb), hlen_pa)
  dup_k(Nat, List.length(&2, M.PillarDeleg, permA_elems), n_total,
    {List.length(&2, M.PillarDeleg, M.list_take_pd(top_k, permA_elems)) == top_k : Nat}
    & {List.length(&2, M.PillarDeleg, M.select_build_groupB(groupB0, M.list_drop_pd(top_k, permA_elems))) ==
       Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total), rand_k) : Nat}, e_pa_len)(ep1 => ep2 =>
      h_top_le = Equal.trans(Bool,
        Nat.is_le(top_k, List.length(&2, M.PillarDeleg, permA_elems)),
        Nat.is_le(top_k, n_total),
        True{},
        cong(Nat, Bool, List.length(&2, M.PillarDeleg, permA_elems), n_total, y => Nat.is_le(top_k, y), ep1),
        Arith.nat_le_add_r(top_k, rand_k))
      p1 = list_take_pd_len(top_k, permA_elems, h_top_le)
      +unselected = M.list_drop_pd(top_k, permA_elems)
      e_unsel_len = Equal.trans(Nat,
        List.length(&2, M.PillarDeleg, unselected),
        Nat.sub(List.length(&2, M.PillarDeleg, permA_elems), top_k),
        rand_k,
        list_drop_pd_len(top_k, permA_elems),
        Equal.trans(Nat,
          Nat.sub(List.length(&2, M.PillarDeleg, permA_elems), top_k),
          Nat.sub(n_total, top_k),
          rand_k,
          cong(Nat, Nat, List.length(&2, M.PillarDeleg, permA_elems), n_total, x => Nat.sub(x, top_k), ep2),
          Arith.add_sub_cancel_l(top_k, rand_k)))
      p2 = Equal.trans(Nat,
        List.length(&2, M.PillarDeleg, List.append(&2, M.PillarDeleg, groupB0, unselected)),
        Nat.add(List.length(&2, M.PillarDeleg, groupB0), List.length(&2, M.PillarDeleg, unselected)),
        Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total), rand_k),
        list_append_pd_len(groupB0, unselected),
        Equal.trans(Nat,
          Nat.add(List.length(&2, M.PillarDeleg, groupB0), List.length(&2, M.PillarDeleg, unselected)),
          Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total), List.length(&2, M.PillarDeleg, unselected)),
          Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total), rand_k),
          cong(Nat, Nat, List.length(&2, M.PillarDeleg, groupB0), Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total),
            x => Nat.add(x, List.length(&2, M.PillarDeleg, unselected)), list_drop_pd_len(n_total, sorted)),
          cong(Nat, Nat, List.length(&2, M.PillarDeleg, unselected), rand_k,
            y => Nat.add(Nat.sub(List.length(&2, M.PillarDeleg, sorted), n_total), y), e_unsel_len)))
      (p1, p2))

law pd_eq_refl:
  for x: M.PillarDeleg
  {M.pd_eq(x, x) == True{} : Bool}

def pd_eq_refl(x):
  match x:
    case M.PD{+n, +w}:
      Arith.bool_and_intro(Nat.is_eq(n, n), Nat.is_eq(w, w), Arith.nat_eq_refl(n), Arith.nat_eq_refl(w))

law pd_mem_cons_r:
  for x: M.PillarDeleg
  for xs: List<&2, M.PillarDeleg>
  for +target: M.PillarDeleg
  for h: {M.pd_mem(xs, target) == True{} : Bool}
  {M.pd_mem(x <> xs, target) == True{} : Bool}

def pd_mem_cons_r(x, xs, target, h):
  bool_or_true_r(M.pd_eq(x, target), M.pd_mem(xs, target), h)

law all_in_pd_cons_r:
  for xs: List<&2, M.PillarDeleg>
  for +y: M.PillarDeleg
  for +src: List<&2, M.PillarDeleg>
  for h: {M.all_in_pd(xs, src) == True{} : Bool}
  {M.all_in_pd(xs, y <> src) == True{} : Bool}

def all_in_pd_cons_r(xs, y, src, h):
  match xs:
    case Nil{}:
      {==}
    case +x <> +rest:
      and_k(M.pd_mem(src, x), M.all_in_pd(rest, src),
        {Bool.and(M.pd_mem(y <> src, x), M.all_in_pd(rest, y <> src)) == True{} : Bool}, h)(hx => hr =>
          Arith.bool_and_intro(M.pd_mem(y <> src, x), M.all_in_pd(rest, y <> src),
            pd_mem_cons_r(y, src, x, hx), all_in_pd_cons_r(rest, y, src, hr)))

law all_in_pd_refl:
  for xs: List<&2, M.PillarDeleg>
  {M.all_in_pd(xs, xs) == True{} : Bool}

def all_in_pd_refl(xs):
  match xs:
    case Nil{}:
      {==}
    case +x <> +rest:
      Arith.bool_and_intro(M.pd_mem(x <> rest, x), M.all_in_pd(rest, x <> rest),
        bool_or_true_l(M.pd_eq(x, x), M.pd_mem(rest, x), pd_eq_refl(x)),
        all_in_pd_cons_r(rest, x, rest, all_in_pd_refl(rest)))

law repeat_fill_step_props:
  for +rem: Nat
  for cur: List<&2, M.PillarDeleg>
  for +u: M.PillarDeleg
  for +urest: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for hcur: {M.all_in_pd(cur, u <> urest) == True{} : Bool}
  {List.length(&2, M.PillarDeleg, M.repeat_fill_step(rem, cur, u <> urest, fb)) == rem : Nat}
  & {M.all_in_pd(M.repeat_fill_step(rem, cur, u <> urest, fb), u <> urest) == True{} : Bool}

def repeat_fill_step_props(rem, cur, u, urest, fb, hcur):
  match rem cur:
    case 0n _:
      ({==}, {==})
    case 1n+rp Nil{}:
      h_ur = all_in_pd_cons_r(urest, u, urest, all_in_pd_refl(urest))
      pair_k(
        {List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, urest, u <> urest, fb)) == rp : Nat},
        {M.all_in_pd(M.repeat_fill_step(rp, urest, u <> urest, fb), u <> urest) == True{} : Bool},
        {1n+List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, urest, u <> urest, fb)) == 1n+rp : Nat}
        & {Bool.and(M.pd_mem(u <> urest, u), M.all_in_pd(M.repeat_fill_step(rp, urest, u <> urest, fb), u <> urest)) == True{} : Bool},
        repeat_fill_step_props(rp, urest, u, urest, fb, h_ur),
        ih_len => ih_in =>
          (cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, urest, u <> urest, fb)), rp, k => 1n+k, ih_len),
           Arith.bool_and_intro(M.pd_mem(u <> urest, u), M.all_in_pd(M.repeat_fill_step(rp, urest, u <> urest, fb), u <> urest),
             bool_or_true_l(M.pd_eq(u, u), M.pd_mem(urest, u), pd_eq_refl(u)), ih_in)))
    case 1n+rp +x <> +rest:
      and_k(M.pd_mem(u <> urest, x), M.all_in_pd(rest, u <> urest),
        {1n+List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, rest, u <> urest, fb)) == 1n+rp : Nat}
        & {Bool.and(M.pd_mem(u <> urest, x), M.all_in_pd(M.repeat_fill_step(rp, rest, u <> urest, fb), u <> urest)) == True{} : Bool},
        hcur)(hx => hr =>
          pair_k(
            {List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, rest, u <> urest, fb)) == rp : Nat},
            {M.all_in_pd(M.repeat_fill_step(rp, rest, u <> urest, fb), u <> urest) == True{} : Bool},
            {1n+List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, rest, u <> urest, fb)) == 1n+rp : Nat}
            & {Bool.and(M.pd_mem(u <> urest, x), M.all_in_pd(M.repeat_fill_step(rp, rest, u <> urest, fb), u <> urest)) == True{} : Bool},
            repeat_fill_step_props(rp, rest, u, urest, fb, hr),
            ih_len => ih_in =>
              (cong(Nat, Nat, List.length(&2, M.PillarDeleg, M.repeat_fill_step(rp, rest, u <> urest, fb)), rp, k => 1n+k, ih_len),
               Arith.bool_and_intro(M.pd_mem(u <> urest, x), M.all_in_pd(M.repeat_fill_step(rp, rest, u <> urest, fb), u <> urest), hx, ih_in))))

law apply_perm_pd_mem_step:
  for hit: Bool
  for +i: Nat
  for +rest: List<&2, Nat>
  for +xs: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for +idx: Nat
  for hhit: {Nat.is_eq(i, idx) == hit : Bool}
  for hmem: {Bool.or(hit, M.nat_mem(rest, idx)) == True{} : Bool}
  for ih: ({M.nat_mem(rest, idx) == True{} : Bool} -> {M.pd_mem(M.apply_perm_pd(rest, xs, fb), M.nth_pd(idx, xs, fb)) == True{} : Bool})
  {Bool.or(M.pd_eq(M.nth_pd(i, xs, fb), M.nth_pd(idx, xs, fb)),
     M.pd_mem(M.apply_perm_pd(rest, xs, fb), M.nth_pd(idx, xs, fb))) == True{} : Bool}

def apply_perm_pd_mem_step(hit, i, rest, xs, fb, idx, hhit, hmem, ih):
  match hit:
    case True{}:
      eq_i = Arith.nat_eq_to_equal(i, idx, hhit)
      h_peq = Equal.trans(Bool,
        M.pd_eq(M.nth_pd(i, xs, fb), M.nth_pd(idx, xs, fb)),
        M.pd_eq(M.nth_pd(idx, xs, fb), M.nth_pd(idx, xs, fb)),
        True{},
        cong(Nat, Bool, i, idx, k => M.pd_eq(M.nth_pd(k, xs, fb), M.nth_pd(idx, xs, fb)), eq_i),
        pd_eq_refl(M.nth_pd(idx, xs, fb)))
      bool_or_true_l(
        M.pd_eq(M.nth_pd(i, xs, fb), M.nth_pd(idx, xs, fb)),
        M.pd_mem(M.apply_perm_pd(rest, xs, fb), M.nth_pd(idx, xs, fb)),
        h_peq)
    case False{}:
      bool_or_true_r(
        M.pd_eq(M.nth_pd(i, xs, fb), M.nth_pd(idx, xs, fb)),
        M.pd_mem(M.apply_perm_pd(rest, xs, fb), M.nth_pd(idx, xs, fb)),
        ih(hmem))

law apply_perm_pd_mem:
  for idxs: List<&2, Nat>
  for +xs: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for +idx: Nat
  for hmem: {M.nat_mem(idxs, idx) == True{} : Bool}
  {M.pd_mem(M.apply_perm_pd(idxs, xs, fb), M.nth_pd(idx, xs, fb)) == True{} : Bool}

def apply_perm_pd_mem(idxs, xs, fb, idx, hmem):
  match idxs:
    case Nil{}:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hmem))
    case +i <> +rest:
      apply_perm_pd_mem_step(Nat.is_eq(i, idx), i, rest, xs, fb, idx, {==}, hmem,
        h => apply_perm_pd_mem(rest, xs, fb, idx, h))

law pd_mem_take_drop:
  for +k: Nat
  for +ys: List<&2, M.PillarDeleg>
  for +x: M.PillarDeleg
  for hmem: {M.pd_mem(ys, x) == True{} : Bool}
  for hnot: {M.pd_mem(M.list_take_pd(k, ys), x) == False{} : Bool}
  {M.pd_mem(M.list_drop_pd(k, ys), x) == True{} : Bool}

def pd_mem_take_drop(k, ys, x, hmem, hnot):
  match k ys:
    case 0n _:
      hmem
    case 1n+kp Nil{}:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hmem))
    case 1n+kp +y <> +rest:
      or_false_k(M.pd_eq(y, x), M.pd_mem(M.list_take_pd(kp, rest), x),
        {M.pd_mem(M.list_drop_pd(kp, rest), x) == True{} : Bool}, hnot)(h_eq_f => h_take_f =>
          h_rest = Equal.trans(Bool,
            M.pd_mem(rest, x),
            Bool.or(M.pd_eq(y, x), M.pd_mem(rest, x)),
            True{},
            cong(Bool, Bool, False{}, M.pd_eq(y, x), b => Bool.or(b, M.pd_mem(rest, x)), sym_f(M.pd_eq(y, x), h_eq_f)),
            hmem)
          pd_mem_take_drop(kp, rest, x, h_rest, h_take_f))

law pd_mem_append_r:
  for a: List<&2, M.PillarDeleg>
  for +b: List<&2, M.PillarDeleg>
  for +x: M.PillarDeleg
  for h: {M.pd_mem(b, x) == True{} : Bool}
  {M.pd_mem(List.append(&2, M.PillarDeleg, a, b), x) == True{} : Bool}

def pd_mem_append_r(a, b, x, h):
  match a:
    case Nil{}:
      h
    case y <> +rest:
      bool_or_true_r(M.pd_eq(y, x), M.pd_mem(List.append(&2, M.PillarDeleg, rest, b), x),
        pd_mem_append_r(rest, b, x, h))

law select_unselected_in_groupB:
  for +top_k: Nat
  for +rand_k: Nat
  for +sorted: List<&2, M.PillarDeleg>
  for +fb: M.PillarDeleg
  for +perm_a: List<&2, Nat>
  for +idx: Nat
  for hmem: {M.nat_mem(perm_a, idx) == True{} : Bool}
  for hnot: {M.pd_mem(
     M.list_take_pd(top_k, M.apply_perm_pd(perm_a, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb)),
     M.nth_pd(idx, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb)) == False{} : Bool}
  {M.pd_mem(
     M.select_build_groupB(
       M.list_drop_pd(Nat.add(top_k, rand_k), sorted),
       M.list_drop_pd(top_k, M.apply_perm_pd(perm_a, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb))),
     M.nth_pd(idx, M.list_take_pd(Nat.add(top_k, rand_k), sorted), fb)) == True{} : Bool}

def select_unselected_in_groupB(top_k, rand_k, sorted, fb, perm_a, idx, hmem, hnot):
  +n_total = Nat.add(top_k, rand_k)
  +groupA = M.list_take_pd(n_total, sorted)
  +groupB0 = M.list_drop_pd(n_total, sorted)
  +permA_elems = M.apply_perm_pd(perm_a, groupA, fb)
  +x = M.nth_pd(idx, groupA, fb)
  h_in_pa = apply_perm_pd_mem(perm_a, groupA, fb, idx, hmem)
  h_in_unsel = pd_mem_take_drop(top_k, permA_elems, x, h_in_pa, hnot)
  pd_mem_append_r(groupB0, M.list_drop_pd(top_k, permA_elems), x, h_in_unsel)

# Law 5: select_producers_spec
def Laws.select_producers_spec(top_k, rand_k, d, rest, sorted, fb, perm_a, perm_b, perm_shuf, groupB0, unselected, idx, target):
  ({==},
   (hshuf =>
      select_nonempty_exact(top_k, rand_k, M.sort_pd_by_weight(d <> rest),
        List.length(&2, M.PillarDeleg, rest), sort_pd_len(d <> rest),
        perm_a, perm_b, perm_shuf, hshuf),
    (hlen_s => hlen_pa =>
       select_partition_conservation(top_k, rand_k, sorted, fb, perm_a, hlen_s, hlen_pa),
     ({==},
      (hmem => hnot => select_unselected_in_groupB(top_k, rand_k, sorted, fb, perm_a, idx, hmem, hnot),
       repeat_fill_step_props(target, d <> rest, d, rest, fb, all_in_pd_refl(d <> rest)))))))

# =============================================================================
# Section 4: ProofTime, GetMomentumBeforeTime & On-Grid Slots (Laws 6-8)
# =============================================================================

# Law 6: proof_time_tick_0_1_uses_genesis_plus_1
def Laws.proof_time_tick_0_1_uses_genesis_plus_1(t0, dur, tp):
  ({==}, ({==}, {==}))

# Law 7: momentum_before_time_strictly_less
def maybe_ms_ts(x: Maybe<&2, M.MomStamp>) -> Nat:
  match x:
    case None{}:
      0n
    case Some{v}:
      M.ms_ts(v)

def maybe_ms_is_some(x: Maybe<&2, M.MomStamp>) -> Bool:
  match x:
    case None{}:
      False{}
    case Some{_}:
      True{}

law some_mstamp_inj:
  for a: M.MomStamp
  for b: M.MomStamp
  for e: {Some{a} == Some{b} : Maybe<&2, M.MomStamp>}
  {M.ms_ts(a) == M.ms_ts(b) : Nat}

def some_mstamp_inj(a, b, e):
  cong(Maybe<&2, M.MomStamp>, Nat, Some{a}, Some{b}, x => maybe_ms_ts(x), e)

law pick_higher_step_lt:
  for gt: Bool
  for +m: M.MomStamp
  for +c: M.MomStamp
  for +t: Nat
  for +out: M.MomStamp
  for hm: {Nat.is_lt(M.ms_ts(m), t) == True{} : Bool}
  for hc: {Nat.is_lt(M.ms_ts(c), t) == True{} : Bool}
  for heq: {M.pick_higher_step(gt, m, c) == Some{out} : Maybe<&2, M.MomStamp>}
  {Nat.is_lt(M.ms_ts(out), t) == True{} : Bool}

def pick_higher_step_lt(gt, m, c, t, out, hm, hc, heq):
  match gt:
    case True{}:
      e_ts = some_mstamp_inj(m, out, heq)
      Equal.trans(Bool, Nat.is_lt(M.ms_ts(out), t), Nat.is_lt(M.ms_ts(m), t), True{},
        cong(Nat, Bool, M.ms_ts(out), M.ms_ts(m), x => Nat.is_lt(x, t), Equal.sym(Nat, M.ms_ts(m), M.ms_ts(out), e_ts)), hm)
    case False{}:
      e_ts = some_mstamp_inj(c, out, heq)
      Equal.trans(Bool, Nat.is_lt(M.ms_ts(out), t), Nat.is_lt(M.ms_ts(c), t), True{},
        cong(Nat, Bool, M.ms_ts(out), M.ms_ts(c), x => Nat.is_lt(x, t), Equal.sym(Nat, M.ms_ts(c), M.ms_ts(out), e_ts)), hc)

law before_time_step_lt:
  for ok: Bool
  for +m: M.MomStamp
  for +best: Maybe<&2, M.MomStamp>
  for +t: Nat
  for +out: M.MomStamp
  for hok: {M.before_time_cmp(M.ms_ts(m), t) == ok : Bool}
  for hbest: (@+b: M.MomStamp -> {best == Some{b} : Maybe<&2, M.MomStamp>} -> {Nat.is_lt(M.ms_ts(b), t) == True{} : Bool})
  for heq: {M.before_time_step(ok, m, best) == Some{out} : Maybe<&2, M.MomStamp>}
  {Nat.is_lt(M.ms_ts(out), t) == True{} : Bool}

def before_time_step_lt(ok, m, best, t, out, hok, hbest, heq):
  match ok m best:
    case False{} _ _:
      hbest(out, heq)
    case True{} M.MStamp{hm, +tm, xm, pm} None{}:
      e_ts = some_mstamp_inj(M.MStamp{hm, tm, xm, pm}, out, heq)
      Equal.trans(Bool, Nat.is_lt(M.ms_ts(out), t), Nat.is_lt(tm, t), True{},
        cong(Nat, Bool, M.ms_ts(out), tm, x => Nat.is_lt(x, t), Equal.sym(Nat, tm, M.ms_ts(out), e_ts)), hok)
    case True{} M.MStamp{+hm, +tm, xm, pm} Some{+c}:
      pick_higher_step_lt(Nat.is_gt(hm, M.ms_height(c)), M.MStamp{hm, tm, xm, pm}, c, t, out,
        hok, hbest(c, {==}), heq)

law before_time_go_lt:
  for ms: List<&2, M.MomStamp>
  for +t: Nat
  for +best: Maybe<&2, M.MomStamp>
  for +out: M.MomStamp
  for hbest: (@+b: M.MomStamp -> {best == Some{b} : Maybe<&2, M.MomStamp>} -> {Nat.is_lt(M.ms_ts(b), t) == True{} : Bool})
  for heq: {M.get_momentum_before_time_go(ms, t, best) == Some{out} : Maybe<&2, M.MomStamp>}
  {Nat.is_lt(M.ms_ts(out), t) == True{} : Bool}

def before_time_go_lt(ms, t, best, out, hbest, heq):
  match ms:
    case Nil{}:
      hbest(out, heq)
    case M.MStamp{+h, +ts, +x, +p} <> rest:
      +m0 = {M.MStamp{h, ts, x, p} : M.MomStamp}
      before_time_go_lt(rest, t, M.before_time_step(M.before_time_cmp(ts, t), m0, best), out,
        b => hb => before_time_step_lt(M.before_time_cmp(ts, t), m0, best, t, b, {==}, hbest, hb),
        heq)

law none_ne_some_ts:
  for +m: M.MomStamp
  for +t: Nat
  for e: {None{} == Some{m} : Maybe<&2, M.MomStamp>}
  {Nat.is_lt(M.ms_ts(m), t) == True{} : Bool}

def none_ne_some_ts(m, t, e):
  hf = cong(Maybe<&2, M.MomStamp>, Bool, None{}, Some{m}, x => maybe_ms_is_some(x), e)
  Arith.absurd({Nat.is_lt(M.ms_ts(m), t) == True{} : Bool}, Arith.bool_false_ne_true(hf))

law before_time_go_all_ge:
  for ms: List<&2, M.MomStamp>
  for +t: Nat
  for +best: Maybe<&2, M.MomStamp>
  for hge: {M.all_ge_time(ms, t) == True{} : Bool}
  {M.get_momentum_before_time_go(ms, t, best) == best : Maybe<&2, M.MomStamp>}

def before_time_go_all_ge(ms, t, best, hge):
  match ms:
    case Nil{}:
      {==}
    case M.MStamp{h, +ts, x, p} <> +rest:
      and_k(Nat.is_le(t, ts), M.all_ge_time(rest, t),
        {M.get_momentum_before_time_go(rest, t, M.before_time_step(M.before_time_cmp(ts, t), M.MStamp{h, ts, x, p}, best)) == best : Maybe<&2, M.MomStamp>},
        hge)(hts => hrest =>
          hlt_f = Arith.nat_lt_false_of_le(ts, t, hts)
          %sym_f(Nat.is_lt(ts, t), hlt_f) : {
            M.get_momentum_before_time_go(rest, t, M.before_time_step(_, M.MStamp{h, ts, x, p}, best)) == best : Maybe<&2, M.MomStamp>}
          before_time_go_all_ge(rest, t, best, hrest))

def Laws.momentum_before_time_strictly_less(ms, t, m):
  (heq => before_time_go_lt(ms, t, None{}, m, b => hb => none_ne_some_ts(b, t, hb), heq),
   hge => before_time_go_all_ge(ms, t, None{}, hge))

# Law 8: slot_timestamp_must_be_on_grid
def Laws.slot_timestamp_must_be_on_grid(t0, sdp, node_count, producers, ts, producer, hok):
  +d = {1n+sdp : Nat}
  +off = Nat.sub(ts, t0)
  +ge_t0 = Nat.is_le(t0, ts)
  +on_grid = M.slot_on_grid_check(Nat.mod(off, d))
  +slot_idx = Nat.mod(Nat.div(off, d), node_count)
  +prod_ok = M.maybe_nat_eq(M.nth_nat_opt(slot_idx, producers), Some{producer})
  and_k(ge_t0, Bool.and(on_grid, prod_ok),
    {Nat.is_le(t0, ts) == True{} : Bool} & {Nat.mod(off, d) == 0n : Nat}, hok)(hge => hr =>
      hrem_eq = Arith.bool_and_elim_l(on_grid, prod_ok, hr)
      (hge, Arith.nat_eq_to_equal(Nat.mod(off, d), 0n, hrem_eq)))

# =============================================================================
# Section 5: PeriodPoints, CompoundPoints & Reorg Invalidation (Laws 9-13)
# =============================================================================

# Law 9: period_point_hash_chain_contiguous
law build_pp_fact:
  for +end_h: Nat
  for bs: List<&2, M.MomStamp>
  for exp_n: Nat
  for w: Nat
  {M.pt_fact(M.build_period_point(end_h, bs, exp_n, w)) == List.length(&2, M.MomStamp, bs) : Nat}

def build_pp_fact(end_h, bs, exp_n, w):
  match bs:
    case Nil{}:
      {==}
    case M.MStamp{_, _, _, _} <> _:
      {==}

law build_pp_np:
  for +end_h: Nat
  for bs: List<&2, M.MomStamp>
  for exp_n: Nat
  for w: Nat
  {M.pt_num_present(M.build_period_point(end_h, bs, exp_n, w)) == 1n : Nat}

def build_pp_np(end_h, bs, exp_n, w):
  match bs:
    case Nil{}:
      {==}
    case M.MStamp{_, _, _, _} <> _:
      {==}

def Laws.period_point_hash_chain_contiguous(end_h, bs, exp_n, w, h1, ts1, hash1, ph1, rest):
  (build_pp_fact(end_h, bs, exp_n, w), (build_pp_np(end_h, bs, exp_n, w), ({==}, {==})))

# Law 10: compound_point_left_append_associative
def Laws.compound_point_left_append_associative(a, b, c, hab, hbc):
  match a b c:
    case M.Pt{+p1, +e1, +ex1, +f1, +w1, +n1} M.Pt{+p2, +e2, +ex2, +f2, +w2, +n2} M.Pt{+p3, +e3, +ex3, +f3, +w3, +n3}:
      dup_k(Bool, Nat.is_eq(e1, p2), True{},
        {M.compound_bind_r(M.compound_combine(M.Pt{p1, e1, ex1, f1, w1, n1}, M.Pt{p2, e2, ex2, f2, w2, n2}), M.Pt{p3, e3, ex3, f3, w3, n3}) ==
         M.compound_bind_l(M.Pt{p1, e1, ex1, f1, w1, n1}, M.compound_combine(M.Pt{p2, e2, ex2, f2, w2, n2}, M.Pt{p3, e3, ex3, f3, w3, n3}))
         : Maybe<&2, M.Point>}, hab)(hab1 => hab2 =>
          %sym_t(Nat.is_eq(e1, p2), hab1) : {
            M.compound_bind_r(M.compound_combine_step(_, M.Pt{p1, e1, ex1, f1, w1, n1}, M.Pt{p2, e2, ex2, f2, w2, n2}), M.Pt{p3, e3, ex3, f3, w3, n3}) ==
            M.compound_bind_l(M.Pt{p1, e1, ex1, f1, w1, n1}, M.compound_combine_step(Nat.is_eq(e2, p3), M.Pt{p2, e2, ex2, f2, w2, n2}, M.Pt{p3, e3, ex3, f3, w3, n3}))
            : Maybe<&2, M.Point>}
          %sym_t(Nat.is_eq(e2, p3), hbc) : {
            M.compound_combine_step(_, M.Pt{p1, e2, Nat.add(ex1, ex2), Nat.add(f1, f2), Nat.add(w1, w2), Nat.add(n1, n2)}, M.Pt{p3, e3, ex3, f3, w3, n3}) ==
            M.compound_bind_l(M.Pt{p1, e1, ex1, f1, w1, n1}, M.compound_combine_step(_, M.Pt{p2, e2, ex2, f2, w2, n2}, M.Pt{p3, e3, ex3, f3, w3, n3}))
            : Maybe<&2, M.Point>}
          %sym_t(Nat.is_eq(e1, p2), hab2) : {
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(n1, n2), n3)}} ==
            M.compound_combine_step(_, M.Pt{p1, e1, ex1, f1, w1, n1}, M.Pt{p2, e3, Nat.add(ex2, ex3), Nat.add(f2, f3), Nat.add(w2, w3), Nat.add(n2, n3)})
            : Maybe<&2, M.Point>}
          e_ex = Arith.add_assoc(ex1, ex2, ex3)
          e_f = Arith.add_assoc(f1, f2, f3)
          e_w = Arith.add_assoc(w1, w2, w3)
          e_n = Arith.add_assoc(n1, n2, n3)
          %e_ex : {
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(n1, n2), n3)}} ==
            Some{M.Pt{p1, e3, _, Nat.add(f1, Nat.add(f2, f3)), Nat.add(w1, Nat.add(w2, w3)), Nat.add(n1, Nat.add(n2, n3))}} : Maybe<&2, M.Point>}
          %e_f : {
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(n1, n2), n3)}} ==
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), _, Nat.add(w1, Nat.add(w2, w3)), Nat.add(n1, Nat.add(n2, n3))}} : Maybe<&2, M.Point>}
          %e_w : {
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(n1, n2), n3)}} ==
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), _, Nat.add(n1, Nat.add(n2, n3))}} : Maybe<&2, M.Point>}
          %e_n : {
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(n1, n2), n3)}} ==
            Some{M.Pt{p1, e3, Nat.add(Nat.add(ex1, ex2), ex3), Nat.add(Nat.add(f1, f2), f3), Nat.add(Nat.add(w1, w2), w3), _}} : Maybe<&2, M.Point>}
          {==})

# Law 11: compound_point_unfinished_not_cached_to_db
def Laws.compound_point_unfinished_not_cached_to_db(frontier_ts, end_ts, cache, k, pt, hlt):
  hf = Arith.nat_le_false_of_lt(frontier_ts, end_ts, hlt)
  dup_k(Bool, M.should_cache_point(frontier_ts, end_ts), False{},
    {M.should_cache_point(frontier_ts, end_ts) == False{} : Bool}
    & {M.maybe_cache_point(frontier_ts, end_ts, cache, k, pt) == cache : List<&2, M.PointCacheEntry>}, hf)(h1 => h2 =>
      (h1,
       cong(Bool, List<&2, M.PointCacheEntry>, M.should_cache_point(frontier_ts, end_ts), False{},
         b => M.cache_put_if(b, cache, k, pt), h2)))

# Law 12: compound_point_trunc_averages_weights
def Laws.compound_point_trunc_averages_weights(w_sum, npp, max_ticks):
  ({==}, div_floor_bounds(w_sum, npp))

law sub_sub_eq_of_le:
  for +f: Nat
  for +k: Nat
  for hle: {Nat.is_le(k, f) == True{} : Bool}
  {Nat.sub(f, Nat.sub(f, k)) == k : Nat}

def sub_sub_eq_of_le(f, k, hle):
  Equal.trans(Nat,
    Nat.sub(f, Nat.sub(f, k)),
    Nat.sub(Nat.add(k, Nat.sub(f, k)), Nat.sub(f, k)),
    k,
    cong(Nat, Nat, f, Nat.add(k, Nat.sub(f, k)), x => Nat.sub(x, Nat.sub(f, k)),
      Equal.sym(Nat, Nat.add(k, Nat.sub(f, k)), f, Arith.nat_le_add_sub(f, k, hle))),
    Arith.add_sub_cancel_r(k, Nat.sub(f, k)))

law nat_min_zero_r:
  for +a: Nat
  {M.nat_min(a, 0n) == 0n : Nat}

def nat_min_zero_r(a):
  match a:
    case 0n:
      {==}
    case 1n+_:
      {==}

# Law 13: reorg_invalidates_mismatched_end_hash (reorg invalidation + FinalityWatermark clamp)
def Laws.reorg_invalidates_mismatched_end_hash(finished, db_pt, canon_end, fresh_pt, max_reorg, frontier, finalized):
  +rem = Nat.sub(frontier, finalized)
  p1 = nat_min_le_l(max_reorg, rem)
  p2 = nat_min_le_r(max_reorg, rem)
  p4 = Equal.trans(Nat,
    M.effective_max_reorg(max_reorg, frontier, frontier),
    M.nat_min(max_reorg, 0n),
    0n,
    cong(Nat, Nat, Nat.sub(frontier, frontier), 0n, x => M.nat_min(max_reorg, x), Arith.sub_self(frontier)),
    nat_min_zero_r(max_reorg))
  (hne =>
     hf = bool_and_false_r(finished, M.db_end_hash_matches(M.pt_end(db_pt), canon_end), hne)
     dup_k(Bool, M.db_point_valid(finished, M.pt_end(db_pt), canon_end), False{},
       {M.db_point_valid(finished, M.pt_end(db_pt), canon_end) == False{} : Bool}
       & {M.resolve_cached_point(finished, db_pt, canon_end, fresh_pt) == fresh_pt : M.Point}, hf)(h1 => h2 =>
         (h1,
          cong(Bool, M.Point, M.db_point_valid(finished, M.pt_end(db_pt), canon_end), False{},
            b => M.resolve_point_step(b, db_pt, fresh_pt), h2))),
   (p1,
    (p2,
     (hle =>
        Equal.trans(Bool,
          Nat.is_le(finalized, Nat.sub(frontier, M.effective_max_reorg(max_reorg, frontier, finalized))),
          Nat.is_le(Nat.sub(frontier, rem), Nat.sub(frontier, M.effective_max_reorg(max_reorg, frontier, finalized))),
          True{},
          cong(Nat, Bool, finalized, Nat.sub(frontier, rem),
            x => Nat.is_le(x, Nat.sub(frontier, M.effective_max_reorg(max_reorg, frontier, finalized))),
            Equal.sym(Nat, Nat.sub(frontier, rem), finalized, sub_sub_eq_of_le(frontier, finalized, hle))),
          nat_sub_antitone_r(frontier, M.effective_max_reorg(max_reorg, frontier, finalized), rem,
            nat_min_le_r(max_reorg, rem))),
      (p4,
       (hle_c =>
          cong(Bool, Nat, Nat.is_le(max_reorg, rem), True{},
            b => M.nat_min_step(b, max_reorg, rem), hle_c),
        hgt_c =>
          cong(Bool, Nat, Nat.is_le(max_reorg, rem), False{},
            b => M.nat_min_step(b, max_reorg, rem), hgt_c)))))))
