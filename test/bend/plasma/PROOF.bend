import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 24 Phase 2 laws in test/bend/plasma/LAWS.bend.
# Pure constructive Bend 2.0.40 proofs with strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators & Total Nat/Int/Order/Div Lemmas
# =============================================================================

law dup_k:
  for -A: Type
  for -a: A
  for -b: A
  for -R: Type
  for e: {a == b : A}
  ({a == b : A} -> {a == b : A} -> R) -> R

def dup_k(A, a, b, R, e):
  %e : ({a == _ : A} -> {a == _ : A} -> R) -> R
  k => k({==}, {==})

law and_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.and(a, b) == True{} : Bool}
  ({a == True{} : Bool} -> {b == True{} : Bool} -> R) -> R

def and_k(a, b, R, h):
  match a:
    case True{}:
      k => k({==}, h)
    case False{}:
      Arith.absurd(({False{} == True{} : Bool} -> {b == True{} : Bool} -> R) -> R, Arith.bool_false_ne_true(h))

law or_false_k:
  for a: Bool
  for b: Bool
  for -R: Type
  for h: {Bool.or(a, b) == False{} : Bool}
  ({a == False{} : Bool} -> {b == False{} : Bool} -> R) -> R

def or_false_k(a, b, R, h):
  match a:
    case True{}:
      Arith.absurd(({True{} == False{} : Bool} -> {b == False{} : Bool} -> R) -> R, Arith.bool_true_ne_false(h))
    case False{}:
      k => k({==}, h)

def sym_t(-a: Bool, e: {a == True{} : Bool}) -> {True{} == a : Bool}:
  Equal.sym(Bool, a, True{}, e)

def sym_f(-a: Bool, e: {a == False{} : Bool}) -> {False{} == a : Bool}:
  Equal.sym(Bool, a, False{}, e)

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

law bool_or_false_intro:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  for hb: {b == False{} : Bool}
  {Bool.or(a, b) == False{} : Bool}

def bool_or_false_intro(a, b, ha, hb):
  match a:
    case True{}:
      Arith.absurd({Bool.or(True{}, b) == False{} : Bool}, Arith.bool_true_ne_false(ha))
    case False{}:
      hb

law bool_not_true_eq_false:
  for a: Bool
  for h: {Bool.not(a) == True{} : Bool}
  {a == False{} : Bool}

def bool_not_true_eq_false(a, h):
  match a:
    case True{}:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(h))
    case False{}:
      {==}

law bool_not_false_intro:
  for a: Bool
  for h: {a == False{} : Bool}
  {Bool.not(a) == True{} : Bool}

def bool_not_false_intro(a, h):
  match a:
    case True{}:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_true_ne_false(h))
    case False{}:
      {==}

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

law nat_lt_trans:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for h1: {Nat.is_lt(a, b) == True{} : Bool}
  for h2: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_lt_trans(a, b, c, h1, h2):
  Arith.nat_lt_trans_le(a, b, c, h1, Arith.nat_lt_implies_le(b, c, h2))

law nat_eq_false_of_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_eq(a, b) == False{} : Bool}

def nat_eq_false_of_lt(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_eq_false_of_lt(ap, bp, h)

law nat_eq_false_of_gt:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(b, a) == True{} : Bool}
  {Nat.is_eq(a, b) == False{} : Bool}

def nat_eq_false_of_gt(a, b, h):
  Equal.trans(Bool, Nat.is_eq(a, b), Nat.is_eq(b, a), False{},
    nat_eq_sym(a, b), nat_eq_false_of_lt(b, a, h))

def nat_lt_zero_absurd(a: Nat, h: {Nat.is_lt(a, 0n) == True{} : Bool}) -> Empty:
  match a:
    case 0n:
      Arith.bool_false_ne_true(h)
    case 1n+_:
      Arith.bool_false_ne_true(h)

# Min / Max lemmas
law nat_min_le_l_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(M.nat_min_step(le, a, b), a) == True{} : Bool}

def nat_min_le_l_step(le, a, b, hle):
  match le:
    case True{}:
      Arith.nat_le_refl(a)
    case False{}:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, hle))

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
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(M.nat_min_step(le, a, b), b) == True{} : Bool}

def nat_min_le_r_step(le, a, b, hle):
  match le:
    case True{}:
      hle
    case False{}:
      Arith.nat_le_refl(b)

law nat_min_le_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), b) == True{} : Bool}

def nat_min_le_r(a, b):
  nat_min_le_r_step(Nat.is_le(a, b), a, b, {==})

law nat_min_eq_r_of_le_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  for hba: {Nat.is_le(b, a) == True{} : Bool}
  {M.nat_min_step(le, a, b) == b : Nat}

law nat_le_antisym:
  for a: Nat
  for b: Nat
  for h1: {Nat.is_le(a, b) == True{} : Bool}
  for h2: {Nat.is_le(b, a) == True{} : Bool}
  {a == b : Nat}

def nat_le_antisym(a, b, h1, h2):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      Arith.absurd({0n == 1n+bp : Nat}, Arith.bool_false_ne_true(h2))
    case 1n+ap 0n:
      Arith.absurd({1n+ap == 0n : Nat}, Arith.bool_false_ne_true(h1))
    case 1n+ap 1n+bp:
      cong(Nat, Nat, ap, bp, x => 1n+x, nat_le_antisym(ap, bp, h1, h2))

def nat_min_eq_r_of_le_step(le, a, b, hle, hba):
  match le:
    case True{}:
      nat_le_antisym(a, b, hle, hba)
    case False{}:
      {==}

law nat_min_eq_r_of_le:
  for +a: Nat
  for +b: Nat
  for hba: {Nat.is_le(b, a) == True{} : Bool}
  {M.nat_min(a, b) == b : Nat}

def nat_min_eq_r_of_le(a, b, hba):
  nat_min_eq_r_of_le_step(Nat.is_le(a, b), a, b, {==}, hba)

law nat_min_glb_step:
  for le: Bool
  for +x: Nat
  for +a: Nat
  for +b: Nat
  for ha: {Nat.is_le(x, a) == True{} : Bool}
  for hb: {Nat.is_le(x, b) == True{} : Bool}
  {Nat.is_le(x, M.nat_min_step(le, a, b)) == True{} : Bool}

def nat_min_glb_step(le, x, a, b, ha, hb):
  match le:
    case True{}:
      ha
    case False{}:
      hb

law nat_min_glb:
  for +x: Nat
  for +a: Nat
  for +b: Nat
  for ha: {Nat.is_le(x, a) == True{} : Bool}
  for hb: {Nat.is_le(x, b) == True{} : Bool}
  {Nat.is_le(x, M.nat_min(a, b)) == True{} : Bool}

def nat_min_glb(x, a, b, ha, hb):
  nat_min_glb_step(Nat.is_le(a, b), x, a, b, ha, hb)

law nat_min_mono:
  for +a1: Nat
  for +a2: Nat
  for +b1: Nat
  for +b2: Nat
  for ha: {Nat.is_le(a1, a2) == True{} : Bool}
  for hb: {Nat.is_le(b1, b2) == True{} : Bool}
  {Nat.is_le(M.nat_min(a1, b1), M.nat_min(a2, b2)) == True{} : Bool}

def nat_min_mono(a1, a2, b1, b2, ha, hb):
  nat_min_glb(M.nat_min(a1, b1), a2, b2,
    Arith.nat_le_trans(M.nat_min(a1, b1), a1, a2, nat_min_le_l(a1, b1), ha),
    Arith.nat_le_trans(M.nat_min(a1, b1), b1, b2, nat_min_le_r(a1, b1), hb))

law nat_max_ge_l_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(a, M.nat_max_step(le, a, b)) == True{} : Bool}

def nat_max_ge_l_step(le, a, b, hle):
  match le:
    case True{}:
      hle
    case False{}:
      Arith.nat_le_refl(a)

law nat_max_ge_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(a, M.nat_max(a, b)) == True{} : Bool}

def nat_max_ge_l(a, b):
  nat_max_ge_l_step(Nat.is_le(a, b), a, b, {==})

law nat_max_ge_r_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(b, M.nat_max_step(le, a, b)) == True{} : Bool}

def nat_max_ge_r_step(le, a, b, hle):
  match le:
    case True{}:
      Arith.nat_le_refl(b)
    case False{}:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, hle))

law nat_max_ge_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(b, M.nat_max(a, b)) == True{} : Bool}

def nat_max_ge_r(a, b):
  nat_max_ge_r_step(Nat.is_le(a, b), a, b, {==})

law nat_max_lub_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for +x: Nat
  for ha: {Nat.is_le(a, x) == True{} : Bool}
  for hb: {Nat.is_le(b, x) == True{} : Bool}
  {Nat.is_le(M.nat_max_step(le, a, b), x) == True{} : Bool}

def nat_max_lub_step(le, a, b, x, ha, hb):
  match le:
    case True{}:
      hb
    case False{}:
      ha

law nat_max_lub:
  for +a: Nat
  for +b: Nat
  for +x: Nat
  for ha: {Nat.is_le(a, x) == True{} : Bool}
  for hb: {Nat.is_le(b, x) == True{} : Bool}
  {Nat.is_le(M.nat_max(a, b), x) == True{} : Bool}

def nat_max_lub(a, b, x, ha, hb):
  nat_max_lub_step(Nat.is_le(a, b), a, b, x, ha, hb)

law nat_max_lt_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for +x: Nat
  for ha: {Nat.is_lt(a, x) == True{} : Bool}
  for hb: {Nat.is_lt(b, x) == True{} : Bool}
  {Nat.is_lt(M.nat_max_step(le, a, b), x) == True{} : Bool}

def nat_max_lt_step(le, a, b, x, ha, hb):
  match le:
    case True{}:
      hb
    case False{}:
      ha

law nat_max_lt:
  for +a: Nat
  for +b: Nat
  for +x: Nat
  for ha: {Nat.is_lt(a, x) == True{} : Bool}
  for hb: {Nat.is_lt(b, x) == True{} : Bool}
  {Nat.is_lt(M.nat_max(a, b), x) == True{} : Bool}

def nat_max_lt(a, b, x, ha, hb):
  nat_max_lt_step(Nat.is_le(a, b), a, b, x, ha, hb)

law nat_max_mono:
  for +a1: Nat
  for +a2: Nat
  for +b1: Nat
  for +b2: Nat
  for ha: {Nat.is_le(a1, a2) == True{} : Bool}
  for hb: {Nat.is_le(b1, b2) == True{} : Bool}
  {Nat.is_le(M.nat_max(a1, b1), M.nat_max(a2, b2)) == True{} : Bool}

def nat_max_mono(a1, a2, b1, b2, ha, hb):
  nat_max_lub(a1, b1, M.nat_max(a2, b2),
    Arith.nat_le_trans(a1, a2, M.nat_max(a2, b2), ha, nat_max_ge_l(a2, b2)),
    Arith.nat_le_trans(b1, b2, M.nat_max(a2, b2), hb, nat_max_ge_r(a2, b2)))

# Subtraction & Division monotonicity lemmas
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

law nat_sub_mono_l:
  for a1: Nat
  for a2: Nat
  for b: Nat
  for h: {Nat.is_le(a1, a2) == True{} : Bool}
  {Nat.is_le(Nat.sub(a1, b), Nat.sub(a2, b)) == True{} : Bool}

def nat_sub_mono_l(a1, a2, b, h):
  match a1 a2 b:
    case 0n a20 b0:
      Arith.nat_le_zero(Nat.sub(a20, b0))
    case 1n+a1p 0n b0:
      Arith.absurd({Nat.is_le(Nat.sub(1n+a1p, b0), 0n) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+a1p 1n+a2p 0n:
      h
    case 1n+a1p 1n+a2p 1n+bp:
      nat_sub_mono_l(a1p, a2p, bp, h)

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

law nat_sub_lt_self:
  for +ap: Nat
  for +bp: Nat
  {Nat.is_lt(Nat.sub(1n+ap, 1n+bp), 1n+ap) == True{} : Bool}

def nat_sub_lt_self(ap, bp):
  Arith.nat_le_trans_lt(Nat.sub(ap, bp), ap, 1n+ap, nat_sub_le_self(ap, bp), Arith.nat_lt_succ_self(ap))

law nat_sub_pos_of_lt:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(0n, Nat.sub(b, a)) == True{} : Bool}

def nat_sub_pos_of_lt(a, b, h):
  match a b:
    case 0n 0n:
      h
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      h
    case 1n+ap 1n+bp:
      nat_sub_pos_of_lt(ap, bp, h)

law nat_sub_add_cancel_of_le:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(b, a) == True{} : Bool}
  {Nat.add(b, Nat.sub(a, b)) == a : Nat}

def nat_sub_add_cancel_of_le(a, b, h):
  Arith.nat_le_add_sub(a, b, h)

law nat_mul_pos:
  for a: Nat
  for b: Nat
  for ha: {Nat.is_lt(0n, a) == True{} : Bool}
  for hb: {Nat.is_lt(0n, b) == True{} : Bool}
  {Nat.is_lt(0n, Nat.mul(a, b)) == True{} : Bool}

def nat_mul_pos(a, b, ha, hb):
  match a b:
    case 0n _:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(ha))
    case 1n+ap 0n:
      Arith.absurd({Nat.is_lt(0n, Nat.mul(1n+ap, 0n)) == True{} : Bool}, Arith.bool_false_ne_true(hb))
    case 1n+ap 1n+bp:
      {==}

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

law nat_mul_lt_compat_l:
  for +kp: Nat
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.mul(1n+kp, a), Nat.mul(1n+kp, b)) == True{} : Bool}

def nat_mul_lt_compat_l(kp, a, b, h):
  match kp:
    case 0n:
      Equal.trans(Bool,
        Nat.is_lt(Nat.add(a, 0n), Nat.add(b, 0n)),
        Nat.is_lt(a, b), True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.add(a, 0n), Nat.add(b, 0n)),
          Nat.is_lt(a, Nat.add(b, 0n)),
          Nat.is_lt(a, b),
          cong(Nat, Bool, Nat.add(a, 0n), a, x => Nat.is_lt(x, Nat.add(b, 0n)), Arith.add_zero_r(a)),
          cong(Nat, Bool, Nat.add(b, 0n), b, y => Nat.is_lt(a, y), Arith.add_zero_r(b))),
        h)
    case 1n+kpp:
      dup_k(Bool, Nat.is_lt(a, b), True{},
        {Nat.is_lt(Nat.add(a, Nat.mul(1n+kpp, a)), Nat.add(b, Nat.mul(1n+kpp, b))) == True{} : Bool}, h)(h1 => h2 =>
          Arith.nat_lt_trans_le(
            Nat.add(a, Nat.mul(1n+kpp, a)),
            Nat.add(b, Nat.mul(1n+kpp, a)),
            Nat.add(b, Nat.mul(1n+kpp, b)),
            nat_add_lt_compat_r(a, b, Nat.mul(1n+kpp, a), h1),
            Arith.nat_add_le_compat_l(b, Nat.mul(1n+kpp, a), Nat.mul(1n+kpp, b),
              Arith.nat_lt_implies_le(Nat.mul(1n+kpp, a), Nat.mul(1n+kpp, b), nat_mul_lt_compat_l(kpp, a, b, h2)))))

law nat_mul_lt_compat_r:
  for +a: Nat
  for +b: Nat
  for +kp: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(Nat.mul(a, 1n+kp), Nat.mul(b, 1n+kp)) == True{} : Bool}

def nat_mul_lt_compat_r(a, b, kp, h):
  Equal.trans(Bool,
    Nat.is_lt(Nat.mul(a, 1n+kp), Nat.mul(b, 1n+kp)),
    Nat.is_lt(Nat.mul(1n+kp, a), Nat.mul(1n+kp, b)),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(Nat.mul(a, 1n+kp), Nat.mul(b, 1n+kp)),
      Nat.is_lt(Nat.mul(1n+kp, a), Nat.mul(b, 1n+kp)),
      Nat.is_lt(Nat.mul(1n+kp, a), Nat.mul(1n+kp, b)),
      cong(Nat, Bool, Nat.mul(a, 1n+kp), Nat.mul(1n+kp, a), x => Nat.is_lt(x, Nat.mul(b, 1n+kp)), Arith.mul_comm(a, 1n+kp)),
      cong(Nat, Bool, Nat.mul(b, 1n+kp), Nat.mul(1n+kp, b), y => Nat.is_lt(Nat.mul(1n+kp, a), y), Arith.mul_comm(b, 1n+kp))),
    nat_mul_lt_compat_l(kp, a, b, h))

law nat_mul_lt_cancel_l_step:
  for ltb: Bool
  for +k: Nat
  for +a: Nat
  for +b: Nat
  for hlt_eq: {Nat.is_lt(a, b) == ltb : Bool}
  for h: {Nat.is_lt(Nat.mul(k, a), Nat.mul(k, b)) == True{} : Bool}
  {ltb == True{} : Bool}

def nat_mul_lt_cancel_l_step(ltb, k, a, b, hlt_eq, h):
  match ltb:
    case True{}:
      {==}
    case False{}:
      hba = Arith.nat_lt_false_implies_le(a, b, hlt_eq)
      hkbka = Arith.nat_mul_le_compat_l(k, b, a, hba)
      Arith.absurd({False{} == True{} : Bool}, Arith.nat_lt_not_le(Nat.mul(k, a), Nat.mul(k, b), h, hkbka))

law nat_mul_lt_cancel_l:
  for +k: Nat
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_lt(Nat.mul(k, a), Nat.mul(k, b)) == True{} : Bool}
  {Nat.is_lt(a, b) == True{} : Bool}

def nat_mul_lt_cancel_l(k, a, b, h):
  nat_mul_lt_cancel_l_step(Nat.is_lt(a, b), k, a, b, {==}, h)

law nat_div_mul_cancel:
  for +q: Nat
  for +bp: Nat
  {Nat.div(Nat.mul(q, 1n+bp), 1n+bp) == q : Nat}

def nat_div_mul_cancel(q, bp):
  Equal.trans(Nat,
    Nat.div(Nat.mul(q, 1n+bp), 1n+bp),
    Nat.div(Nat.add(Nat.mul(q, 1n+bp), 0n), 1n+bp),
    q,
    cong(Nat, Nat, Nat.mul(q, 1n+bp), Nat.add(Nat.mul(q, 1n+bp), 0n),
      x => Nat.div(x, 1n+bp), Equal.sym(Nat, Nat.add(Nat.mul(q, 1n+bp), 0n), Nat.mul(q, 1n+bp), Arith.add_zero_r(Nat.mul(q, 1n+bp)))),
    Arith.div_add_mul(q, 0n, bp, {==}))

law nat_div_mono_l_step:
  for leb: Bool
  for +a1: Nat
  for +a2: Nat
  for +bp: Nat
  for h_eq: {Nat.is_le(Nat.div(a1, 1n+bp), Nat.div(a2, 1n+bp)) == leb : Bool}
  for h12: {Nat.is_le(a1, a2) == True{} : Bool}
  {leb == True{} : Bool}

def nat_div_mono_l_step(leb, a1, a2, bp, h_eq, h12):
  match leb:
    case True{}:
      {==}
    case False{}:
      +d = {1n+bp : Nat}
      +q1 = Nat.div(a1, d)
      +r1 = Nat.mod(a1, d)
      +q2 = Nat.div(a2, d)
      +r2 = Nat.mod(a2, d)
      h_q2_lt_q1 = Arith.nat_le_false_implies_lt(q1, q2, h_eq)
      h_sq2_le_q1 = Equal.trans(Bool, Nat.is_le(1n+q2, q1), Nat.is_lt(q2, q1), True{},
        Equal.sym(Bool, Nat.is_lt(q2, q1), Nat.is_le(1n+q2, q1), Arith.nat_lt_to_succ_le(q2, q1)), h_q2_lt_q1)
      # a2 = q2*d + r2 < q2*d + d = (1+q2)*d <= q1*d <= q1*d + r1 = a1 <= a2
      h_a2_lt_mul2 = Equal.trans(Bool,
        Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), Nat.add(Nat.mul(q2, d), d)),
        Nat.is_lt(Nat.add(r2, Nat.mul(q2, d)), Nat.add(d, Nat.mul(q2, d))),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), Nat.add(Nat.mul(q2, d), d)),
          Nat.is_lt(Nat.add(r2, Nat.mul(q2, d)), Nat.add(Nat.mul(q2, d), d)),
          Nat.is_lt(Nat.add(r2, Nat.mul(q2, d)), Nat.add(d, Nat.mul(q2, d))),
          cong(Nat, Bool, Nat.add(Nat.mul(q2, d), r2), Nat.add(r2, Nat.mul(q2, d)),
            x => Nat.is_lt(x, Nat.add(Nat.mul(q2, d), d)), Arith.add_comm(Nat.mul(q2, d), r2)),
          cong(Nat, Bool, Nat.add(Nat.mul(q2, d), d), Nat.add(d, Nat.mul(q2, d)),
            y => Nat.is_lt(Nat.add(r2, Nat.mul(q2, d)), y), Arith.add_comm(Nat.mul(q2, d), d))),
        nat_add_lt_compat_r(r2, d, Nat.mul(q2, d), Arith.divmod_rem_lt(a2, bp)))
      h_a2_lt_sq2d = Equal.trans(Bool,
        Nat.is_lt(a2, Nat.mul(1n+q2, d)),
        Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), Nat.add(Nat.mul(q2, d), d)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(a2, Nat.mul(1n+q2, d)),
          Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), Nat.mul(1n+q2, d)),
          Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), Nat.add(Nat.mul(q2, d), d)),
          cong(Nat, Bool, a2, Nat.add(Nat.mul(q2, d), r2), x => Nat.is_lt(x, Nat.mul(1n+q2, d)),
            Equal.sym(Nat, Nat.add(Nat.mul(q2, d), r2), a2, Arith.divmod_euclid(a2, bp))),
          cong(Nat, Bool, Nat.add(d, Nat.mul(q2, d)), Nat.add(Nat.mul(q2, d), d),
            y => Nat.is_lt(Nat.add(Nat.mul(q2, d), r2), y), Arith.add_comm(d, Nat.mul(q2, d)))),
        h_a2_lt_mul2)
      h_q1d_le_a1 = Equal.trans(Bool,
        Nat.is_le(Nat.mul(q1, d), a1),
        Nat.is_le(Nat.mul(q1, d), Nat.add(Nat.mul(q1, d), r1)),
        True{},
        cong(Nat, Bool, a1, Nat.add(Nat.mul(q1, d), r1), y => Nat.is_le(Nat.mul(q1, d), y),
          Equal.sym(Nat, Nat.add(Nat.mul(q1, d), r1), a1, Arith.divmod_euclid(a1, bp))),
        Arith.nat_le_add_r(Nat.mul(q1, d), r1))
      h_a2_lt_a1 = Arith.nat_lt_trans_le(a2, Nat.mul(1n+q2, d), a1, h_a2_lt_sq2d,
        Arith.nat_le_trans(Nat.mul(1n+q2, d), Nat.mul(q1, d), a1,
          Arith.nat_mul_le_compat_r(1n+q2, q1, d, h_sq2_le_q1), h_q1d_le_a1))
      Arith.absurd({False{} == True{} : Bool}, Arith.nat_lt_not_le(a2, a1, h_a2_lt_a1, h12))

law nat_div_mono_l:
  for +a1: Nat
  for +a2: Nat
  for +bp: Nat
  for h12: {Nat.is_le(a1, a2) == True{} : Bool}
  {Nat.is_le(Nat.div(a1, 1n+bp), Nat.div(a2, 1n+bp)) == True{} : Bool}

def nat_div_mono_l(a1, a2, bp, h12):
  nat_div_mono_l_step(Nat.is_le(Nat.div(a1, 1n+bp), Nat.div(a2, 1n+bp)), a1, a2, bp, {==}, h12)

law nat_div_antitone_r_step:
  for leb: Bool
  for +a: Nat
  for +d1p: Nat
  for +d2p: Nat
  for h_eq: {Nat.is_le(Nat.div(a, 1n+d2p), Nat.div(a, 1n+d1p)) == leb : Bool}
  for h12: {Nat.is_le(1n+d1p, 1n+d2p) == True{} : Bool}
  {leb == True{} : Bool}

def nat_div_antitone_r_step(leb, a, d1p, d2p, h_eq, h12):
  match leb:
    case True{}:
      {==}
    case False{}:
      +d1 = {1n+d1p : Nat}
      +d2 = {1n+d2p : Nat}
      +q1 = Nat.div(a, d1)
      +r1 = Nat.mod(a, d1)
      +q2 = Nat.div(a, d2)
      +r2 = Nat.mod(a, d2)
      h_q1_lt_q2 = Arith.nat_le_false_implies_lt(q2, q1, h_eq)
      h_sq1_le_q2 = Equal.trans(Bool, Nat.is_le(1n+q1, q2), Nat.is_lt(q1, q2), True{},
        Equal.sym(Bool, Nat.is_lt(q1, q2), Nat.is_le(1n+q1, q2), Arith.nat_lt_to_succ_le(q1, q2)), h_q1_lt_q2)
      h_a_lt_mul2 = Equal.trans(Bool,
        Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), Nat.add(Nat.mul(q1, d1), d1)),
        Nat.is_lt(Nat.add(r1, Nat.mul(q1, d1)), Nat.add(d1, Nat.mul(q1, d1))),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), Nat.add(Nat.mul(q1, d1), d1)),
          Nat.is_lt(Nat.add(r1, Nat.mul(q1, d1)), Nat.add(Nat.mul(q1, d1), d1)),
          Nat.is_lt(Nat.add(r1, Nat.mul(q1, d1)), Nat.add(d1, Nat.mul(q1, d1))),
          cong(Nat, Bool, Nat.add(Nat.mul(q1, d1), r1), Nat.add(r1, Nat.mul(q1, d1)),
            x => Nat.is_lt(x, Nat.add(Nat.mul(q1, d1), d1)), Arith.add_comm(Nat.mul(q1, d1), r1)),
          cong(Nat, Bool, Nat.add(Nat.mul(q1, d1), d1), Nat.add(d1, Nat.mul(q1, d1)),
            y => Nat.is_lt(Nat.add(r1, Nat.mul(q1, d1)), y), Arith.add_comm(Nat.mul(q1, d1), d1))),
        nat_add_lt_compat_r(r1, d1, Nat.mul(q1, d1), Arith.divmod_rem_lt(a, d1p)))
      h_a_lt_sq1d1 = Equal.trans(Bool,
        Nat.is_lt(a, Nat.mul(1n+q1, d1)),
        Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), Nat.add(Nat.mul(q1, d1), d1)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(a, Nat.mul(1n+q1, d1)),
          Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), Nat.mul(1n+q1, d1)),
          Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), Nat.add(Nat.mul(q1, d1), d1)),
          cong(Nat, Bool, a, Nat.add(Nat.mul(q1, d1), r1), x => Nat.is_lt(x, Nat.mul(1n+q1, d1)),
            Equal.sym(Nat, Nat.add(Nat.mul(q1, d1), r1), a, Arith.divmod_euclid(a, d1p))),
          cong(Nat, Bool, Nat.add(d1, Nat.mul(q1, d1)), Nat.add(Nat.mul(q1, d1), d1),
            y => Nat.is_lt(Nat.add(Nat.mul(q1, d1), r1), y), Arith.add_comm(d1, Nat.mul(q1, d1)))),
        h_a_lt_mul2)
      h_q2d2_le_a = Equal.trans(Bool,
        Nat.is_le(Nat.mul(q2, d2), a),
        Nat.is_le(Nat.mul(q2, d2), Nat.add(Nat.mul(q2, d2), r2)),
        True{},
        cong(Nat, Bool, a, Nat.add(Nat.mul(q2, d2), r2), y => Nat.is_le(Nat.mul(q2, d2), y),
          Equal.sym(Nat, Nat.add(Nat.mul(q2, d2), r2), a, Arith.divmod_euclid(a, d2p))),
        Arith.nat_le_add_r(Nat.mul(q2, d2), r2))
      h_chain = Arith.nat_le_trans(Nat.mul(1n+q1, d1), Nat.mul(q2, d1), a,
        Arith.nat_mul_le_compat_r(1n+q1, q2, d1, h_sq1_le_q2),
        Arith.nat_le_trans(Nat.mul(q2, d1), Nat.mul(q2, d2), a,
          Arith.nat_mul_le_compat_l(q2, d1, d2, h12), h_q2d2_le_a))
      h_a_lt_a = Arith.nat_lt_trans_le(a, Nat.mul(1n+q1, d1), a, h_a_lt_sq1d1, h_chain)
      Arith.absurd({False{} == True{} : Bool}, Arith.nat_lt_not_le(a, a, h_a_lt_a, Arith.nat_le_refl(a)))

law nat_div_antitone_r:
  for +a: Nat
  for +d1p: Nat
  for +d2p: Nat
  for h12: {Nat.is_le(1n+d1p, 1n+d2p) == True{} : Bool}
  {Nat.is_le(Nat.div(a, 1n+d2p), Nat.div(a, 1n+d1p)) == True{} : Bool}

def nat_div_antitone_r(a, d1p, d2p, h12):
  nat_div_antitone_r_step(Nat.is_le(Nat.div(a, 1n+d2p), Nat.div(a, 1n+d1p)), a, d1p, d2p, {==}, h12)

law nat_div_le_of_le_mul:
  for +a: Nat
  for +m: Nat
  for +bp: Nat
  for h: {Nat.is_le(a, Nat.mul(m, 1n+bp)) == True{} : Bool}
  {Nat.is_le(Nat.div(a, 1n+bp), m) == True{} : Bool}

def nat_div_le_of_le_mul(a, m, bp, h):
  Equal.trans(Bool,
    Nat.is_le(Nat.div(a, 1n+bp), m),
    Nat.is_le(Nat.div(a, 1n+bp), Nat.div(Nat.mul(m, 1n+bp), 1n+bp)),
    True{},
    cong(Nat, Bool, m, Nat.div(Nat.mul(m, 1n+bp), 1n+bp),
      y => Nat.is_le(Nat.div(a, 1n+bp), y),
      Equal.sym(Nat, Nat.div(Nat.mul(m, 1n+bp), 1n+bp), m, nat_div_mul_cancel(m, bp))),
    nat_div_mono_l(a, Nat.mul(m, 1n+bp), bp, h))

# =============================================================================
# Section 1: QSR Fusion Conservation, Preconditions, Expiration & Caps (Laws 1-5)
# =============================================================================

law wallet_remove_absent:
  for ws: List<&2, M.WalletEntry>
  for +a: Nat
  for habs: {M.wallet_has_addr(ws, a) == False{} : Bool}
  {M.wallet_remove(ws, a) == ws : List<&2, M.WalletEntry>}

def wallet_remove_absent(ws, a, habs):
  match ws:
    case Nil{}:
      {==}
    case M.WE{+ea, +eb} <> +rest:
      or_false_k(Nat.is_eq(ea, a), M.wallet_has_addr(rest, a),
        {M.wallet_remove(M.WE{ea, eb} <> rest, a) == M.WE{ea, eb} <> rest : List<&2, M.WalletEntry>}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(ea, a), hne) : {M.wallet_remove_keep(_, M.WE{ea, eb}, M.wallet_remove(rest, a)) == M.WE{ea, eb} <> rest : List<&2, M.WalletEntry>}
          cong(List<&2, M.WalletEntry>, List<&2, M.WalletEntry>, M.wallet_remove(rest, a), rest,
            xs => M.WE{ea, eb} <> xs, wallet_remove_absent(rest, a, hr)))

law wallet_has_remove_eq_step:
  for hit: Bool
  for +ea: Nat
  for eb: Nat
  for +a: Nat
  for rest: List<&2, M.WalletEntry>
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for ih: {M.wallet_has_addr(M.wallet_remove(rest, a), a) == False{} : Bool}
  {M.wallet_has_addr(M.wallet_remove_keep(hit, M.WE{ea, eb}, M.wallet_remove(rest, a)), a) == False{} : Bool}

def wallet_has_remove_eq_step(hit, ea, eb, a, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(ea, a), M.wallet_has_addr(M.wallet_remove(rest, a), a), hhit, ih)

law wallet_has_remove_eq:
  for ws: List<&2, M.WalletEntry>
  for +a: Nat
  {M.wallet_has_addr(M.wallet_remove(ws, a), a) == False{} : Bool}

def wallet_has_remove_eq(ws, a):
  match ws:
    case Nil{}:
      {==}
    case M.WE{+ea, eb} <> +rest:
      wallet_has_remove_eq_step(Nat.is_eq(ea, a), ea, eb, a, rest, {==}, wallet_has_remove_eq(rest, a))

law wallet_has_remove_false_of_false_step:
  for hit: Bool
  for +ea: Nat
  for eb: Nat
  for +a: Nat
  for +q: Nat
  for rest: List<&2, M.WalletEntry>
  for hne: {Nat.is_eq(ea, q) == False{} : Bool}
  for ih: {M.wallet_has_addr(M.wallet_remove(rest, a), q) == False{} : Bool}
  {M.wallet_has_addr(M.wallet_remove_keep(hit, M.WE{ea, eb}, M.wallet_remove(rest, a)), q) == False{} : Bool}

def wallet_has_remove_false_of_false_step(hit, ea, eb, a, q, rest, hne, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(ea, q), M.wallet_has_addr(M.wallet_remove(rest, a), q), hne, ih)

law wallet_has_remove_false_of_false:
  for ws: List<&2, M.WalletEntry>
  for +a: Nat
  for +q: Nat
  for habs: {M.wallet_has_addr(ws, q) == False{} : Bool}
  {M.wallet_has_addr(M.wallet_remove(ws, a), q) == False{} : Bool}

def wallet_has_remove_false_of_false(ws, a, q, habs):
  match ws:
    case Nil{}:
      {==}
    case M.WE{+ea, +eb} <> +rest:
      or_false_k(Nat.is_eq(ea, q), M.wallet_has_addr(rest, q),
        {M.wallet_has_addr(M.wallet_remove(M.WE{ea, eb} <> rest, a), q) == False{} : Bool}, habs)(hne => hr =>
          wallet_has_remove_false_of_false_step(Nat.is_eq(ea, a), ea, eb, a, q, rest, hne,
            wallet_has_remove_false_of_false(rest, a, q, hr)))

law wallet_no_dups_remove_step:
  for hit: Bool
  for +ea: Nat
  for eb: Nat
  for +a: Nat
  for +rest: List<&2, M.WalletEntry>
  for habs: {M.wallet_has_addr(rest, ea) == False{} : Bool}
  for ih: {M.wallet_no_dups(M.wallet_remove(rest, a)) == True{} : Bool}
  {M.wallet_no_dups(M.wallet_remove_keep(hit, M.WE{ea, eb}, M.wallet_remove(rest, a))) == True{} : Bool}

def wallet_no_dups_remove_step(hit, ea, eb, a, rest, habs, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      Arith.bool_and_intro(
        Bool.not(M.wallet_has_addr(M.wallet_remove(rest, a), ea)),
        M.wallet_no_dups(M.wallet_remove(rest, a)),
        bool_not_false_intro(M.wallet_has_addr(M.wallet_remove(rest, a), ea),
          wallet_has_remove_false_of_false(rest, a, ea, habs)),
        ih)

law wallet_no_dups_remove:
  for ws: List<&2, M.WalletEntry>
  for +a: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  {M.wallet_no_dups(M.wallet_remove(ws, a)) == True{} : Bool}

def wallet_no_dups_remove(ws, a, hnd):
  match ws:
    case Nil{}:
      {==}
    case M.WE{+ea, +eb} <> +rest:
      and_k(Bool.not(M.wallet_has_addr(rest, ea)), M.wallet_no_dups(rest),
        {M.wallet_no_dups(M.wallet_remove(M.WE{ea, eb} <> rest, a)) == True{} : Bool}, hnd)(hnot => hndr =>
          wallet_no_dups_remove_step(Nat.is_eq(ea, a), ea, eb, a, rest,
            bool_not_true_eq_false(M.wallet_has_addr(rest, ea), hnot),
            wallet_no_dups_remove(rest, a, hndr)))

law wallet_no_dups_set:
  for +ws: List<&2, M.WalletEntry>
  for +a: Nat
  for bal: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  {M.wallet_no_dups(M.wallet_set(ws, a, bal)) == True{} : Bool}

def wallet_no_dups_set(ws, a, bal, hnd):
  Arith.bool_and_intro(
    Bool.not(M.wallet_has_addr(M.wallet_remove(ws, a), a)),
    M.wallet_no_dups(M.wallet_remove(ws, a)),
    bool_not_false_intro(M.wallet_has_addr(M.wallet_remove(ws, a), a), wallet_has_remove_eq(ws, a)),
    wallet_no_dups_remove(ws, a, hnd))

law wallet_sum_split_step:
  for hit: Bool
  for +ea: Nat
  for +eb: Nat
  for +a: Nat
  for +rest: List<&2, M.WalletEntry>
  for hhit: {Nat.is_eq(ea, a) == hit : Bool}
  for habs: {M.wallet_has_addr(rest, ea) == False{} : Bool}
  for ih: {Nat.add(M.wallet_get(rest, a), M.wallet_sum(M.wallet_remove(rest, a))) == M.wallet_sum(rest) : Nat}
  {Nat.add(M.pick_nat(hit, eb, M.wallet_get(rest, a)),
     M.wallet_sum(M.wallet_remove_keep(hit, M.WE{ea, eb}, M.wallet_remove(rest, a)))) ==
   Nat.add(eb, M.wallet_sum(rest)) : Nat}

def wallet_sum_split_step(hit, ea, eb, a, rest, hhit, habs, ih):
  match hit:
    case True{}:
      ea_a = Arith.nat_eq_to_equal(ea, a, hhit)
      habs_a = Equal.trans(Bool, M.wallet_has_addr(rest, a), M.wallet_has_addr(rest, ea), False{},
        cong(Nat, Bool, a, ea, x => M.wallet_has_addr(rest, x), Equal.sym(Nat, ea, a, ea_a)), habs)
      cong(List<&2, M.WalletEntry>, Nat, M.wallet_remove(rest, a), rest,
        xs => Nat.add(eb, M.wallet_sum(xs)), wallet_remove_absent(rest, a, habs_a))
    case False{}:
      +g = M.wallet_get(rest, a)
      +sr = M.wallet_sum(M.wallet_remove(rest, a))
      Equal.trans(Nat,
        Nat.add(g, Nat.add(eb, sr)),
        Nat.add(eb, Nat.add(g, sr)),
        Nat.add(eb, M.wallet_sum(rest)),
        Equal.trans(Nat,
          Nat.add(g, Nat.add(eb, sr)),
          Nat.add(Nat.add(g, eb), sr),
          Nat.add(eb, Nat.add(g, sr)),
          Equal.sym(Nat, Nat.add(Nat.add(g, eb), sr), Nat.add(g, Nat.add(eb, sr)), Arith.add_assoc(g, eb, sr)),
          Equal.trans(Nat,
            Nat.add(Nat.add(g, eb), sr),
            Nat.add(Nat.add(eb, g), sr),
            Nat.add(eb, Nat.add(g, sr)),
            cong(Nat, Nat, Nat.add(g, eb), Nat.add(eb, g), x => Nat.add(x, sr), Arith.add_comm(g, eb)),
            Arith.add_assoc(eb, g, sr))),
        cong(Nat, Nat, Nat.add(g, sr), M.wallet_sum(rest), y => Nat.add(eb, y), ih))

law wallet_sum_split:
  for ws: List<&2, M.WalletEntry>
  for +a: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  {Nat.add(M.wallet_get(ws, a), M.wallet_sum(M.wallet_remove(ws, a))) == M.wallet_sum(ws) : Nat}

def wallet_sum_split(ws, a, hnd):
  match ws:
    case Nil{}:
      {==}
    case M.WE{+ea, +eb} <> +rest:
      and_k(Bool.not(M.wallet_has_addr(rest, ea)), M.wallet_no_dups(rest),
        {Nat.add(M.wallet_get(M.WE{ea, eb} <> rest, a), M.wallet_sum(M.wallet_remove(M.WE{ea, eb} <> rest, a))) ==
         Nat.add(eb, M.wallet_sum(rest)) : Nat}, hnd)(hnot => hndr =>
          wallet_sum_split_step(Nat.is_eq(ea, a), ea, eb, a, rest, {==},
            bool_not_true_eq_false(M.wallet_has_addr(rest, ea), hnot),
            wallet_sum_split(rest, a, hndr)))

# Law 1: fuse_conserves_total_qsr
law fuse_step_conserves:
  for ok: Bool
  for cur_h: Nat
  for exp_d: Nat
  for +vault: Nat
  for +ws: List<&2, M.WalletEntry>
  for +es: List<&2, M.FusionEntry>
  for id: Nat
  for +owner: Nat
  for benef: Nat
  for +amt: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  for hbal: {ok == True{} : Bool} -> {Nat.is_le(amt, M.wallet_get(ws, owner)) == True{} : Bool}
  {M.total_qsr(M.fres_state(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt))) ==
   Nat.add(vault, M.wallet_sum(ws)) : Nat}
  & {M.wallet_no_dups(M.fs_wallets(M.fres_state(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)))) == True{} : Bool}

def fuse_step_conserves(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt, hnd, hbal):
  match ok:
    case False{}:
      ({==}, hnd)
    case True{}:
      dup_k(Bool, M.wallet_no_dups(ws), True{},
        {Nat.add(M.fuse_vault_credit(vault, amt), Nat.add(Nat.sub(M.wallet_get(ws, owner), amt), M.wallet_sum(M.wallet_remove(ws, owner)))) ==
         Nat.add(vault, M.wallet_sum(ws)) : Nat}
        & {M.wallet_no_dups(M.wallet_sub(ws, owner, amt)) == True{} : Bool}, hnd)(hnd1 => hnd2 =>
          +g = M.wallet_get(ws, owner)
          +sr = M.wallet_sum(M.wallet_remove(ws, owner))
          h_sub = nat_sub_add_cancel_of_le(g, amt, hbal({==}))
          # (vault + amt) + ((g - amt) + sr) == vault + ((amt + (g - amt)) + sr) == vault + (g + sr) == vault + wallet_sum(ws)
          p_qsr = Equal.trans(Nat,
            Nat.add(Nat.add(vault, amt), Nat.add(Nat.sub(g, amt), sr)),
            Nat.add(vault, Nat.add(amt, Nat.add(Nat.sub(g, amt), sr))),
            Nat.add(vault, M.wallet_sum(ws)),
            Arith.add_assoc(vault, amt, Nat.add(Nat.sub(g, amt), sr)),
            cong(Nat, Nat, Nat.add(amt, Nat.add(Nat.sub(g, amt), sr)), M.wallet_sum(ws), x => Nat.add(vault, x),
              Equal.trans(Nat,
                Nat.add(amt, Nat.add(Nat.sub(g, amt), sr)),
                Nat.add(Nat.add(amt, Nat.sub(g, amt)), sr),
                M.wallet_sum(ws),
                Equal.sym(Nat, Nat.add(Nat.add(amt, Nat.sub(g, amt)), sr), Nat.add(amt, Nat.add(Nat.sub(g, amt), sr)),
                  Arith.add_assoc(amt, Nat.sub(g, amt), sr)),
                Equal.trans(Nat,
                  Nat.add(Nat.add(amt, Nat.sub(g, amt)), sr),
                  Nat.add(g, sr),
                  M.wallet_sum(ws),
                  cong(Nat, Nat, Nat.add(amt, Nat.sub(g, amt)), g, y => Nat.add(y, sr), h_sub),
                  wallet_sum_split(ws, owner, hnd1)))))
          (p_qsr, wallet_no_dups_set(ws, owner, Nat.sub(g, amt), hnd2)))

def Laws.fuse_conserves_total_qsr(cfg, cur_h, st, id, owner, benef, amt, hnd):
  match cfg st:
    case M.FCfg{+uc, +min_a, _, _, exp_d} M.FState{vault, +ws, +es}:
      +c_pos = Nat.is_gt(uc, 0n)
      +c_min = M.fuse_min_check(min_a, amt)
      +c_mul = M.fuse_mult_check(uc, amt)
      +c_bal = Nat.is_le(amt, M.wallet_get(ws, owner))
      +c_id = Bool.not(M.entries_has_id(es, id))
      ok = Bool.and(c_pos, Bool.and(c_min, Bool.and(c_mul, Bool.and(c_bal, c_id))))
      fuse_step_conserves(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt, hnd,
        hok =>
          h1 = Arith.bool_and_elim_r(c_pos, Bool.and(c_min, Bool.and(c_mul, Bool.and(c_bal, c_id))), hok)
          h2 = Arith.bool_and_elim_r(c_min, Bool.and(c_mul, Bool.and(c_bal, c_id)), h1)
          h3 = Arith.bool_and_elim_r(c_mul, Bool.and(c_bal, c_id), h2)
          Arith.bool_and_elim_l(c_bal, c_id, h3))

# Law 2: cancel_fuse_conserves_total_qsr
law cancel_step_conserves:
  for ok: Bool
  for +vault: Nat
  for +ws: List<&2, M.WalletEntry>
  for +es: List<&2, M.FusionEntry>
  for id: Nat
  for +ow: Nat
  for +am: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  for hv: {ok == True{} : Bool} -> {Nat.is_le(am, vault) == True{} : Bool}
  {M.total_qsr(M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am))) ==
   Nat.add(vault, M.wallet_sum(ws)) : Nat}
  & {M.wallet_no_dups(M.fs_wallets(M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am)))) == True{} : Bool}

def cancel_step_conserves(ok, vault, ws, es, id, ow, am, hnd, hv):
  match ok:
    case False{}:
      ({==}, hnd)
    case True{}:
      dup_k(Bool, M.wallet_no_dups(ws), True{},
        {Nat.add(Nat.sub(vault, am), Nat.add(Nat.add(M.wallet_get(ws, ow), am), M.wallet_sum(M.wallet_remove(ws, ow)))) ==
         Nat.add(vault, M.wallet_sum(ws)) : Nat}
        & {M.wallet_no_dups(M.wallet_add(ws, ow, am)) == True{} : Bool}, hnd)(hnd1 => hnd2 =>
          +g = M.wallet_get(ws, ow)
          +sr = M.wallet_sum(M.wallet_remove(ws, ow))
          h_v = Equal.trans(Nat, Nat.add(Nat.sub(vault, am), am), Nat.add(am, Nat.sub(vault, am)), vault,
            Arith.add_comm(Nat.sub(vault, am), am), Arith.nat_le_add_sub(vault, am, hv({==})))
          # (vault - am) + ((g + am) + sr) == (vault - am) + (am + (g + sr)) == ((vault - am) + am) + (g + sr) == vault + wallet_sum(ws)
          s1 = Equal.trans(Nat,
            Nat.add(Nat.add(g, am), sr),
            Nat.add(Nat.add(am, g), sr),
            Nat.add(am, Nat.add(g, sr)),
            cong(Nat, Nat, Nat.add(g, am), Nat.add(am, g), x => Nat.add(x, sr), Arith.add_comm(g, am)),
            Arith.add_assoc(am, g, sr))
          p_qsr = Equal.trans(Nat,
            Nat.add(Nat.sub(vault, am), Nat.add(Nat.add(g, am), sr)),
            Nat.add(Nat.sub(vault, am), Nat.add(am, Nat.add(g, sr))),
            Nat.add(vault, M.wallet_sum(ws)),
            cong(Nat, Nat, Nat.add(Nat.add(g, am), sr), Nat.add(am, Nat.add(g, sr)),
              y => Nat.add(Nat.sub(vault, am), y), s1),
            Equal.trans(Nat,
              Nat.add(Nat.sub(vault, am), Nat.add(am, Nat.add(g, sr))),
              Nat.add(Nat.add(Nat.sub(vault, am), am), Nat.add(g, sr)),
              Nat.add(vault, M.wallet_sum(ws)),
              Equal.sym(Nat, Nat.add(Nat.add(Nat.sub(vault, am), am), Nat.add(g, sr)),
                Nat.add(Nat.sub(vault, am), Nat.add(am, Nat.add(g, sr))),
                Arith.add_assoc(Nat.sub(vault, am), am, Nat.add(g, sr))),
              Equal.trans(Nat,
                Nat.add(Nat.add(Nat.sub(vault, am), am), Nat.add(g, sr)),
                Nat.add(vault, Nat.add(g, sr)),
                Nat.add(vault, M.wallet_sum(ws)),
                cong(Nat, Nat, Nat.add(Nat.sub(vault, am), am), vault, x => Nat.add(x, Nat.add(g, sr)), h_v),
                cong(Nat, Nat, Nat.add(g, sr), M.wallet_sum(ws), y => Nat.add(vault, y), wallet_sum_split(ws, ow, hnd1)))))
          (p_qsr, wallet_no_dups_set(ws, ow, Nat.add(g, am), hnd2)))

law cancel_dispatch_conserves:
  for me: Maybe<&2, M.FusionEntry>
  for cur_h: Nat
  for +vault: Nat
  for +ws: List<&2, M.WalletEntry>
  for +es: List<&2, M.FusionEntry>
  for caller: Nat
  for id: Nat
  for hnd: {M.wallet_no_dups(ws) == True{} : Bool}
  {M.total_qsr(M.fres_state(M.cancel_dispatch(me, cur_h, vault, ws, es, caller, id))) ==
   Nat.add(vault, M.wallet_sum(ws)) : Nat}
  & {M.wallet_no_dups(M.fs_wallets(M.fres_state(M.cancel_dispatch(me, cur_h, vault, ws, es, caller, id)))) == True{} : Bool}

def cancel_dispatch_conserves(me, cur_h, vault, ws, es, caller, id, hnd):
  match me:
    case None{}:
      ({==}, hnd)
    case Some{M.FE{_, +ow, _, +am, +ex}}:
      +c1 = M.cancel_owner_check(caller, ow)
      +c2 = M.cancel_exp_check(cur_h, ex)
      +c3 = Nat.is_le(am, vault)
      ok = Bool.and(c1, Bool.and(c2, c3))
      cancel_step_conserves(ok, vault, ws, es, id, ow, am, hnd,
        hok => Arith.bool_and_elim_r(c2, c3, Arith.bool_and_elim_r(c1, Bool.and(c2, c3), hok)))

def Laws.cancel_fuse_conserves_total_qsr(cur_h, st, caller, id, hnd):
  match st:
    case M.FState{vault, ws, +es}:
      cancel_dispatch_conserves(M.entries_get(es, id), cur_h, vault, ws, es, caller, id, hnd)

# Law 3: fuse_preconditions_iff_and_effects
law fuse_step_iff_and_effects:
  for ok: Bool
  for +cur_h: Nat
  for +exp_d: Nat
  for +vault: Nat
  for +ws: List<&2, M.WalletEntry>
  for +es: List<&2, M.FusionEntry>
  for +id: Nat
  for +owner: Nat
  for +benef: Nat
  for +amt: Nat
  {M.fres_ok(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)) == ok : Bool}
  & ({M.fres_ok(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)) == False{} : Bool} ->
     {M.fres_state(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)) == M.FState{vault, ws, es} : M.FuseState})
  & ({M.fres_ok(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)) == True{} : Bool} ->
     ({M.entries_get(M.fs_entries(M.fres_state(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt))), id) ==
       Some{M.FE{id, owner, benef, amt, Nat.add(cur_h, exp_d)}} : Maybe<&2, M.FusionEntry>}
      & {M.beneficiary_fused(M.fs_entries(M.fres_state(M.fuse_step(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt))), benef) ==
         Nat.add(amt, M.beneficiary_fused(es, benef)) : Nat}))

def fuse_step_iff_and_effects(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt):
  match ok:
    case False{}:
      ({==},
       (_ => {==},
        h => Arith.absurd(
          {M.entries_get(es, id) == Some{M.FE{id, owner, benef, amt, Nat.add(cur_h, exp_d)}} : Maybe<&2, M.FusionEntry>}
          & {M.beneficiary_fused(es, benef) == Nat.add(amt, M.beneficiary_fused(es, benef)) : Nat},
          Arith.bool_false_ne_true(h))))
    case True{}:
      +e1 = {M.FE{id, owner, benef, amt, M.fuse_exp_height(cur_h, exp_d)} : M.FusionEntry}
      p_get = cong(Bool, Maybe<&2, M.FusionEntry>, Nat.is_eq(id, id), True{},
        b => M.pick_maybe_fe(b, e1, M.entries_get(es, id)), Arith.nat_eq_refl(id))
      p_ben = cong(Bool, Nat, Nat.is_eq(benef, benef), True{},
        b => M.benef_add_step(b, amt, M.beneficiary_fused(es, benef)), Arith.nat_eq_refl(benef))
      ({==},
       (h => Arith.absurd(
          {M.fres_state(M.fuse_step(True{}, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)) == M.FState{vault, ws, es} : M.FuseState},
          Arith.bool_true_ne_false(h)),
        _ => (p_get, p_ben)))

def Laws.fuse_preconditions_iff_and_effects(uc, min_a, ppu, max_u, exp_d, cur_h, st, id, owner, benef, amt):
  match st:
    case M.FState{vault, +ws, +es}:
      ok = Bool.and(Nat.is_gt(uc, 0n),
             Bool.and(Nat.is_le(min_a, amt),
               Bool.and(Nat.is_eq(Nat.mod(amt, uc), 0n),
                 Bool.and(Nat.is_le(amt, M.wallet_get(ws, owner)),
                          Bool.not(M.entries_has_id(es, id))))))
      fuse_step_iff_and_effects(ok, cur_h, exp_d, vault, ws, es, id, owner, benef, amt)

# Law 4: cancel_fuse_preconditions_iff_and_refund
law entries_has_remove_eq_step:
  for hit: Bool
  for +eid: Nat
  for ow: Nat
  for bn: Nat
  for am: Nat
  for ex: Nat
  for +id: Nat
  for rest: List<&2, M.FusionEntry>
  for hhit: {Nat.is_eq(eid, id) == hit : Bool}
  for ih: {M.entries_has_id(M.entries_remove(rest, id), id) == False{} : Bool}
  {M.entries_has_id(M.entries_remove_keep(hit, M.FE{eid, ow, bn, am, ex}, M.entries_remove(rest, id)), id) == False{} : Bool}

def entries_has_remove_eq_step(hit, eid, ow, bn, am, ex, id, rest, hhit, ih):
  match hit:
    case True{}:
      ih
    case False{}:
      bool_or_false_intro(Nat.is_eq(eid, id), M.entries_has_id(M.entries_remove(rest, id), id), hhit, ih)

law entries_has_remove_eq:
  for es: List<&2, M.FusionEntry>
  for +id: Nat
  {M.entries_has_id(M.entries_remove(es, id), id) == False{} : Bool}

def entries_has_remove_eq(es, id):
  match es:
    case Nil{}:
      {==}
    case M.FE{+eid, ow, bn, am, ex} <> +rest:
      entries_has_remove_eq_step(Nat.is_eq(eid, id), eid, ow, bn, am, ex, id, rest, {==}, entries_has_remove_eq(rest, id))

law cancel_apply_step_iff_and_refund:
  for ok: Bool
  for +vault: Nat
  for +ws: List<&2, M.WalletEntry>
  for +es: List<&2, M.FusionEntry>
  for +id: Nat
  for +ow: Nat
  for +am: Nat
  {M.fres_ok(M.cancel_apply_step(ok, vault, ws, es, id, ow, am)) == ok : Bool}
  & ({M.fres_ok(M.cancel_apply_step(ok, vault, ws, es, id, ow, am)) == False{} : Bool} ->
     {M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am)) == M.FState{vault, ws, es} : M.FuseState})
  & ({M.fres_ok(M.cancel_apply_step(ok, vault, ws, es, id, ow, am)) == True{} : Bool} ->
     ({M.entries_has_id(M.fs_entries(M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am))), id) == False{} : Bool}
      & {M.wallet_get(M.fs_wallets(M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am))), ow) ==
         Nat.add(M.wallet_get(ws, ow), am) : Nat}
      & {M.fs_vault(M.fres_state(M.cancel_apply_step(ok, vault, ws, es, id, ow, am))) == Nat.sub(vault, am) : Nat}))

def cancel_apply_step_iff_and_refund(ok, vault, ws, es, id, ow, am):
  match ok:
    case False{}:
      ({==},
       (_ => {==},
        h => Arith.absurd(
          {M.entries_has_id(es, id) == False{} : Bool}
          & {M.wallet_get(ws, ow) == Nat.add(M.wallet_get(ws, ow), am) : Nat}
          & {vault == Nat.sub(vault, am) : Nat},
          Arith.bool_false_ne_true(h))))
    case True{}:
      p_rem = entries_has_remove_eq(es, id)
      p_wal = cong(Bool, Nat, Nat.is_eq(ow, ow), True{},
        b => M.pick_nat(b, Nat.add(M.wallet_get(ws, ow), am), M.wallet_get(M.wallet_remove(ws, ow), ow)),
        Arith.nat_eq_refl(ow))
      ({==},
       (h => Arith.absurd(
          {M.fres_state(M.cancel_apply_step(True{}, vault, ws, es, id, ow, am)) == M.FState{vault, ws, es} : M.FuseState},
          Arith.bool_true_ne_false(h)),
        _ => (p_rem, (p_wal, {==}))))

def Laws.cancel_fuse_preconditions_iff_and_refund(cur_h, st, caller, id, ow, bn, am, ex, hget):
  match st:
    case M.FState{+vault, +ws, +es}:
      %Equal.sym(Maybe<&2, M.FusionEntry>, M.entries_get(es, id), Some{M.FE{id, ow, bn, am, ex}}, hget) : {
        M.fres_ok(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id)) ==
        Bool.and(Nat.is_eq(caller, ow), Bool.and(Nat.is_le(ex, cur_h), Nat.is_le(am, vault))) : Bool}
        & ({M.fres_ok(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id)) == False{} : Bool} ->
           {M.fres_state(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id)) == M.FState{vault, ws, es} : M.FuseState})
        & ({M.fres_ok(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id)) == True{} : Bool} ->
           ({M.entries_has_id(M.fs_entries(M.fres_state(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id))), id) == False{} : Bool}
            & {M.wallet_get(M.fs_wallets(M.fres_state(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id))), ow) ==
               Nat.add(M.wallet_get(ws, ow), am) : Nat}
            & {M.fs_vault(M.fres_state(M.cancel_dispatch(_, cur_h, vault, ws, es, caller, id))) == Nat.sub(vault, am) : Nat}))
      ok = Bool.and(Nat.is_eq(caller, ow), Bool.and(Nat.is_le(ex, cur_h), Nat.is_le(am, vault)))
      cancel_apply_step_iff_and_refund(ok, vault, ws, es, id, ow, am)

# Law 5: fused_plasma_bounded_by_max_cap
def Laws.fused_plasma_bounded_by_max_cap(uc, min_a, ppu, max_u, exp_d, fused_qsr):
  (Arith.nat_mul_le_compat_r(M.fuse_cap_units(Nat.div(fused_qsr, uc), max_u), max_u, ppu,
     nat_min_le_r(Nat.div(fused_qsr, uc), max_u)),
   hle => cong(Nat, Nat, M.fuse_cap_units(Nat.div(fused_qsr, uc), max_u), max_u,
     u => Nat.mul(u, ppu), nat_min_eq_r_of_le(Nat.div(fused_qsr, uc), max_u, hle)))

# =============================================================================
# Section 2: Submit -> Pending -> Tick vs Stateless Confirm & Release Accounting (Laws 6-9)
# =============================================================================

# Law 6: submit_plasma_cap_iff
law submit_step_iff:
  for ok: Bool
  for +cap: Nat
  for +used: Nat
  for +pending: Nat
  for +fused: Nat
  {M.sres_ok(M.submit_step(ok, cap, used, pending, fused)) == ok : Bool}
  & ({M.sres_ok(M.submit_step(ok, cap, used, pending, fused)) == True{} : Bool} ->
     {M.sres_acct(M.submit_step(ok, cap, used, pending, fused)) == M.AP{cap, used, Nat.add(pending, fused)} : M.AcctPlasma})
  & ({M.sres_ok(M.submit_step(ok, cap, used, pending, fused)) == False{} : Bool} ->
     {M.sres_acct(M.submit_step(ok, cap, used, pending, fused)) == M.AP{cap, used, pending} : M.AcctPlasma})

def submit_step_iff(ok, cap, used, pending, fused):
  match ok:
    case False{}:
      ({==},
       (h => Arith.absurd(
          {M.AP{cap, used, pending} == M.AP{cap, used, Nat.add(pending, fused)} : M.AcctPlasma},
          Arith.bool_false_ne_true(h)),
        _ => {==}))
    case True{}:
      ({==},
       (_ => {==},
        h => Arith.absurd(
          {M.AP{cap, used, Nat.add(pending, fused)} == M.AP{cap, used, pending} : M.AcctPlasma},
          Arith.bool_true_ne_false(h))))

def Laws.submit_plasma_cap_iff(cap, used, pending, fused):
  submit_step_iff(Nat.is_le(Nat.add(used, Nat.add(pending, fused)), cap), cap, used, pending, fused)

# Law 7: stateless_confirm_independent_of_pending
law confirm_step_indep_pending:
  for ok: Bool
  for cap: Nat
  for used: Nat
  for p1: Nat
  for p2: Nat
  for fused: Nat
  {M.sres_ok(M.confirm_step(ok, cap, used, p1, fused)) == M.sres_ok(M.confirm_step(ok, cap, used, p2, fused)) : Bool}
  & {M.ap_used(M.sres_acct(M.confirm_step(ok, cap, used, p1, fused))) ==
     M.ap_used(M.sres_acct(M.confirm_step(ok, cap, used, p2, fused))) : Nat}

def confirm_step_indep_pending(ok, cap, used, p1, p2, fused):
  match ok:
    case True{}:
      ({==}, {==})
    case False{}:
      ({==}, {==})

def Laws.stateless_confirm_independent_of_pending(cap, used, p1, p2, fused):
  confirm_step_indep_pending(Nat.is_le(Nat.add(used, fused), cap), cap, used, p1, p2, fused)

# Law 8: tick_promotes_only_confirmed_pending
def Laws.tick_promotes_only_confirmed_pending(cap, used, pending, confirmed):
  +take = M.nat_min(confirmed, pending)
  p_cons = Equal.trans(Nat,
    Nat.add(Nat.add(used, take), Nat.sub(pending, take)),
    Nat.add(used, Nat.add(take, Nat.sub(pending, take))),
    Nat.add(used, pending),
    Arith.add_assoc(used, take, Nat.sub(pending, take)),
    cong(Nat, Nat, Nat.add(take, Nat.sub(pending, take)), pending,
      x => Nat.add(used, x), nat_sub_add_cancel_of_le(pending, take, nat_min_le_r(confirmed, pending))))
  (p_cons, {==})

# Law 9: release_used_only_for_confirmed
law select_finish_on_skip_rel:
  for cont_flag: Bool
  for rest_out: M.SelOut
  for skipped_next: List<&2, Nat>
  for budget: Nat
  for ih: {M.sout_released(rest_out) == M.sum_cand_fused(M.sout_selected(rest_out)) : Nat}
  {M.sout_released(M.select_finish_on_skip(cont_flag, rest_out, skipped_next, 0n, budget)) ==
   M.sum_cand_fused(M.sout_selected(M.select_finish_on_skip(cont_flag, rest_out, skipped_next, 0n, budget))) : Nat}

def select_finish_on_skip_rel(cont_flag, rest_out, skipped_next, budget, ih):
  match cont_flag:
    case True{}:
      match rest_out:
        case M.SOut{sel, sk, rel, rem}:
          ih
    case False{}:
      {==}

law select_take_cons_rel:
  for a: Nat
  for h: Nat
  for +f: Nat
  for v: Bool
  for rest_out: M.SelOut
  for ih: {M.sout_released(rest_out) == M.sum_cand_fused(M.sout_selected(rest_out)) : Nat}
  {M.sout_released(M.select_take_cons(M.SC{a, h, f, v}, f, rest_out)) ==
   M.sum_cand_fused(M.sout_selected(M.select_take_cons(M.SC{a, h, f, v}, f, rest_out))) : Nat}

def select_take_cons_rel(a, h, f, v, rest_out, ih):
  match rest_out:
    case M.SOut{sel, sk, rel, rem}:
      cong(Nat, Nat, rel, M.sum_cand_fused(sel), x => Nat.add(f, x), ih)

law select_rel_step:
  for alr: Bool
  for can: Bool
  for +a: Nat
  for h: Nat
  for +f: Nat
  for +v: Bool
  for +skipped: List<&2, Nat>
  for +budget: Nat
  for rest: List<&2, M.SelCand>
  for ih: (@+sk: List<&2, Nat> -> @+bg: Nat ->
           {M.sout_released(M.select_blocks(rest, sk, bg)) == M.sum_cand_fused(M.sout_selected(M.select_blocks(rest, sk, bg))) : Nat})
  {M.sout_released(
     M.select_step(alr, can, M.SC{a, h, f, v}, a, f, skipped, budget,
       sk => bg => M.select_blocks(rest, sk, bg),
       sk => bg => M.select_blocks(rest, sk, bg))) ==
   M.sum_cand_fused(M.sout_selected(
     M.select_step(alr, can, M.SC{a, h, f, v}, a, f, skipped, budget,
       sk => bg => M.select_blocks(rest, sk, bg),
       sk => bg => M.select_blocks(rest, sk, bg)))) : Nat}

def select_rel_step(alr, can, a, h, f, v, skipped, budget, rest, ih):
  match alr can:
    case True{} _:
      select_finish_on_skip_rel(M.continue_after_skip(), M.select_blocks(rest, skipped, budget), skipped, budget, ih(skipped, budget))
    case False{} False{}:
      +sk1 = M.record_skip(a, skipped)
      select_finish_on_skip_rel(M.continue_after_skip(), M.select_blocks(rest, sk1, budget), sk1, budget, ih(sk1, budget))
    case False{} True{}:
      select_take_cons_rel(a, h, f, v, M.select_blocks(rest, skipped, Nat.sub(budget, f)), ih(skipped, Nat.sub(budget, f)))

def Laws.release_used_only_for_confirmed(cs, skipped, budget):
  match cs:
    case Nil{}:
      {==}
    case M.SC{+a, h, +f, +v} <> +rest:
      select_rel_step(M.nat_mem(skipped, a), Bool.and(v, Nat.is_le(f, budget)),
        a, h, f, v, skipped, budget, rest,
        sk => bg => Laws.release_used_only_for_confirmed(rest, sk, bg))

# =============================================================================
# Section 3: PR #346 Unsigned PoW, Legacy Signed Target & PoWPlasma (Laws 10-13)
# =============================================================================

# Law 10: pow_unsigned_characterization
law pow_unsigned_mono:
  for +mod_w: Nat
  for +d1: Nat
  for +d2: Nat
  for hle: {Nat.is_le(d1, d2) == True{} : Bool}
  {Nat.is_le(M.pow_target_unsigned(mod_w, d1), M.pow_target_unsigned(mod_w, d2)) == True{} : Bool}

def pow_unsigned_mono(mod_w, d1, d2, hle):
  match d1 d2:
    case 0n d20:
      Arith.nat_le_zero(M.pow_target_unsigned(mod_w, d20))
    case 1n+0n d20:
      Arith.nat_le_zero(M.pow_target_unsigned(mod_w, d20))
    case 1n+1n+d1p 0n:
      Arith.absurd({Nat.is_le(M.pow_unsigned_gt1(mod_w, 2n+d1p), 0n) == True{} : Bool}, Arith.bool_false_ne_true(hle))
    case 1n+1n+d1p 1n+0n:
      Arith.absurd({Nat.is_le(M.pow_unsigned_gt1(mod_w, 2n+d1p), 0n) == True{} : Bool}, Arith.bool_false_ne_true(hle))
    case 1n+1n+d1p 1n+1n+d2p:
      nat_sub_antitone_r(mod_w, Nat.div(mod_w, 2n+d2p), Nat.div(mod_w, 2n+d1p),
        nat_div_antitone_r(mod_w, 1n+d1p, 1n+d2p, hle))

law nat_div_ge_one_of_le:
  for +a: Nat
  for +bp: Nat
  for hle: {Nat.is_le(1n+bp, a) == True{} : Bool}
  {Nat.is_le(1n, Nat.div(a, 1n+bp)) == True{} : Bool}

def nat_div_ge_one_of_le(a, bp, hle):
  Equal.trans(Bool,
    Nat.is_le(1n, Nat.div(a, 1n+bp)),
    Nat.is_le(Nat.div(1n+bp, 1n+bp), Nat.div(a, 1n+bp)),
    True{},
    cong(Nat, Bool, 1n, Nat.div(1n+bp, 1n+bp), x => Nat.is_le(x, Nat.div(a, 1n+bp)),
      Equal.sym(Nat, Nat.div(1n+bp, 1n+bp), 1n,
        Equal.trans(Nat, Nat.div(1n+bp, 1n+bp), Nat.div(Nat.mul(1n, 1n+bp), 1n+bp), 1n,
          cong(Nat, Nat, 1n+bp, Nat.add(1n+bp, 0n), x => Nat.div(x, 1n+bp),
            Equal.sym(Nat, Nat.add(1n+bp, 0n), 1n+bp, Arith.add_zero_r(1n+bp))),
          nat_div_mul_cancel(1n, bp)))),
    nat_div_mono_l(1n+bp, a, bp, hle))

law nat_sub_lt_of_ge_one:
  for +ap: Nat
  for b: Nat
  for h: {Nat.is_le(1n, b) == True{} : Bool}
  {Nat.is_lt(Nat.sub(1n+ap, b), 1n+ap) == True{} : Bool}

def nat_sub_lt_of_ge_one(ap, b, h):
  match b:
    case 0n:
      Arith.absurd({Nat.is_lt(1n+ap, 1n+ap) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+bp:
      nat_sub_lt_self(ap, bp)

law pow_unsigned_lt_mod_pos:
  for +mod_p: Nat
  for +d: Nat
  for hle: {Nat.is_le(d, 1n+mod_p) == True{} : Bool}
  {Nat.is_lt(M.pow_target_unsigned(1n+mod_p, d), 1n+mod_p) == True{} : Bool}

def pow_unsigned_lt_mod_pos(mod_p, d, hle):
  match d:
    case 0n:
      {==}
    case 1n+0n:
      {==}
    case 1n+1n+dp:
      nat_sub_lt_of_ge_one(mod_p, Nat.div(1n+mod_p, 2n+dp), nat_div_ge_one_of_le(1n+mod_p, 1n+dp, hle))

law pow_unsigned_lt_mod:
  for +mod_w: Nat
  for +d: Nat
  for hpos: {Nat.is_lt(0n, mod_w) == True{} : Bool}
  for hle: {Nat.is_le(d, mod_w) == True{} : Bool}
  {Nat.is_lt(M.pow_target_unsigned(mod_w, d), mod_w) == True{} : Bool}

def pow_unsigned_lt_mod(mod_w, d, hpos, hle):
  match mod_w:
    case 0n:
      Arith.absurd({Nat.is_lt(M.pow_target_unsigned(0n, d), 0n) == True{} : Bool}, Arith.bool_false_ne_true(hpos))
    case 1n+mod_p:
      pow_unsigned_lt_mod_pos(mod_p, d, hle)

def Laws.pow_unsigned_characterization(mod_w, d1, d2):
  ({==},
   ({==},
    (hle => pow_unsigned_mono(mod_w, d1, d2, hle),
     hpos => hle => pow_unsigned_lt_mod(mod_w, d1, hpos, hle))))

# Law 11: pow_legacy_signed_target_spec
law pow_legacy_neg_m_ge2:
  for +mod_w: Nat
  for k: Nat
  for h2: {Nat.is_le(2n, k) == True{} : Bool}
  {M.pow_legacy_neg_m(mod_w, k) == Nat.div(mod_w, k) : Nat}

def pow_legacy_neg_m_ge2(mod_w, k, h2):
  match k:
    case 0n:
      Arith.absurd({0n == Nat.div(mod_w, 0n) : Nat}, Arith.bool_false_ne_true(h2))
    case 1n+0n:
      Arith.absurd({M.pow_legacy_m1(mod_w) == Nat.div(mod_w, 1n) : Nat}, Arith.bool_false_ne_true(h2))
    case 1n+1n+_:
      {==}

law pow_legacy_high_ge2:
  for +half_w: Nat
  for +d: Nat
  for hge: {Nat.is_le(half_w, d) == True{} : Bool}
  for h2: {Nat.is_le(2n, Nat.sub(Nat.add(half_w, half_w), d)) == True{} : Bool}
  {M.pow_target_legacy(half_w, d) == Nat.div(Nat.add(half_w, half_w), Nat.sub(Nat.add(half_w, half_w), d)) : Nat}

def pow_legacy_high_ge2(half_w, d, hge, h2):
  +m = Nat.add(half_w, half_w)
  hlt_f = Arith.nat_lt_false_of_le(d, half_w, hge)
  %sym_f(Nat.is_lt(d, half_w), hlt_f) : {M.pow_legacy_dispatch(_, m, d) == Nat.div(m, Nat.sub(m, d)) : Nat}
  pow_legacy_neg_m_ge2(m, Nat.sub(m, d), h2)

law pow_legacy_high_eq1:
  for +half_w: Nat
  for +d: Nat
  for hge: {Nat.is_le(half_w, d) == True{} : Bool}
  for h1: {Nat.sub(Nat.add(half_w, half_w), d) == 1n : Nat}
  {M.pow_target_legacy(half_w, d) == 0n : Nat}

def pow_legacy_high_eq1(half_w, d, hge, h1):
  +m = Nat.add(half_w, half_w)
  hlt_f = Arith.nat_lt_false_of_le(d, half_w, hge)
  %sym_f(Nat.is_lt(d, half_w), hlt_f) : {M.pow_legacy_dispatch(_, m, d) == 0n : Nat}
  cong(Nat, Nat, Nat.sub(m, d), 1n, x => M.pow_legacy_neg_m(m, x), h1)

def Laws.pow_legacy_signed_target_spec(half_w, d):
  (hlt =>
     %sym_t(Nat.is_lt(d, half_w), hlt) : {
       M.pow_legacy_dispatch(_, Nat.add(half_w, half_w), d) ==
       M.pow_target_unsigned(Nat.add(half_w, half_w), d) : Nat}
     {==},
   (hge => h2 => pow_legacy_high_ge2(half_w, d, hge, h2),
    hge => h1 => pow_legacy_high_eq1(half_w, d, hge, h1)))

# Law 12: pow_check_strict_and_post_dp_always_unsigned
law pow_use_legacy_dp_true:
  for sp: Bool
  {M.pow_use_legacy(sp, True{}) == False{} : Bool}

def pow_use_legacy_dp_true(sp):
  match sp:
    case True{}:
      {==}
    case False{}:
      {==}

def Laws.pow_check_strict_and_post_dp_always_unsigned(is_dp, strict_pow, half_w, dp, v):
  p3 = cong(Bool, Bool, M.pow_use_legacy(strict_pow, True{}), False{},
    b => Nat.is_le(M.pow_target_select(b, half_w, 1n+dp), v),
    pow_use_legacy_dp_true(strict_pow))
  ({==}, ({==}, p3))

# Law 13: pow_plasma_capped_and_monotone
def Laws.pow_plasma_capped_and_monotone(d1, d2, dpp, max_pow, hle):
  (nat_min_mono(max_pow, max_pow, Nat.div(d1, 1n+dpp), Nat.div(d2, 1n+dpp),
     Arith.nat_le_refl(max_pow), nat_div_mono_l(d1, d2, dpp, hle)),
   nat_min_le_l(max_pow, Nat.div(d2, 1n+dpp)))

# =============================================================================
# Section 4: ComputeBasePlasma, ValidPrice & HigherPrice (Laws 14-18)
# =============================================================================

# Law 14: compute_base_plasma_spec
law compute_base_plasma_pure_fused_aux:
  for +base: Nat
  for fused: Nat
  for pow_p: Nat
  for pf: Nat
  for pw: Nat
  {M.compute_base_plasma(False{}, base, fused, 0n, pow_p, pf, pw) == M.BS{base, 0n} : M.BaseSplit}

def compute_base_plasma_pure_fused_aux(base, fused, pow_p, pf, pw):
  match fused:
    case 0n:
      {==}
    case 1n+_:
      {==}

law compute_base_plasma_pure_pow_aux:
  for +base: Nat
  for diff: Nat
  for pow_p: Nat
  for pf: Nat
  for pw: Nat
  for hpos: {Nat.is_lt(0n, diff) == True{} : Bool}
  {M.compute_base_plasma(False{}, base, 0n, diff, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit}

def compute_base_plasma_pure_pow_aux(base, diff, pow_p, pf, pw, hpos):
  match diff:
    case 0n:
      Arith.absurd({M.compute_base_plasma(False{}, base, 0n, 0n, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit},
        Arith.bool_false_ne_true(hpos))
    case 1n+_:
      {==}

law base_plasma_mixed_div_conserves:
  for +denom: Nat
  for +f: Nat
  for +p: Nat
  for +base: Nat
  for heq: {Nat.add(f, p) == denom : Nat}
  {Nat.add(M.bs_bf(M.base_plasma_mixed_div(denom, f, p, base)),
     M.bs_bw(M.base_plasma_mixed_div(denom, f, p, base))) == base : Nat}

def base_plasma_mixed_div_conserves(denom, f, p, base, heq):
  match denom:
    case 0n:
      {==}
    case 1n+dp:
      h_f_le_d = Equal.trans(Bool, Nat.is_le(f, 1n+dp), Nat.is_le(f, Nat.add(f, p)), True{},
        cong(Nat, Bool, 1n+dp, Nat.add(f, p), y => Nat.is_le(f, y), Equal.sym(Nat, Nat.add(f, p), 1n+dp, heq)),
        Arith.nat_le_add_r(f, p))
      h_fb_le = Equal.trans(Bool,
        Nat.is_le(Nat.mul(f, base), Nat.mul(base, 1n+dp)),
        Nat.is_le(Nat.mul(f, base), Nat.mul(1n+dp, base)),
        True{},
        cong(Nat, Bool, Nat.mul(base, 1n+dp), Nat.mul(1n+dp, base), y => Nat.is_le(Nat.mul(f, base), y), Arith.mul_comm(base, 1n+dp)),
        Arith.nat_mul_le_compat_r(f, 1n+dp, base, h_f_le_d))
      h_bf_le = nat_div_le_of_le_mul(Nat.mul(f, base), base, dp, h_fb_le)
      nat_sub_add_cancel_of_le(base, Nat.div(Nat.mul(f, base), 1n+dp), h_bf_le)

law compute_base_plasma_conserves_aux:
  for +base: Nat
  for +fused: Nat
  for +diff: Nat
  for +pow_p: Nat
  for +pf: Nat
  for +pw: Nat
  {Nat.add(
     M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
     M.bs_bw(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw))) == base : Nat}

def compute_base_plasma_conserves_aux(base, fused, diff, pow_p, pf, pw):
  match fused diff:
    case _ 0n:
      Arith.add_zero_r(base)
    case 0n 1n+_:
      {==}
    case 1n+fp 1n+_:
      +f = Nat.mul(1n+fp, pw)
      +p = Nat.mul(pow_p, pf)
      base_plasma_mixed_div_conserves(Nat.add(f, p), f, p, base, {==})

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

law mixed_bounds_div:
  for denom: Nat
  for +f: Nat
  for +p: Nat
  for +base: Nat
  for hpos: {Nat.is_lt(0n, denom) == True{} : Bool}
  {Nat.is_le(Nat.mul(M.bs_bf(M.base_plasma_mixed_div(denom, f, p, base)), denom), Nat.mul(f, base)) == True{} : Bool}
  & {Nat.is_lt(Nat.mul(f, base), Nat.mul(1n+M.bs_bf(M.base_plasma_mixed_div(denom, f, p, base)), denom)) == True{} : Bool}

def mixed_bounds_div(denom, f, p, base, hpos):
  match denom:
    case 0n:
      Arith.absurd(
        {Nat.is_le(Nat.mul(0n, 0n), Nat.mul(f, base)) == True{} : Bool}
        & {Nat.is_lt(Nat.mul(f, base), Nat.mul(1n, 0n)) == True{} : Bool},
        Arith.bool_false_ne_true(hpos))
    case 1n+dp:
      div_floor_bounds(Nat.mul(f, base), dp)

law compute_base_plasma_mixed_bounds_aux:
  for +base: Nat
  for +fused: Nat
  for +diff: Nat
  for +pow_p: Nat
  for +pf: Nat
  for +pw: Nat
  for hf: {Nat.is_lt(0n, fused) == True{} : Bool}
  for hd: {Nat.is_lt(0n, diff) == True{} : Bool}
  for hpos: {Nat.is_lt(0n, Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf))) == True{} : Bool}
  {Nat.is_le(
     Nat.mul(M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
             Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf))),
     Nat.mul(Nat.mul(fused, pw), base)) == True{} : Bool}
  & {Nat.is_lt(
       Nat.mul(Nat.mul(fused, pw), base),
       Nat.mul(1n+M.bs_bf(M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw)),
               Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf)))) == True{} : Bool}

def compute_base_plasma_mixed_bounds_aux(base, fused, diff, pow_p, pf, pw, hf, hd, hpos):
  match fused diff:
    case 0n d0:
      Arith.absurd(
        {Nat.is_le(
           Nat.mul(M.bs_bf(M.compute_base_plasma(False{}, base, 0n, d0, pow_p, pf, pw)),
                   Nat.add(Nat.mul(0n, pw), Nat.mul(pow_p, pf))),
           Nat.mul(Nat.mul(0n, pw), base)) == True{} : Bool}
        & {Nat.is_lt(
             Nat.mul(Nat.mul(0n, pw), base),
             Nat.mul(1n+M.bs_bf(M.compute_base_plasma(False{}, base, 0n, d0, pow_p, pf, pw)),
                     Nat.add(Nat.mul(0n, pw), Nat.mul(pow_p, pf)))) == True{} : Bool},
        Arith.bool_false_ne_true(hf))
    case 1n+fp 0n:
      Arith.absurd(
        {Nat.is_le(
           Nat.mul(M.bs_bf(M.compute_base_plasma(False{}, base, 1n+fp, 0n, pow_p, pf, pw)),
                   Nat.add(Nat.mul(1n+fp, pw), Nat.mul(pow_p, pf))),
           Nat.mul(Nat.mul(1n+fp, pw), base)) == True{} : Bool}
        & {Nat.is_lt(
             Nat.mul(Nat.mul(1n+fp, pw), base),
             Nat.mul(1n+M.bs_bf(M.compute_base_plasma(False{}, base, 1n+fp, 0n, pow_p, pf, pw)),
                     Nat.add(Nat.mul(1n+fp, pw), Nat.mul(pow_p, pf)))) == True{} : Bool},
        Arith.bool_false_ne_true(hd))
    case 1n+fp 1n+dp:
      +f = Nat.mul(1n+fp, pw)
      +p = Nat.mul(pow_p, pf)
      mixed_bounds_div(Nat.add(f, p), f, p, base, hpos)

law compute_base_plasma_mixed_zero_denom_aux:
  for +base: Nat
  for +fused: Nat
  for +diff: Nat
  for +pow_p: Nat
  for +pf: Nat
  for +pw: Nat
  for hf: {Nat.is_lt(0n, fused) == True{} : Bool}
  for hd: {Nat.is_lt(0n, diff) == True{} : Bool}
  for hz: {Nat.add(Nat.mul(fused, pw), Nat.mul(pow_p, pf)) == 0n : Nat}
  {M.compute_base_plasma(False{}, base, fused, diff, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit}

def compute_base_plasma_mixed_zero_denom_aux(base, fused, diff, pow_p, pf, pw, hf, hd, hz):
  match fused diff:
    case 0n d0:
      Arith.absurd(
        {M.compute_base_plasma(False{}, base, 0n, d0, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit},
        Arith.bool_false_ne_true(hf))
    case 1n+fp 0n:
      Arith.absurd(
        {M.compute_base_plasma(False{}, base, 1n+fp, 0n, pow_p, pf, pw) == M.BS{0n, base} : M.BaseSplit},
        Arith.bool_false_ne_true(hd))
    case 1n+fp 1n+dp:
      +f = Nat.mul(1n+fp, pw)
      +p = Nat.mul(pow_p, pf)
      cong(Nat, M.BaseSplit, Nat.add(f, p), 0n, d => M.base_plasma_mixed_div(d, f, p, base), hz)

def Laws.compute_base_plasma_spec(base, fused, diff, pow_p, pf, pw):
  ({==},
   (compute_base_plasma_pure_fused_aux(base, fused, pow_p, pf, pw),
    (hdiff => compute_base_plasma_pure_pow_aux(base, diff, pow_p, pf, pw, hdiff),
     (compute_base_plasma_conserves_aux(base, fused, diff, pow_p, pf, pw),
      (hf => hd => hz => compute_base_plasma_mixed_zero_denom_aux(base, fused, diff, pow_p, pf, pw, hf, hd, hz),
       hf => hd => hpos => compute_base_plasma_mixed_bounds_aux(base, fused, diff, pow_p, pf, pw, hf, hd, hpos))))))

# Law 15: valid_price_monotone
def Laws.valid_price_monotone(base, f1, f2, w1, w2, pf, pw, scale_b, scale_p, hf, hw, hok):
  hpv = Arith.nat_add_le_compat(
    Nat.mul(f1, pw), Nat.mul(f2, pw),
    Nat.mul(w1, pf), Nat.mul(w2, pf),
    Arith.nat_mul_le_compat_r(f1, f2, pw, hf),
    Arith.nat_mul_le_compat_r(w1, w2, pf, hw))
  Arith.nat_le_trans(
    M.valid_price_rhs(base, pf, pw, scale_b, scale_p),
    Nat.mul(M.price_value(f1, w1, pf, pw), scale_b),
    Nat.mul(M.price_value(f2, w2, pf, pw), scale_b),
    hok,
    Arith.nat_mul_le_compat_r(M.price_value(f1, w1, pf, pw), M.price_value(f2, w2, pf, pw), scale_b, hpv))

# Law 16: valid_price_uses_pre_mul_truncation
def Laws.valid_price_uses_pre_mul_truncation(base, fused, pow_p, pf, pw, scale_b, scale_p, heq):
  +rhs = Nat.mul(Nat.div(Nat.mul(scale_b, pf), scale_p), Nat.mul(pw, base))
  Equal.trans(Bool,
    M.valid_price_cmp(rhs, Nat.mul(M.price_value(fused, pow_p, pf, pw), scale_b)),
    M.valid_price_cmp(rhs, rhs),
    True{},
    cong(Nat, Bool, Nat.mul(M.price_value(fused, pow_p, pf, pw), scale_b), rhs,
      x => M.valid_price_cmp(rhs, x), heq),
    Arith.nat_le_refl(rhs))

# Laws 17, 18: HigherPrice order & scale-invariance laws
law cmp_swap:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == GT{} : Cmp}
  {Nat.cmp(b, a) == LT{} : Cmp}

def cmp_swap(a, b, h):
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
      cmp_swap(ap, bp, h)

law cmp_gt_of_price_higher:
  for c: Cmp
  for h: {M.cmp_to_price_cmp(c) == M.PriceHigher{} : M.PriceCmp}
  {c == GT{} : Cmp}

def cmp_gt_of_price_higher(c, h):
  match c:
    case GT{}:
      {==}
    case EQ{}:
      Arith.absurd({EQ{} == GT{} : Cmp},
        Arith.bool_false_ne_true(cong(M.PriceCmp, Bool, M.PriceSame{}, M.PriceHigher{},
          x => M.price_cmp_eq(x, M.PriceHigher{}), h)))
    case LT{}:
      Arith.absurd({LT{} == GT{} : Cmp},
        Arith.bool_false_ne_true(cong(M.PriceCmp, Bool, M.PriceWorse{}, M.PriceHigher{},
          x => M.price_cmp_eq(x, M.PriceHigher{}), h)))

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

law cmp_swap_lt_gt:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == LT{} : Cmp}
  {Nat.cmp(b, a) == GT{} : Cmp}

def cmp_swap_lt_gt(a, b, h):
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
      cmp_swap_lt_gt(ap, bp, h)

law cmp_mul_cancel_l_step:
  for c: Cmp
  for +kp: Nat
  for +x: Nat
  for +y: Nat
  for hc: {Nat.cmp(x, y) == c : Cmp}
  {Nat.cmp(Nat.mul(1n+kp, x), Nat.mul(1n+kp, y)) == c : Cmp}

def cmp_mul_cancel_l_step(c, kp, x, y, hc):
  match c:
    case EQ{}:
      xy = Arith.nat_eq_to_equal(x, y, cong(Cmp, Bool, Nat.cmp(x, y), EQ{}, z => Cmp.is_eq(z), hc))
      Equal.trans(Cmp,
        Nat.cmp(Nat.mul(1n+kp, x), Nat.mul(1n+kp, y)),
        Nat.cmp(Nat.mul(1n+kp, x), Nat.mul(1n+kp, x)),
        EQ{},
        cong(Nat, Cmp, y, x, t => Nat.cmp(Nat.mul(1n+kp, x), Nat.mul(1n+kp, t)), Equal.sym(Nat, x, y, xy)),
        Arith.cmp_refl(Nat.mul(1n+kp, x)))
    case LT{}:
      hlt = nat_mul_lt_compat_l(kp, x, y, cong(Cmp, Bool, Nat.cmp(x, y), LT{}, z => Cmp.is_lt(z), hc))
      cmp_lt_of_is_lt(Nat.cmp(Nat.mul(1n+kp, x), Nat.mul(1n+kp, y)), hlt)
    case GT{}:
      hlt_yx = nat_mul_lt_compat_l(kp, y, x,
        cong(Cmp, Bool, Nat.cmp(y, x), LT{}, z => Cmp.is_lt(z), cmp_swap(x, y, hc)))
      cmp_swap_lt_gt(Nat.mul(1n+kp, y), Nat.mul(1n+kp, x),
        cmp_lt_of_is_lt(Nat.cmp(Nat.mul(1n+kp, y), Nat.mul(1n+kp, x)), hlt_yx))

def Laws.higher_price_ratio_exact_and_scale_invariant(pv_a, b_a, pv_b, b_b, kp):
  +k = {1n+kp : Nat}
  e_l = Arith.mul_assoc(k, pv_a, b_b)
  e_r = Equal.trans(Nat, Nat.mul(pv_b, Nat.mul(k, b_a)), Nat.mul(Nat.mul(k, b_a), pv_b), Nat.mul(k, Nat.mul(pv_b, b_a)),
    Arith.mul_comm(pv_b, Nat.mul(k, b_a)),
    Equal.trans(Nat, Nat.mul(Nat.mul(k, b_a), pv_b), Nat.mul(k, Nat.mul(b_a, pv_b)), Nat.mul(k, Nat.mul(pv_b, b_a)),
      Arith.mul_assoc(k, b_a, pv_b),
      cong(Nat, Nat, Nat.mul(b_a, pv_b), Nat.mul(pv_b, b_a), t => Nat.mul(k, t), Arith.mul_comm(b_a, pv_b))))
  e_cmp = Equal.trans(Cmp,
    Nat.cmp(Nat.mul(Nat.mul(k, pv_a), b_b), Nat.mul(pv_b, Nat.mul(k, b_a))),
    Nat.cmp(Nat.mul(k, Nat.mul(pv_a, b_b)), Nat.mul(k, Nat.mul(pv_b, b_a))),
    Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)),
    Equal.trans(Cmp,
      Nat.cmp(Nat.mul(Nat.mul(k, pv_a), b_b), Nat.mul(pv_b, Nat.mul(k, b_a))),
      Nat.cmp(Nat.mul(k, Nat.mul(pv_a, b_b)), Nat.mul(pv_b, Nat.mul(k, b_a))),
      Nat.cmp(Nat.mul(k, Nat.mul(pv_a, b_b)), Nat.mul(k, Nat.mul(pv_b, b_a))),
      cong(Nat, Cmp, Nat.mul(Nat.mul(k, pv_a), b_b), Nat.mul(k, Nat.mul(pv_a, b_b)),
        x => Nat.cmp(x, Nat.mul(pv_b, Nat.mul(k, b_a))), e_l),
      cong(Nat, Cmp, Nat.mul(pv_b, Nat.mul(k, b_a)), Nat.mul(k, Nat.mul(pv_b, b_a)),
        y => Nat.cmp(Nat.mul(k, Nat.mul(pv_a, b_b)), y), e_r)),
    cmp_mul_cancel_l_step(Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)), kp,
      Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a), {==}))
  p2 = cong(Cmp, M.PriceCmp,
    Nat.cmp(Nat.mul(Nat.mul(k, pv_a), b_b), Nat.mul(pv_b, Nat.mul(k, b_a))),
    Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)),
    c => M.cmp_to_price_cmp(c), e_cmp)
  (hlt =>
     hgt = cmp_swap_lt_gt(Nat.mul(pv_b, b_a), Nat.mul(pv_a, b_b),
       cmp_lt_of_is_lt(Nat.cmp(Nat.mul(pv_b, b_a), Nat.mul(pv_a, b_b)), hlt))
     cong(Cmp, M.PriceCmp, Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)), GT{}, c => M.cmp_to_price_cmp(c), hgt),
   p2)

# Law 38: higher_price_transitive
law mul_abc_reassoc:
  for +x: Nat
  for +y: Nat
  for +z: Nat
  {Nat.mul(Nat.mul(x, y), z) == Nat.mul(y, Nat.mul(x, z)) : Nat}

def mul_abc_reassoc(x, y, z):
  Equal.trans(Nat, Nat.mul(Nat.mul(x, y), z), Nat.mul(Nat.mul(y, x), z), Nat.mul(y, Nat.mul(x, z)),
    cong(Nat, Nat, Nat.mul(x, y), Nat.mul(y, x), t => Nat.mul(t, z), Arith.mul_comm(x, y)),
    Arith.mul_assoc(y, x, z))

law higher_price_trans_go:
  for +b_a: Nat
  for +b_c: Nat
  for +pv_a: Nat
  for +pv_b: Nat
  for +bbp: Nat
  for +pv_c: Nat
  for hlt_ab: {Nat.is_lt(Nat.mul(pv_b, b_a), Nat.mul(pv_a, 1n+bbp)) == True{} : Bool}
  for hlt_bc: {Nat.is_lt(Nat.mul(pv_c, 1n+bbp), Nat.mul(pv_b, b_c)) == True{} : Bool}
  {M.higher_price(pv_a, b_a, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp}

def higher_price_trans_go(b_a, b_c, pv_a, pv_b, bbp, pv_c, hlt_ab, hlt_bc):
  match b_a b_c:
    case 0n 0n:
      +b_b = {1n+bbp : Nat}
      h0 = Equal.trans(Bool, Nat.is_lt(Nat.mul(pv_c, b_b), 0n), Nat.is_lt(Nat.mul(pv_c, b_b), Nat.mul(pv_b, 0n)), True{},
        cong(Nat, Bool, 0n, Nat.mul(pv_b, 0n), y => Nat.is_lt(Nat.mul(pv_c, b_b), y),
          Equal.sym(Nat, Nat.mul(pv_b, 0n), 0n, Arith.mul_zero_r(pv_b))), hlt_bc)
      Arith.absurd({M.higher_price(pv_a, 0n, pv_c, 0n) == M.PriceHigher{} : M.PriceCmp},
        Arith.nat_lt_not_le(Nat.mul(pv_c, b_b), 0n, h0, Arith.nat_le_zero(Nat.mul(pv_c, b_b))))
    case 0n 1n+bcp:
      +b_b = {1n+bbp : Nat}
      # pv_b * 0 == 0 < pv_a * b_b -> pv_a >= 1 -> 0 < pv_a * (1+bcp)
      h_ab0 = Equal.trans(Bool, Nat.is_lt(0n, Nat.mul(pv_a, b_b)), Nat.is_lt(Nat.mul(pv_b, 0n), Nat.mul(pv_a, b_b)), True{},
        cong(Nat, Bool, 0n, Nat.mul(pv_b, 0n), x => Nat.is_lt(x, Nat.mul(pv_a, b_b)),
          Equal.sym(Nat, Nat.mul(pv_b, 0n), 0n, Arith.mul_zero_r(pv_b))), hlt_ab)
      h_pva_pos = nat_mul_lt_cancel_l(b_b, 0n, pv_a,
        Equal.trans(Bool, Nat.is_lt(Nat.mul(b_b, 0n), Nat.mul(b_b, pv_a)), Nat.is_lt(0n, Nat.mul(pv_a, b_b)), True{},
          Equal.trans(Bool, Nat.is_lt(Nat.mul(b_b, 0n), Nat.mul(b_b, pv_a)), Nat.is_lt(0n, Nat.mul(b_b, pv_a)), Nat.is_lt(0n, Nat.mul(pv_a, b_b)),
            cong(Nat, Bool, Nat.mul(b_b, 0n), 0n, x => Nat.is_lt(x, Nat.mul(b_b, pv_a)), Arith.mul_zero_r(b_b)),
            cong(Nat, Bool, Nat.mul(b_b, pv_a), Nat.mul(pv_a, b_b), y => Nat.is_lt(0n, y), Arith.mul_comm(b_b, pv_a))), h_ab0))
      h_lt_ac = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(pv_c, 0n), Nat.mul(pv_a, 1n+bcp)),
        Nat.is_lt(0n, Nat.mul(pv_a, 1n+bcp)),
        True{},
        cong(Nat, Bool, Nat.mul(pv_c, 0n), 0n, x => Nat.is_lt(x, Nat.mul(pv_a, 1n+bcp)), Arith.mul_zero_r(pv_c)),
        nat_mul_pos(pv_a, 1n+bcp, h_pva_pos, {==}))
      hgt = cmp_swap_lt_gt(Nat.mul(pv_c, 0n), Nat.mul(pv_a, 1n+bcp),
        cmp_lt_of_is_lt(Nat.cmp(Nat.mul(pv_c, 0n), Nat.mul(pv_a, 1n+bcp)), h_lt_ac))
      cong(Cmp, M.PriceCmp, Nat.cmp(Nat.mul(pv_a, 1n+bcp), Nat.mul(pv_c, 0n)), GT{}, c => M.cmp_to_price_cmp(c), hgt)
    case 1n+bap 0n:
      +b_b = {1n+bbp : Nat}
      h0 = Equal.trans(Bool, Nat.is_lt(Nat.mul(pv_c, b_b), 0n), Nat.is_lt(Nat.mul(pv_c, b_b), Nat.mul(pv_b, 0n)), True{},
        cong(Nat, Bool, 0n, Nat.mul(pv_b, 0n), y => Nat.is_lt(Nat.mul(pv_c, b_b), y),
          Equal.sym(Nat, Nat.mul(pv_b, 0n), 0n, Arith.mul_zero_r(pv_b))), hlt_bc)
      Arith.absurd({M.higher_price(pv_a, 1n+bap, pv_c, 0n) == M.PriceHigher{} : M.PriceCmp},
        Arith.nat_lt_not_le(Nat.mul(pv_c, b_b), 0n, h0, Arith.nat_le_zero(Nat.mul(pv_c, b_b))))
    case 1n+bap 1n+bcp:
      +b_b = {1n+bbp : Nat}
      +ba1 = {1n+bap : Nat}
      +bc1 = {1n+bcp : Nat}
      # (pv_c * b_b) * ba1 < (pv_b * bc1) * ba1 == (pv_b * ba1) * bc1 < (pv_a * b_b) * bc1
      s1 = nat_mul_lt_compat_r(Nat.mul(pv_c, b_b), Nat.mul(pv_b, bc1), bap, hlt_bc)
      s2 = nat_mul_lt_compat_r(Nat.mul(pv_b, ba1), Nat.mul(pv_a, b_b), bcp, hlt_ab)
      e_mid = Equal.trans(Nat,
        Nat.mul(Nat.mul(pv_b, bc1), ba1),
        Nat.mul(pv_b, Nat.mul(bc1, ba1)),
        Nat.mul(Nat.mul(pv_b, ba1), bc1),
        Arith.mul_assoc(pv_b, bc1, ba1),
        Equal.trans(Nat,
          Nat.mul(pv_b, Nat.mul(bc1, ba1)),
          Nat.mul(pv_b, Nat.mul(ba1, bc1)),
          Nat.mul(Nat.mul(pv_b, ba1), bc1),
          cong(Nat, Nat, Nat.mul(bc1, ba1), Nat.mul(ba1, bc1), t => Nat.mul(pv_b, t), Arith.mul_comm(bc1, ba1)),
          Equal.sym(Nat, Nat.mul(Nat.mul(pv_b, ba1), bc1), Nat.mul(pv_b, Nat.mul(ba1, bc1)), Arith.mul_assoc(pv_b, ba1, bc1))))
      s12 = nat_lt_trans(
        Nat.mul(Nat.mul(pv_c, b_b), ba1),
        Nat.mul(Nat.mul(pv_b, ba1), bc1),
        Nat.mul(Nat.mul(pv_a, b_b), bc1),
        Equal.trans(Bool,
          Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(Nat.mul(pv_b, ba1), bc1)),
          Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(Nat.mul(pv_b, bc1), ba1)),
          True{},
          cong(Nat, Bool, Nat.mul(Nat.mul(pv_b, ba1), bc1), Nat.mul(Nat.mul(pv_b, bc1), ba1),
            y => Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), y), Equal.sym(Nat, Nat.mul(Nat.mul(pv_b, bc1), ba1), Nat.mul(Nat.mul(pv_b, ba1), bc1), e_mid)),
          s1),
        s2)
      s_bb = Equal.trans(Bool,
        Nat.is_lt(Nat.mul(b_b, Nat.mul(pv_c, ba1)), Nat.mul(b_b, Nat.mul(pv_a, bc1))),
        Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(Nat.mul(pv_a, b_b), bc1)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(Nat.mul(b_b, Nat.mul(pv_c, ba1)), Nat.mul(b_b, Nat.mul(pv_a, bc1))),
          Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(b_b, Nat.mul(pv_a, bc1))),
          Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(Nat.mul(pv_a, b_b), bc1)),
          cong(Nat, Bool, Nat.mul(b_b, Nat.mul(pv_c, ba1)), Nat.mul(Nat.mul(pv_c, b_b), ba1),
            x => Nat.is_lt(x, Nat.mul(b_b, Nat.mul(pv_a, bc1))),
            Equal.sym(Nat, Nat.mul(Nat.mul(pv_c, b_b), ba1), Nat.mul(b_b, Nat.mul(pv_c, ba1)), mul_abc_reassoc(pv_c, b_b, ba1))),
          cong(Nat, Bool, Nat.mul(b_b, Nat.mul(pv_a, bc1)), Nat.mul(Nat.mul(pv_a, b_b), bc1),
            y => Nat.is_lt(Nat.mul(Nat.mul(pv_c, b_b), ba1), y),
            Equal.sym(Nat, Nat.mul(Nat.mul(pv_a, b_b), bc1), Nat.mul(b_b, Nat.mul(pv_a, bc1)), mul_abc_reassoc(pv_a, b_b, bc1)))),
        s12)
      h_lt_ac = nat_mul_lt_cancel_l(b_b, Nat.mul(pv_c, ba1), Nat.mul(pv_a, bc1), s_bb)
      hgt = cmp_swap_lt_gt(Nat.mul(pv_c, ba1), Nat.mul(pv_a, bc1),
        cmp_lt_of_is_lt(Nat.cmp(Nat.mul(pv_c, ba1), Nat.mul(pv_a, bc1)), h_lt_ac))
      cong(Cmp, M.PriceCmp, Nat.cmp(Nat.mul(pv_a, bc1), Nat.mul(pv_c, ba1)), GT{}, c => M.cmp_to_price_cmp(c), hgt)

law higher_price_trans_pos:
  for +pv_a: Nat
  for +b_a: Nat
  for +pv_b: Nat
  for +bbp: Nat
  for +pv_c: Nat
  for +b_c: Nat
  for hab: {M.higher_price(pv_a, b_a, pv_b, 1n+bbp) == M.PriceHigher{} : M.PriceCmp}
  for hbc: {M.higher_price(pv_b, 1n+bbp, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp}
  {M.higher_price(pv_a, b_a, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp}

def higher_price_trans_pos(pv_a, b_a, pv_b, bbp, pv_c, b_c, hab, hbc):
  +b_b = {1n+bbp : Nat}
  hlt_ab = cong(Cmp, Bool, Nat.cmp(Nat.mul(pv_b, b_a), Nat.mul(pv_a, b_b)), LT{}, c => Cmp.is_lt(c),
    cmp_swap(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a),
      cmp_gt_of_price_higher(Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)), hab)))
  hlt_bc = cong(Cmp, Bool, Nat.cmp(Nat.mul(pv_c, b_b), Nat.mul(pv_b, b_c)), LT{}, c => Cmp.is_lt(c),
    cmp_swap(Nat.mul(pv_b, b_c), Nat.mul(pv_c, b_b),
      cmp_gt_of_price_higher(Nat.cmp(Nat.mul(pv_b, b_c), Nat.mul(pv_c, b_b)), hbc)))
  higher_price_trans_go(b_a, b_c, pv_a, pv_b, bbp, pv_c, hlt_ab, hlt_bc)

law higher_price_trans_gen:
  for +pv_a: Nat
  for +b_a: Nat
  for +pv_b: Nat
  for +b_b: Nat
  for +pv_c: Nat
  for +b_c: Nat
  for hpos: {Nat.is_lt(0n, b_b) == True{} : Bool}
  for hab: {M.higher_price(pv_a, b_a, pv_b, b_b) == M.PriceHigher{} : M.PriceCmp}
  for hbc: {M.higher_price(pv_b, b_b, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp}
  {M.higher_price(pv_a, b_a, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp}

def higher_price_trans_gen(pv_a, b_a, pv_b, b_b, pv_c, b_c, hpos, hab, hbc):
  match b_b:
    case 0n:
      Arith.absurd({M.higher_price(pv_a, b_a, pv_c, b_c) == M.PriceHigher{} : M.PriceCmp},
        Arith.bool_false_ne_true(hpos))
    case 1n+bbp:
      higher_price_trans_pos(pv_a, b_a, pv_b, bbp, pv_c, b_c, hab, hbc)

# Law 17: higher_price_strict_order
def Laws.higher_price_strict_order(pv_a, b_a, pv_b, b_b, pv_c, b_c):
  p_irrefl = cong(Cmp, M.PriceCmp, Nat.cmp(Nat.mul(pv_a, b_a), Nat.mul(pv_a, b_a)), EQ{},
    c => M.cmp_to_price_cmp(c), Arith.cmp_refl(Nat.mul(pv_a, b_a)))
  (p_irrefl,
   (h =>
      hgt = cmp_gt_of_price_higher(Nat.cmp(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a)), h)
      cong(Cmp, M.PriceCmp, Nat.cmp(Nat.mul(pv_b, b_a), Nat.mul(pv_a, b_b)), LT{},
        c => M.cmp_to_price_cmp(c), cmp_swap(Nat.mul(pv_a, b_b), Nat.mul(pv_b, b_a), hgt)),
    hpos => hab => hbc => higher_price_trans_gen(pv_a, b_a, pv_b, b_b, pv_c, b_c, hpos, hab, hbc)))

# =============================================================================
# Section 5: Euclidean NextResourcePrice Control Law (Laws 19-21)
# =============================================================================

# Helpers for NextResourcePrice bounds, direction & negative FloorDiv step-down
law next_price_noop_aux:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for denom: Nat
  for min_price: Nat
  for heq: {u == t : Nat}
  {M.next_resource_price(p, u, t, max_pct, denom, min_price) == p : Nat}

def next_price_noop_aux(p, u, t, max_pct, denom, min_price, heq):
  %Equal.sym(Nat, u, t, heq) : {M.next_resource_price(p, _, t, max_pct, denom, min_price) == p : Nat}
  %sym_t(Nat.is_eq(t, t), Arith.nat_eq_refl(t)) : {
    M.next_price_dispatch(_, p, t, t, max_pct, denom, min_price) == p : Nat}
  {==}

law next_price_floor_step:
  for eqb: Bool
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for denom: Nat
  for +min_price: Nat
  for hp: {Nat.is_le(min_price, p) == True{} : Bool}
  {Nat.is_le(min_price, M.next_price_dispatch(eqb, p, u, t, max_pct, denom, min_price)) == True{} : Bool}

def next_price_floor_step(eqb, p, u, t, max_pct, denom, min_price, hp):
  match eqb:
    case True{}:
      hp
    case False{}:
      p1 = M.next_price_compute_p1(Nat.is_lt(t, u), p, u, t, denom)
      clamped = M.next_price_clamp_max(M.next_price_clamp_min(p1, M.next_price_pmin(p, max_pct)), M.next_price_pmax(p, max_pct))
      nat_max_ge_l(min_price, clamped)

law next_price_up_pmax_aux:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for denom: Nat
  for +min_price: Nat
  for hgt: {Nat.is_lt(t, u) == True{} : Bool}
  {Nat.is_le(
     M.next_resource_price(p, u, t, max_pct, denom, min_price),
     M.nat_max(min_price, M.next_price_pmax(p, max_pct))) == True{} : Bool}

def next_price_up_pmax_aux(p, u, t, max_pct, denom, min_price, hgt):
  hne = nat_eq_false_of_gt(u, t, hgt)
  %sym_f(Nat.is_eq(u, t), hne) : {
    Nat.is_le(M.next_price_dispatch(_, p, u, t, max_pct, denom, min_price),
      M.nat_max(min_price, M.next_price_pmax(p, max_pct))) == True{} : Bool}
  +p1 = M.next_price_compute_p1(Nat.is_lt(t, u), p, u, t, denom)
  +p_min = M.next_price_pmin(p, max_pct)
  +p_max = M.next_price_pmax(p, max_pct)
  nat_max_mono(min_price, min_price,
    M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max), p_max,
    Arith.nat_le_refl(min_price),
    nat_min_le_r(M.next_price_clamp_min(p1, p_min), p_max))

law next_price_down_pmin_aux:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for denom: Nat
  for +min_price: Nat
  for hlt: {Nat.is_lt(u, t) == True{} : Bool}
  for hord: {Nat.is_le(M.next_price_pmin(p, max_pct), M.next_price_pmax(p, max_pct)) == True{} : Bool}
  {Nat.is_le(
     M.nat_max(min_price, M.next_price_pmin(p, max_pct)),
     M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool}

def next_price_down_pmin_aux(p, u, t, max_pct, denom, min_price, hlt, hord):
  hne = nat_eq_false_of_lt(u, t, hlt)
  %sym_f(Nat.is_eq(u, t), hne) : {
    Nat.is_le(M.nat_max(min_price, M.next_price_pmin(p, max_pct)),
      M.next_price_dispatch(_, p, u, t, max_pct, denom, min_price)) == True{} : Bool}
  +p1 = M.next_price_compute_p1(Nat.is_lt(t, u), p, u, t, denom)
  +p_min = M.next_price_pmin(p, max_pct)
  +p_max = M.next_price_pmax(p, max_pct)
  h_ge_pmin = nat_min_glb(p_min, M.next_price_clamp_min(p1, p_min), p_max,
    nat_max_ge_r(p1, p_min), hord)
  nat_max_mono(min_price, min_price, p_min, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max),
    Arith.nat_le_refl(min_price), h_ge_pmin)

law next_price_up_ge_aux:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for +denom: Nat
  for +min_price: Nat
  for hgt: {Nat.is_lt(t, u) == True{} : Bool}
  for hle_max: {Nat.is_le(p, M.next_price_pmax(p, max_pct)) == True{} : Bool}
  {Nat.is_le(p, M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool}

def next_price_up_ge_aux(p, u, t, max_pct, denom, min_price, hgt, hle_max):
  dup_k(Bool, Nat.is_lt(t, u), True{},
    {Nat.is_le(p, M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool}, hgt)(hg1 => hg2 =>
      hne = nat_eq_false_of_gt(u, t, hg1)
      %sym_f(Nat.is_eq(u, t), hne) : {Nat.is_le(p, M.next_price_dispatch(_, p, u, t, max_pct, denom, min_price)) == True{} : Bool}
      %sym_t(Nat.is_lt(t, u), hg2) : {
        Nat.is_le(p, M.next_price_apply_floor(min_price,
          M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(_, p, u, t, denom), M.next_price_pmin(p, max_pct)),
            M.next_price_pmax(p, max_pct)))) == True{} : Bool}
      +delta = Nat.div(Nat.div(Nat.mul(Nat.sub(u, t), p), t), denom)
      +p1 = M.next_price_step_up_apply(p, delta)
      +p_min = M.next_price_pmin(p, max_pct)
      +p_max = M.next_price_pmax(p, max_pct)
      h_p_le_p1 = Arith.nat_le_add_r(p, delta)
      h_p_le_c1 = Arith.nat_le_trans(p, p1, M.next_price_clamp_min(p1, p_min), h_p_le_p1, nat_max_ge_l(p1, p_min))
      h_p_le_c2 = nat_min_glb(p, M.next_price_clamp_min(p1, p_min), p_max, h_p_le_c1, hle_max)
      Arith.nat_le_trans(p, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max),
        M.next_price_apply_floor(min_price, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max)),
        h_p_le_c2,
        nat_max_ge_r(min_price, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max))))

law ceil_div_pos_ge_one:
  for +x: Nat
  for +bp: Nat
  {Nat.is_lt(0n, Arith.ceil_div(1n+x, 1n+bp)) == True{} : Bool}

def ceil_div_pos_ge_one(x, bp):
  +d = {1n+bp : Nat}
  +num = Nat.add(1n+x, bp)
  h_d_le_num = Equal.trans(Bool,
    Nat.is_le(1n+bp, 1n+Nat.add(x, bp)),
    Nat.is_le(bp, Nat.add(x, bp)),
    True{},
    {==},
    Equal.trans(Bool, Nat.is_le(bp, Nat.add(x, bp)), Nat.is_le(bp, Nat.add(bp, x)), True{},
      cong(Nat, Bool, Nat.add(x, bp), Nat.add(bp, x), y => Nat.is_le(bp, y), Arith.add_comm(x, bp)),
      Arith.nat_le_add_r(bp, x)))
  h_ge1 = nat_div_ge_one_of_le(num, bp, h_d_le_num)
  Equal.trans(Bool, Nat.is_lt(0n, Nat.div(num, d)), Nat.is_le(1n, Nat.div(num, d)), True{},
    Arith.nat_lt_to_succ_le(0n, Nat.div(num, d)), h_ge1)

law ceil_div_zero_l:
  for +b: Nat
  {Arith.ceil_div(0n, b) == 0n : Nat}

def ceil_div_zero_l(b):
  match b:
    case 0n:
      {==}
    case 1n+bp:
      Arith.div_small(bp, bp, Arith.nat_lt_succ_self(bp))

law neg_div_neg_of_nat:
  for a: Nat
  for +b: Nat
  {M.next_price_neg_div(Arith.Int.neg_of_nat(a), b) == Arith.Int.neg_of_nat(Arith.ceil_div(a, b)) : Arith.Int}

def neg_div_neg_of_nat(a, b):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+bp:
      Equal.trans(Arith.Int,
        Arith.Pos{Nat.div(0n, 1n+bp)},
        Arith.Pos{0n},
        Arith.Int.neg_of_nat(Arith.ceil_div(0n, 1n+bp)),
        cong(Nat, Arith.Int, Nat.div(0n, 1n+bp), 0n, x => Arith.Pos{x}, Arith.div_small(0n, bp, {==})),
        cong(Nat, Arith.Int, 0n, Arith.ceil_div(0n, 1n+bp), x => Arith.Int.neg_of_nat(x),
          Equal.sym(Nat, Arith.ceil_div(0n, 1n+bp), 0n, ceil_div_zero_l(1n+bp))))
    case 1n+_ _:
      {==}

law int_add_clamp0_neg_of_nat:
  for +p: Nat
  for n: Nat
  {M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(n)) == Nat.sub(p, n) : Nat}

def int_add_clamp0_neg_of_nat(p, n):
  match n:
    case 0n:
      Equal.trans(Nat, Nat.add(p, 0n), p, Nat.sub(p, 0n), Arith.add_zero_r(p),
        Equal.sym(Nat, Nat.sub(p, 0n), p, Arith.sub_zero_r(p)))
    case 1n+_:
      {==}

law int_add_clamp0_neg_le:
  for +p: Nat
  for +n: Nat
  {Nat.is_le(M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(n)), p) == True{} : Bool}

def int_add_clamp0_neg_le(p, n):
  Equal.trans(Bool,
    Nat.is_le(M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(n)), p),
    Nat.is_le(Nat.sub(p, n), p),
    True{},
    cong(Nat, Bool, M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(n)), Nat.sub(p, n),
      x => Nat.is_le(x, p), int_add_clamp0_neg_of_nat(p, n)),
    nat_sub_le_self(p, n))

law step_down_p1_le_p:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +denom: Nat
  {Nat.is_le(M.next_price_compute_p1(False{}, p, u, t, denom), p) == True{} : Bool}

def step_down_p1_le_p(p, u, t, denom):
  +dt = Nat.sub(t, u)
  +c1 = Arith.ceil_div(Nat.mul(dt, p), t)
  +c2 = Arith.ceil_div(c1, denom)
  e1 = neg_div_neg_of_nat(Nat.mul(dt, p), t)
  e2 = Equal.trans(Arith.Int,
    M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), denom),
    M.next_price_neg_div(Arith.Int.neg_of_nat(c1), denom),
    Arith.Int.neg_of_nat(c2),
    cong(Arith.Int, Arith.Int, M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), Arith.Int.neg_of_nat(c1),
      x => M.next_price_neg_div(x, denom), e1),
    neg_div_neg_of_nat(c1, denom))
  Equal.trans(Bool,
    Nat.is_le(M.int_add_nat_clamp0(p, M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), denom)), p),
    Nat.is_le(M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(c2)), p),
    True{},
    cong(Arith.Int, Bool,
      M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), denom),
      Arith.Int.neg_of_nat(c2),
      d => Nat.is_le(M.int_add_nat_clamp0(p, d), p), e2),
    int_add_clamp0_neg_le(p, c2))

law next_price_down_le_aux:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for +denom: Nat
  for +min_price: Nat
  for hlt: {Nat.is_lt(u, t) == True{} : Bool}
  for hmin: {Nat.is_le(min_price, p) == True{} : Bool}
  for hpmin: {Nat.is_le(M.next_price_pmin(p, max_pct), p) == True{} : Bool}
  {Nat.is_le(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool}

def next_price_down_le_aux(p, u, t, max_pct, denom, min_price, hlt, hmin, hpmin):
  dup_k(Bool, Nat.is_lt(u, t), True{},
    {Nat.is_le(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool}, hlt)(hl1 => hl2 =>
      hne = nat_eq_false_of_lt(u, t, hl1)
      ht_lt_u_f = Arith.nat_lt_false_of_le(t, u, Arith.nat_lt_implies_le(u, t, hl2))
      %sym_f(Nat.is_eq(u, t), hne) : {Nat.is_le(M.next_price_dispatch(_, p, u, t, max_pct, denom, min_price), p) == True{} : Bool}
      %sym_f(Nat.is_lt(t, u), ht_lt_u_f) : {
        Nat.is_le(M.next_price_apply_floor(min_price,
          M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(_, p, u, t, denom), M.next_price_pmin(p, max_pct)),
            M.next_price_pmax(p, max_pct))), p) == True{} : Bool}
      +p1 = M.next_price_compute_p1(False{}, p, u, t, denom)
      +p_min = M.next_price_pmin(p, max_pct)
      +p_max = M.next_price_pmax(p, max_pct)
      h_c1_le_p = nat_max_lub(p1, p_min, p, step_down_p1_le_p(p, u, t, denom), hpmin)
      h_c2_le_p = Arith.nat_le_trans(M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max),
        M.next_price_clamp_min(p1, p_min), p,
        nat_min_le_l(M.next_price_clamp_min(p1, p_min), p_max), h_c1_le_p)
      nat_max_lub(min_price, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max), p, hmin, h_c2_le_p))

# Law 20: next_price_exact_step_down_formula (proved before Law 19 so Law 19 uses it)
def Laws.next_price_exact_step_down_formula(pp, u, tp, dp, hlt):
  +p = {1n+pp : Nat}
  +t = {1n+tp : Nat}
  +d = {1n+dp : Nat}
  +dt = Nat.sub(t, u)
  +c1 = Arith.ceil_div(Nat.mul(dt, p), t)
  +c2 = Arith.ceil_div(c1, d)
  e1 = neg_div_neg_of_nat(Nat.mul(dt, p), t)
  e2 = Equal.trans(Arith.Int,
    M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), d),
    M.next_price_neg_div(Arith.Int.neg_of_nat(c1), d),
    Arith.Int.neg_of_nat(c2),
    cong(Arith.Int, Arith.Int, M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), Arith.Int.neg_of_nat(c1),
      x => M.next_price_neg_div(x, d), e1),
    neg_div_neg_of_nat(c1, d))
  Equal.trans(Nat,
    M.int_add_nat_clamp0(p, M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), d)),
    M.int_add_nat_clamp0(p, Arith.Int.neg_of_nat(c2)),
    Nat.sub(p, c2),
    cong(Arith.Int, Nat,
      M.next_price_neg_div(M.next_price_neg_div(Arith.Int.neg_of_nat(Nat.mul(dt, p)), t), d),
      Arith.Int.neg_of_nat(c2),
      x => M.int_add_nat_clamp0(p, x), e2),
    int_add_clamp0_neg_of_nat(p, c2))

law ceil_div_pos_of_pos:
  for a: Nat
  for +bp: Nat
  for ha: {Nat.is_lt(0n, a) == True{} : Bool}
  {Nat.is_lt(0n, Arith.ceil_div(a, 1n+bp)) == True{} : Bool}

def ceil_div_pos_of_pos(a, bp, ha):
  match a:
    case 0n:
      Arith.absurd({Nat.is_lt(0n, Arith.ceil_div(0n, 1n+bp)) == True{} : Bool}, Arith.bool_false_ne_true(ha))
    case 1n+ap:
      ceil_div_pos_ge_one(ap, bp)

law nat_sub_lt_of_pos:
  for +ap: Nat
  for b: Nat
  for hb: {Nat.is_lt(0n, b) == True{} : Bool}
  {Nat.is_lt(Nat.sub(1n+ap, b), 1n+ap) == True{} : Bool}

def nat_sub_lt_of_pos(ap, b, hb):
  match b:
    case 0n:
      Arith.absurd({Nat.is_lt(1n+ap, 1n+ap) == True{} : Bool}, Arith.bool_false_ne_true(hb))
    case 1n+bp:
      nat_sub_lt_self(ap, bp)

law next_price_down_strict_pos:
  for +pp: Nat
  for +u: Nat
  for +tp: Nat
  for +max_pct: Nat
  for +dp: Nat
  for +min_price: Nat
  for hlt: {Nat.is_lt(u, 1n+tp) == True{} : Bool}
  for hmin: {Nat.is_lt(min_price, 1n+pp) == True{} : Bool}
  for hpmin: {Nat.is_lt(M.next_price_pmin(1n+pp, max_pct), 1n+pp) == True{} : Bool}
  {Nat.is_lt(M.next_resource_price(1n+pp, u, 1n+tp, max_pct, 1n+dp, min_price), 1n+pp) == True{} : Bool}

def next_price_down_strict_pos(pp, u, tp, max_pct, dp, min_price, hlt, hmin, hpmin):
  +p = {1n+pp : Nat}
  +t = {1n+tp : Nat}
  +d = {1n+dp : Nat}
  dup_k(Bool, Nat.is_lt(u, t), True{},
    {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, d, min_price), p) == True{} : Bool}, hlt)(hl1 => hl23 =>
      dup_k(Bool, Nat.is_lt(u, t), True{},
        {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, d, min_price), p) == True{} : Bool}, hl23)(hl2 => hl34 =>
          dup_k(Bool, Nat.is_lt(u, t), True{},
            {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, d, min_price), p) == True{} : Bool}, hl34)(hl3 => hl4 =>
              hne = nat_eq_false_of_lt(u, t, hl1)
              ht_lt_u_f = Arith.nat_lt_false_of_le(t, u, Arith.nat_lt_implies_le(u, t, hl2))
              %sym_f(Nat.is_eq(u, t), hne) : {Nat.is_lt(M.next_price_dispatch(_, p, u, t, max_pct, d, min_price), p) == True{} : Bool}
              %sym_f(Nat.is_lt(t, u), ht_lt_u_f) : {
                Nat.is_lt(M.next_price_apply_floor(min_price,
                  M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(_, p, u, t, d), M.next_price_pmin(p, max_pct)),
                    M.next_price_pmax(p, max_pct))), p) == True{} : Bool}
              +dt = Nat.sub(t, u)
              +c1 = Arith.ceil_div(Nat.mul(dt, p), t)
              +c2 = Arith.ceil_div(c1, d)
              h_dt_pos = nat_sub_pos_of_lt(u, t, hl3)
              h_mul_pos = nat_mul_pos(dt, p, h_dt_pos, {==})
              h_c1_pos = ceil_div_pos_of_pos(Nat.mul(dt, p), tp, h_mul_pos)
              h_c2_pos = ceil_div_pos_of_pos(c1, dp, h_c1_pos)
              h_sub_lt = nat_sub_lt_of_pos(pp, c2, h_c2_pos)
              +p1 = M.next_price_compute_p1(False{}, p, u, t, d)
              e_p1 = Laws.next_price_exact_step_down_formula(pp, u, tp, dp, hl4)
              h_p1_lt = Equal.trans(Bool, Nat.is_lt(p1, p), Nat.is_lt(Nat.sub(p, c2), p), True{},
                cong(Nat, Bool, p1, Nat.sub(p, c2), x => Nat.is_lt(x, p), e_p1), h_sub_lt)
              +p_min = M.next_price_pmin(p, max_pct)
              +p_max = M.next_price_pmax(p, max_pct)
              h_c1_lt = nat_max_lt(p1, p_min, p, h_p1_lt, hpmin)
              h_c2_lt = Arith.nat_le_trans_lt(M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max),
                M.next_price_clamp_min(p1, p_min), p,
                nat_min_le_l(M.next_price_clamp_min(p1, p_min), p_max), h_c1_lt)
              nat_max_lt(min_price, M.next_price_clamp_max(M.next_price_clamp_min(p1, p_min), p_max), p, hmin, h_c2_lt))))

law next_price_down_strict_gen:
  for +p: Nat
  for +u: Nat
  for +t: Nat
  for +max_pct: Nat
  for +denom: Nat
  for +min_price: Nat
  for hlt: {Nat.is_lt(u, t) == True{} : Bool}
  for hdpos: {Nat.is_lt(0n, denom) == True{} : Bool}
  for hmin: {Nat.is_lt(min_price, p) == True{} : Bool}
  for hpmin: {Nat.is_lt(M.next_price_pmin(p, max_pct), p) == True{} : Bool}
  {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool}

def next_price_down_strict_gen(p, u, t, max_pct, denom, min_price, hlt, hdpos, hmin, hpmin):
  match p t denom:
    case 0n t0 d0:
      Arith.absurd({Nat.is_lt(M.next_resource_price(0n, u, t0, max_pct, d0, min_price), 0n) == True{} : Bool},
        nat_lt_zero_absurd(min_price, hmin))
    case 1n+pp 0n d0:
      Arith.absurd({Nat.is_lt(M.next_resource_price(1n+pp, u, 0n, max_pct, d0, min_price), 1n+pp) == True{} : Bool},
        nat_lt_zero_absurd(u, hlt))
    case 1n+pp 1n+tp 0n:
      Arith.absurd({Nat.is_lt(M.next_resource_price(1n+pp, u, 1n+tp, max_pct, 0n, min_price), 1n+pp) == True{} : Bool},
        Arith.bool_false_ne_true(hdpos))
    case 1n+pp 1n+tp 1n+dp:
      next_price_down_strict_pos(pp, u, tp, max_pct, dp, min_price, hlt, hmin, hpmin)

# Law 19: next_price_bounds_and_direction
def Laws.next_price_bounds_and_direction(p, u, t, max_pct, denom, min_price):
  (heq => next_price_noop_aux(p, u, t, max_pct, denom, min_price, heq),
   (hp => next_price_floor_step(Nat.is_eq(u, t), p, u, t, max_pct, denom, min_price, hp),
    (hgt =>
       dup_k(Bool, Nat.is_lt(t, u), True{},
         {Nat.is_le(
            M.next_resource_price(p, u, t, max_pct, denom, min_price),
            M.nat_max(min_price, M.next_price_pmax(p, max_pct))) == True{} : Bool}
         & ({Nat.is_le(p, M.next_price_pmax(p, max_pct)) == True{} : Bool} ->
            {Nat.is_le(p, M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool}),
         hgt)(hg1 => hg2 =>
           (next_price_up_pmax_aux(p, u, t, max_pct, denom, min_price, hg1),
            hle_max => next_price_up_ge_aux(p, u, t, max_pct, denom, min_price, hg2, hle_max))),
     hlt =>
       dup_k(Bool, Nat.is_lt(u, t), True{},
         ({Nat.is_le(M.next_price_pmin(p, max_pct), M.next_price_pmax(p, max_pct)) == True{} : Bool} ->
          {Nat.is_le(
             M.nat_max(min_price, M.next_price_pmin(p, max_pct)),
             M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool})
         & ({Nat.is_le(min_price, p) == True{} : Bool} ->
            {Nat.is_le(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
            {Nat.is_le(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool})
         & ({Nat.is_lt(0n, denom) == True{} : Bool} ->
            {Nat.is_lt(min_price, p) == True{} : Bool} ->
            {Nat.is_lt(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
            {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool}),
         hlt)(hl1 => hl23 =>
           dup_k(Bool, Nat.is_lt(u, t), True{},
             ({Nat.is_le(M.next_price_pmin(p, max_pct), M.next_price_pmax(p, max_pct)) == True{} : Bool} ->
              {Nat.is_le(
                 M.nat_max(min_price, M.next_price_pmin(p, max_pct)),
                 M.next_resource_price(p, u, t, max_pct, denom, min_price)) == True{} : Bool})
             & ({Nat.is_le(min_price, p) == True{} : Bool} ->
                {Nat.is_le(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
                {Nat.is_le(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool})
             & ({Nat.is_lt(0n, denom) == True{} : Bool} ->
                {Nat.is_lt(min_price, p) == True{} : Bool} ->
                {Nat.is_lt(M.next_price_pmin(p, max_pct), p) == True{} : Bool} ->
                {Nat.is_lt(M.next_resource_price(p, u, t, max_pct, denom, min_price), p) == True{} : Bool}),
             hl23)(hl2 => hl3 =>
               (hord => next_price_down_pmin_aux(p, u, t, max_pct, denom, min_price, hl1, hord),
                (hmin => hpmin => next_price_down_le_aux(p, u, t, max_pct, denom, min_price, hl2, hmin, hpmin),
                 hdpos => hmin => hpmin => next_price_down_strict_gen(p, u, t, max_pct, denom, min_price, hl3, hdpos, hmin, hpmin))))))))

# Law 21: next_price_step_up_monotone_in_usage
def Laws.next_price_step_up_monotone_in_usage(p, u1, u2, tp, max_pct, dp, min_price, h1, h12):
  +t = {1n+tp : Nat}
  +d = {1n+dp : Nat}
  dup_k(Bool, Nat.is_lt(t, u1), True{},
    {Nat.is_le(M.next_resource_price(p, u1, t, max_pct, d, min_price),
       M.next_resource_price(p, u2, t, max_pct, d, min_price)) == True{} : Bool}, h1)(h1a => h1bc =>
      dup_k(Bool, Nat.is_lt(t, u1), True{},
        {Nat.is_le(M.next_resource_price(p, u1, t, max_pct, d, min_price),
           M.next_resource_price(p, u2, t, max_pct, d, min_price)) == True{} : Bool}, h1bc)(h1b => h1c =>
          dup_k(Bool, Nat.is_le(u1, u2), True{},
            {Nat.is_le(M.next_resource_price(p, u1, t, max_pct, d, min_price),
               M.next_resource_price(p, u2, t, max_pct, d, min_price)) == True{} : Bool}, h12)(hu1 => hu2 =>
              h2 = Arith.nat_lt_trans_le(t, u1, u2, h1c, hu1)
              dup_k(Bool, Nat.is_lt(t, u2), True{},
                {Nat.is_le(M.next_resource_price(p, u1, t, max_pct, d, min_price),
                   M.next_resource_price(p, u2, t, max_pct, d, min_price)) == True{} : Bool}, h2)(h2a => h2b =>
                  hne1 = nat_eq_false_of_gt(u1, t, h1a)
                  hne2 = nat_eq_false_of_gt(u2, t, h2a)
                  %sym_f(Nat.is_eq(u1, t), hne1) : {
                    Nat.is_le(M.next_price_dispatch(_, p, u1, t, max_pct, d, min_price),
                      M.next_price_dispatch(Nat.is_eq(u2, t), p, u2, t, max_pct, d, min_price)) == True{} : Bool}
                  %sym_f(Nat.is_eq(u2, t), hne2) : {
                    Nat.is_le(M.next_price_dispatch(False{}, p, u1, t, max_pct, d, min_price),
                      M.next_price_dispatch(_, p, u2, t, max_pct, d, min_price)) == True{} : Bool}
                  %sym_t(Nat.is_lt(t, u1), h1b) : {
                    Nat.is_le(
                      M.next_price_apply_floor(min_price, M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(_, p, u1, t, d), M.next_price_pmin(p, max_pct)), M.next_price_pmax(p, max_pct))),
                      M.next_price_apply_floor(min_price, M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(Nat.is_lt(t, u2), p, u2, t, d), M.next_price_pmin(p, max_pct)), M.next_price_pmax(p, max_pct)))) == True{} : Bool}
                  %sym_t(Nat.is_lt(t, u2), h2b) : {
                    Nat.is_le(
                      M.next_price_apply_floor(min_price, M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(True{}, p, u1, t, d), M.next_price_pmin(p, max_pct)), M.next_price_pmax(p, max_pct))),
                      M.next_price_apply_floor(min_price, M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(_, p, u2, t, d), M.next_price_pmin(p, max_pct)), M.next_price_pmax(p, max_pct)))) == True{} : Bool}
                  h_du = nat_sub_mono_l(u1, u2, t, hu2)
                  h_mul = Arith.nat_mul_le_compat_r(Nat.sub(u1, t), Nat.sub(u2, t), p, h_du)
                  h_n1 = nat_div_mono_l(Nat.mul(Nat.sub(u1, t), p), Nat.mul(Nat.sub(u2, t), p), tp, h_mul)
                  h_del = nat_div_mono_l(Nat.div(Nat.mul(Nat.sub(u1, t), p), t), Nat.div(Nat.mul(Nat.sub(u2, t), p), t), dp, h_n1)
                  h_p1 = Arith.nat_add_le_compat_l(p,
                    Nat.div(Nat.div(Nat.mul(Nat.sub(u1, t), p), t), d),
                    Nat.div(Nat.div(Nat.mul(Nat.sub(u2, t), p), t), d), h_del)
                  +p_min = M.next_price_pmin(p, max_pct)
                  +p_max = M.next_price_pmax(p, max_pct)
                  h_c1 = nat_max_mono(M.next_price_compute_p1(True{}, p, u1, t, d), M.next_price_compute_p1(True{}, p, u2, t, d),
                    p_min, p_min, h_p1, Arith.nat_le_refl(p_min))
                  h_c2 = nat_min_mono(
                    M.next_price_clamp_min(M.next_price_compute_p1(True{}, p, u1, t, d), p_min),
                    M.next_price_clamp_min(M.next_price_compute_p1(True{}, p, u2, t, d), p_min),
                    p_max, p_max, h_c1, Arith.nat_le_refl(p_max))
                  nat_max_mono(min_price, min_price,
                    M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(True{}, p, u1, t, d), p_min), p_max),
                    M.next_price_clamp_max(M.next_price_clamp_min(M.next_price_compute_p1(True{}, p, u2, t, d), p_min), p_max),
                    Arith.nat_le_refl(min_price), h_c2)))))

# =============================================================================
# Section 6: DynamicPlasmaSpork Gates & PlasmaVariables (Laws 22-24)
# =============================================================================

# Law 22: spork_activation_iff_and_delay
law spork_active_iff:
  for h: Nat
  for act: Bool
  for eh: Nat
  {M.is_spork_active(h, M.Spork{act, eh}) ==
   Bool.and(act, Bool.and(Nat.is_le(2n, h), Nat.is_le(eh, h))) : Bool}

def spork_active_iff(h, act, eh):
  match h act:
    case 0n False{}:
      {==}
    case 0n True{}:
      {==}
    case 1n+0n False{}:
      {==}
    case 1n+0n True{}:
      {==}
    case 1n+1n+_ False{}:
      {==}
    case 1n+1n+hp True{}:
      cong(Bool, Bool, True{}, Nat.is_le(0n, hp),
        b => Bool.and(b, Nat.is_le(eh, 2n+hp)),
        Equal.sym(Bool, Nat.is_le(0n, hp), True{}, Arith.nat_le_zero(hp)))

def Laws.spork_activation_iff_and_delay(h, act, eh, cur_h):
  (spork_active_iff(h, act, eh), ({==}, {==}))

# Law 23: spork_activation_irreversible
def Laws.spork_activation_irreversible(cur_h, eh):
  ({==}, {==})

# Law 24: plasma_vars_valid_implies_target_sum_le_max_base
def Laws.plasma_vars_valid_implies_target_sum_le_max_base(min_mb, max_mb, mb, ft, pt, mp, dn, hok):
  +c_mb = Bool.and(Nat.is_le(min_mb, mb), Nat.is_le(mb, max_mb))
  +c_ft = Bool.and(Nat.is_le(1n, ft), Nat.is_le(ft, mb))
  +c_pt = Bool.and(Nat.is_le(1n, pt), M.plasma_vars_pow_bound(mb, ft, pt))
  +c_mp = Bool.and(Nat.is_le(1n, mp), Nat.is_le(mp, 100n))
  +c_dn = Bool.and(Nat.is_le(1n, dn), Nat.is_le(dn, 100n))
  r1 = Arith.bool_and_elim_r(c_mb, Bool.and(c_ft, Bool.and(c_pt, Bool.and(c_mp, c_dn))), hok)
  and_k(c_ft, Bool.and(c_pt, Bool.and(c_mp, c_dn)),
    {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
    & {Nat.is_le(1n, ft) == True{} : Bool}
    & {Nat.is_le(1n, pt) == True{} : Bool}
    & {Nat.is_le(mp, 100n) == True{} : Bool}
    & {Nat.is_le(dn, 100n) == True{} : Bool}, r1)(h_ft => r2 =>
      and_k(c_pt, Bool.and(c_mp, c_dn),
        {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
        & {Nat.is_le(1n, ft) == True{} : Bool}
        & {Nat.is_le(1n, pt) == True{} : Bool}
        & {Nat.is_le(mp, 100n) == True{} : Bool}
        & {Nat.is_le(dn, 100n) == True{} : Bool}, r2)(h_pt => r3 =>
          and_k(c_mp, c_dn,
            {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
            & {Nat.is_le(1n, ft) == True{} : Bool}
            & {Nat.is_le(1n, pt) == True{} : Bool}
            & {Nat.is_le(mp, 100n) == True{} : Bool}
            & {Nat.is_le(dn, 100n) == True{} : Bool}, r3)(h_mp => h_dn =>
              and_k(Nat.is_le(1n, ft), Nat.is_le(ft, mb),
                {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
                & {Nat.is_le(1n, ft) == True{} : Bool}
                & {Nat.is_le(1n, pt) == True{} : Bool}
                & {Nat.is_le(mp, 100n) == True{} : Bool}
                & {Nat.is_le(dn, 100n) == True{} : Bool}, h_ft)(h_ft1 => h_ft_le =>
                  and_k(Nat.is_le(1n, pt), Nat.is_le(pt, Nat.sub(mb, ft)),
                    {Nat.is_le(Nat.add(ft, pt), mb) == True{} : Bool}
                    & {Nat.is_le(1n, ft) == True{} : Bool}
                    & {Nat.is_le(1n, pt) == True{} : Bool}
                    & {Nat.is_le(mp, 100n) == True{} : Bool}
                    & {Nat.is_le(dn, 100n) == True{} : Bool}, h_pt)(h_pt1 => h_pt_sub =>
                      h_sum = Arith.nat_add_le_of_le_sub(pt, ft, mb, h_ft_le, h_pt_sub)
                      h_mp_le = Arith.bool_and_elim_r(Nat.is_le(1n, mp), Nat.is_le(mp, 100n), h_mp)
                      h_dn_le = Arith.bool_and_elim_r(Nat.is_le(1n, dn), Nat.is_le(dn, 100n), h_dn)
                      (h_sum, (h_ft1, (h_pt1, (h_mp_le, h_dn_le)))))))))
