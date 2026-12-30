import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Phase 4B Constructive Proofs (`test/bend/rewards/PROOF.bend`)
#
# Complete constructive proofs for all 29 universal laws in LAWS.bend.
# Pure terminating proofs: zero escape hatches, zero holes, zero mutual recursion.

# =============================================================================
# Section 0: Core Equality, Boolean & Peano Arithmetic Helpers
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

law bool_or_true_l:
  for a: Bool
  for b: Bool
  for h: {a == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_l(a, b, h):
  match a:
    case True{}:
      {==}
    case False{}:
      Arith.absurd({Bool.or(False{}, b) == True{} : Bool}, Arith.bool_false_ne_true(h))

law bool_or_true_r:
  for a: Bool
  for b: Bool
  for h: {b == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_r(a, b, h):
  match a b:
    case True{} _:
      {==}
    case False{} True{}:
      {==}
    case False{} False{}:
      Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(h))

law bool_and_false_l:
  for a: Bool
  for b: Bool
  for h: {a == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_l(a, b, h):
  match a:
    case False{}:
      {==}
    case True{}:
      Arith.absurd({Bool.and(True{}, b) == False{} : Bool}, Arith.bool_true_ne_false(h))

law bool_and_false_r:
  for a: Bool
  for b: Bool
  for h: {b == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_r(a, b, h):
  match a b:
    case False{} _:
      {==}
    case True{} False{}:
      {==}
    case True{} True{}:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_true_ne_false(h))

law nat_eq_of_equal:
  for +a: Nat
  for +b: Nat
  for e: {a == b : Nat}
  {Nat.is_eq(a, b) == True{} : Bool}

def nat_eq_of_equal(a, b, e):
  %e : {Nat.is_eq(a, _) == True{} : Bool}
  Arith.nat_eq_refl(a)

law nat_le_add_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(b, Nat.add(a, b)) == True{} : Bool}

def nat_le_add_l(a, b):
  %Arith.add_comm(b, a) : {Nat.is_le(b, _) == True{} : Bool}
  Arith.nat_le_add_r(b, a)

law nat_le_antisym:
  for +a: Nat
  for +b: Nat
  for h1: {Nat.is_le(a, b) == True{} : Bool}
  for h2: {Nat.is_le(b, a) == True{} : Bool}
  {a == b : Nat}

def nat_le_antisym(a, b, h1, h2):
  match a b h1 h2:
    case 0n 0n _ _:
      {==}
    case 0n 1n+bp _ e:
      Arith.absurd({0n == 1n+bp : Nat}, Arith.bool_false_ne_true(e))
    case 1n+ap 0n e _:
      Arith.absurd({1n+ap == 0n : Nat}, Arith.bool_false_ne_true(e))
    case 1n+ap 1n+bp h1p h2p:
      cong(Nat, Nat, ap, bp, k => 1n+k, nat_le_antisym(ap, bp, h1p, h2p))

law nat_sub_zero_of_le:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.sub(a, b) == 0n : Nat}

def nat_sub_zero_of_le(a, b, h):
  match a b h:
    case 0n _ _:
      {==}
    case 1n+ap 0n e:
      Arith.absurd({Nat.sub(1n+ap, 0n) == 0n : Nat}, Arith.bool_false_ne_true(e))
    case 1n+ap 1n+bp hp:
      nat_sub_zero_of_le(ap, bp, hp)

law nat_min_le_l_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(M.nat_min_step(le, a, b), a) == True{} : Bool}

def nat_min_le_l_step(le, a, b, hle):
  match le hle:
    case True{} _:
      Arith.nat_le_refl(a)
    case False{} hf:
      Arith.nat_lt_implies_le(b, a, Arith.nat_le_false_implies_lt(a, b, hf))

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
  match le hle:
    case True{} ht:
      ht
    case False{} _:
      Arith.nat_le_refl(b)

law nat_min_le_r:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(M.nat_min(a, b), b) == True{} : Bool}

def nat_min_le_r(a, b):
  nat_min_le_r_step(Nat.is_le(a, b), a, b, {==})

law nat_max_ge_l_step:
  for le: Bool
  for +a: Nat
  for +b: Nat
  for hle: {Nat.is_le(a, b) == le : Bool}
  {Nat.is_le(a, M.nat_max_step(le, a, b)) == True{} : Bool}

def nat_max_ge_l_step(le, a, b, hle):
  match le hle:
    case True{} ht:
      ht
    case False{} _:
      Arith.nat_le_refl(a)

law nat_max_ge_l:
  for +a: Nat
  for +b: Nat
  {Nat.is_le(a, M.nat_max(a, b)) == True{} : Bool}

def nat_max_ge_l(a, b):
  nat_max_ge_l_step(Nat.is_le(a, b), a, b, {==})

law nat_min_eq_r_of_ge:
  for +a: Nat
  for +b: Nat
  for h: {Nat.is_le(b, a) == True{} : Bool}
  {M.nat_min(a, b) == b : Nat}

def nat_min_eq_r_of_ge_step(le: Bool, +a: Nat, +b: Nat, hle: {Nat.is_le(a, b) == le : Bool}, hge: {Nat.is_le(b, a) == True{} : Bool}) -> {M.nat_min_step(le, a, b) == b : Nat}:
  match le hle:
    case False{} _:
      {==}
    case True{} ht:
      nat_le_antisym(a, b, ht, hge)

def nat_min_eq_r_of_ge(a, b, h):
  nat_min_eq_r_of_ge_step(Nat.is_le(a, b), a, b, {==}, h)

law add_four_swap:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for +d: Nat
  {Nat.add(Nat.add(a, b), Nat.add(c, d)) == Nat.add(Nat.add(a, c), Nat.add(b, d)) : Nat}

def add_four_swap(a, b, c, d):
  Equal.trans(Nat,
    Nat.add(Nat.add(a, b), Nat.add(c, d)),
    Nat.add(a, Nat.add(b, Nat.add(c, d))),
    Nat.add(Nat.add(a, c), Nat.add(b, d)),
    Arith.add_assoc(a, b, Nat.add(c, d)),
    Equal.trans(Nat,
      Nat.add(a, Nat.add(b, Nat.add(c, d))),
      Nat.add(a, Nat.add(c, Nat.add(b, d))),
      Nat.add(Nat.add(a, c), Nat.add(b, d)),
      cong(Nat, Nat, Nat.add(b, Nat.add(c, d)), Nat.add(c, Nat.add(b, d)), x => Nat.add(a, x),
        Equal.trans(Nat,
          Nat.add(b, Nat.add(c, d)),
          Nat.add(Nat.add(b, c), d),
          Nat.add(c, Nat.add(b, d)),
          Equal.sym(Nat, Nat.add(Nat.add(b, c), d), Nat.add(b, Nat.add(c, d)), Arith.add_assoc(b, c, d)),
          Equal.trans(Nat,
            Nat.add(Nat.add(b, c), d),
            Nat.add(Nat.add(c, b), d),
            Nat.add(c, Nat.add(b, d)),
            cong(Nat, Nat, Nat.add(b, c), Nat.add(c, b), y => Nat.add(y, d), Arith.add_comm(b, c)),
            Arith.add_assoc(c, b, d)))),
      Equal.sym(Nat, Nat.add(Nat.add(a, c), Nat.add(b, d)), Nat.add(a, Nat.add(c, Nat.add(b, d))), Arith.add_assoc(a, c, Nat.add(b, d)))))

# Peano Division Helpers (building on common/arith.bend)

law nat_div_mul_le:
  for +a: Nat
  for +dp: Nat
  {Nat.is_le(Nat.mul(Nat.div(a, 1n+dp), 1n+dp), a) == True{} : Bool}

def nat_div_mul_le(a, dp):
  e_eucl = Arith.divmod_euclid(a, dp)
  %e_eucl : {Nat.is_le(Nat.mul(Nat.div(a, 1n+dp), 1n+dp), _) == True{} : Bool}
  Arith.nat_le_add_r(Nat.mul(Nat.div(a, 1n+dp), 1n+dp), Nat.mod(a, 1n+dp))

law nat_div_monotone:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for h: {Nat.is_le(a, b) == True{} : Bool}
  {Nat.is_le(Nat.div(a, 1n+dp), Nat.div(b, 1n+dp)) == True{} : Bool}

def nat_div_monotone(a, b, dp, h):
  Arith.nat_le_div_of_mul_le(Nat.div(a, 1n+dp), b, dp,
    Arith.nat_le_trans(Nat.mul(Nat.div(a, 1n+dp), 1n+dp), a, b, nat_div_mul_le(a, dp), h))

law nat_div_add_mul_gen:
  for +a: Nat
  for +k: Nat
  for +dp: Nat
  {Nat.div(Nat.add(Nat.mul(k, 1n+dp), a), 1n+dp) == Nat.add(k, Nat.div(a, 1n+dp)) : Nat}

def nat_div_add_mul_gen(a, k, dp):
  +d = {1n+dp : Nat}
  +qa = Nat.div(a, d)
  +ra = Nat.mod(a, d)
  e_eucl = Arith.divmod_euclid(a, dp)
  e_eq = Equal.trans(Nat,
    Nat.add(Nat.mul(k, d), a),
    Nat.add(Nat.mul(k, d), Nat.add(Nat.mul(qa, d), ra)),
    Nat.add(Nat.mul(Nat.add(k, qa), d), ra),
    cong(Nat, Nat, a, Nat.add(Nat.mul(qa, d), ra), x => Nat.add(Nat.mul(k, d), x),
      Equal.sym(Nat, Nat.add(Nat.mul(qa, d), ra), a, e_eucl)),
    Equal.trans(Nat,
      Nat.add(Nat.mul(k, d), Nat.add(Nat.mul(qa, d), ra)),
      Nat.add(Nat.add(Nat.mul(k, d), Nat.mul(qa, d)), ra),
      Nat.add(Nat.mul(Nat.add(k, qa), d), ra),
      Equal.sym(Nat, Nat.add(Nat.add(Nat.mul(k, d), Nat.mul(qa, d)), ra),
        Nat.add(Nat.mul(k, d), Nat.add(Nat.mul(qa, d), ra)),
        Arith.add_assoc(Nat.mul(k, d), Nat.mul(qa, d), ra)),
      cong(Nat, Nat, Nat.add(Nat.mul(k, d), Nat.mul(qa, d)), Nat.mul(Nat.add(k, qa), d),
        x => Nat.add(x, ra),
        Equal.sym(Nat, Nat.mul(Nat.add(k, qa), d), Nat.add(Nat.mul(k, d), Nat.mul(qa, d)), Arith.mul_add_distr_r(k, qa, d)))))
  Equal.trans(Nat,
    Nat.div(Nat.add(Nat.mul(k, d), a), d),
    Nat.div(Nat.add(Nat.mul(Nat.add(k, qa), d), ra), d),
    Nat.add(k, qa),
    cong(Nat, Nat, Nat.add(Nat.mul(k, d), a), Nat.add(Nat.mul(Nat.add(k, qa), d), ra), x => Nat.div(x, d), e_eq),
    Arith.div_add_mul(Nat.add(k, qa), ra, dp, Arith.divmod_rem_lt(a, dp)))

# Successor step for Euclidean division & remainder: (div(1+n, d), mod(1+n, d))
law divmod_succ_lt:
  for +n: Nat
  for +dp: Nat
  for h: {Nat.is_lt(1n+Nat.mod(n, 1n+dp), 1n+dp) == True{} : Bool}
  {Nat.div(1n+n, 1n+dp) == Nat.div(n, 1n+dp) : Nat}
  & {Nat.mod(1n+n, 1n+dp) == 1n+Nat.mod(n, 1n+dp) : Nat}

def divmod_succ_lt(n, dp, h):
  +d = {1n+dp : Nat}
  +q = Nat.div(n, d)
  +r = Nat.mod(n, d)
  e_eucl = Arith.divmod_euclid(n, dp)
  e_sn = Equal.trans(Nat,
    1n+n,
    1n+Nat.add(Nat.mul(q, d), r),
    Nat.add(Nat.mul(q, d), 1n+r),
    cong(Nat, Nat, n, Nat.add(Nat.mul(q, d), r), x => 1n+x, Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), n, e_eucl)),
    Equal.sym(Nat, Nat.add(Nat.mul(q, d), 1n+r), 1n+Nat.add(Nat.mul(q, d), r), Arith.add_succ_r(Nat.mul(q, d), r)))
  dup_k(Nat, 1n+n, Nat.add(Nat.mul(q, d), 1n+r),
    {Nat.div(1n+n, d) == q : Nat} & {Nat.mod(1n+n, d) == 1n+r : Nat}, e_sn)(esn1 => esn2 =>
      dup_k(Bool, Nat.is_lt(1n+r, d), True{},
        {Nat.div(1n+n, d) == q : Nat} & {Nat.mod(1n+n, d) == 1n+r : Nat}, h)(h1 => h2 =>
          (Equal.trans(Nat, Nat.div(1n+n, d), Nat.div(Nat.add(Nat.mul(q, d), 1n+r), d), q,
             cong(Nat, Nat, 1n+n, Nat.add(Nat.mul(q, d), 1n+r), x => Nat.div(x, d), esn1),
             Arith.div_add_mul(q, 1n+r, dp, h1)),
           Equal.trans(Nat, Nat.mod(1n+n, d), Nat.mod(Nat.add(Nat.mul(q, d), 1n+r), d), 1n+r,
             cong(Nat, Nat, 1n+n, Nat.add(Nat.mul(q, d), 1n+r), x => Nat.mod(x, d), esn2),
             Arith.mod_add_mul(q, 1n+r, dp, h2)))))

law divmod_succ_wrap:
  for +n: Nat
  for +dp: Nat
  for h: {Nat.is_lt(1n+Nat.mod(n, 1n+dp), 1n+dp) == False{} : Bool}
  {Nat.mod(n, 1n+dp) == dp : Nat}
  & {Nat.div(1n+n, 1n+dp) == 1n+Nat.div(n, 1n+dp) : Nat}
  & {Nat.mod(1n+n, 1n+dp) == 0n : Nat}

def divmod_succ_wrap(n, dp, h):
  +d = {1n+dp : Nat}
  +q = Nat.div(n, d)
  +r = Nat.mod(n, d)
  h_r_le_dp = Equal.trans(Bool,
    Nat.is_le(r, dp), Nat.is_lt(r, d), True{},
    Equal.sym(Bool, Nat.is_lt(r, d), Nat.is_le(r, dp), Arith.nat_lt_succ_le(r, dp)),
    Arith.divmod_rem_lt(n, dp))
  h_dp_le_r = Arith.nat_lt_false_implies_le(r, dp, h)
  e_r_dp = nat_le_antisym(r, dp, h_r_le_dp, h_dp_le_r)
  dup_k(Nat, r, dp,
    {r == dp : Nat} & {Nat.div(1n+n, d) == 1n+q : Nat} & {Nat.mod(1n+n, d) == 0n : Nat}, e_r_dp)(er1 => er2 =>
      e_eucl = Arith.divmod_euclid(n, dp)
      e_sn = Equal.trans(Nat,
        1n+n,
        Nat.add(Nat.mul(q, d), 1n+r),
        Nat.add(Nat.mul(1n+q, d), 0n),
        Equal.trans(Nat,
          1n+n,
          1n+Nat.add(Nat.mul(q, d), r),
          Nat.add(Nat.mul(q, d), 1n+r),
          cong(Nat, Nat, n, Nat.add(Nat.mul(q, d), r), x => 1n+x, Equal.sym(Nat, Nat.add(Nat.mul(q, d), r), n, e_eucl)),
          Equal.sym(Nat, Nat.add(Nat.mul(q, d), 1n+r), 1n+Nat.add(Nat.mul(q, d), r), Arith.add_succ_r(Nat.mul(q, d), r))),
        Equal.trans(Nat,
          Nat.add(Nat.mul(q, d), 1n+r),
          Nat.add(Nat.mul(q, d), d),
          Nat.add(Nat.mul(1n+q, d), 0n),
          cong(Nat, Nat, r, dp, x => Nat.add(Nat.mul(q, d), 1n+x), er2),
          Equal.trans(Nat,
            Nat.add(Nat.mul(q, d), d),
            Nat.mul(1n+q, d),
            Nat.add(Nat.mul(1n+q, d), 0n),
            Arith.add_comm(Nat.mul(q, d), d),
            Equal.sym(Nat, Nat.add(Nat.mul(1n+q, d), 0n), Nat.mul(1n+q, d), Arith.add_zero_r(Nat.mul(1n+q, d))))))
      dup_k(Nat, 1n+n, Nat.add(Nat.mul(1n+q, d), 0n),
        {r == dp : Nat} & {Nat.div(1n+n, d) == 1n+q : Nat} & {Nat.mod(1n+n, d) == 0n : Nat}, e_sn)(esn1 => esn2 =>
          (er1,
           (Equal.trans(Nat, Nat.div(1n+n, d), Nat.div(Nat.add(Nat.mul(1n+q, d), 0n), d), 1n+q,
              cong(Nat, Nat, 1n+n, Nat.add(Nat.mul(1n+q, d), 0n), x => Nat.div(x, d), esn1),
              Arith.div_add_mul(1n+q, 0n, dp, {==})),
            Equal.trans(Nat, Nat.mod(1n+n, d), Nat.mod(Nat.add(Nat.mul(1n+q, d), 0n), d), 0n,
              cong(Nat, Nat, 1n+n, Nat.add(Nat.mul(1n+q, d), 0n), x => Nat.mod(x, d), esn2),
              Arith.mod_add_mul(1n+q, 0n, dp, {==}))))))

# =============================================================================
# Section 1 Proofs: Emission Schedules & Pool Conservation (Laws 1-4)
# =============================================================================

# Law 1: znn_emission_schedule_bounds
law znn_units_at_tick_bounds:
  for t: Nat
  {Nat.is_le(3n, M.znn_units_at_tick(t)) == True{} : Bool}
  & {Nat.is_le(M.znn_units_at_tick(t), 10n) == True{} : Bool}

def znn_units_at_tick_bounds(t):
  match t:
    case 0n:
      ({==}, {==})
    case 1n:
      ({==}, {==})
    case 2n:
      ({==}, {==})
    case 3n:
      ({==}, {==})
    case 4n:
      ({==}, {==})
    case 5n:
      ({==}, {==})
    case 6n:
      ({==}, {==})
    case 7n:
      ({==}, {==})
    case 8n:
      ({==}, {==})
    case 9n:
      ({==}, {==})
    case 10n+_:
      ({==}, {==})

def znn_tick_excess(t: Nat) -> Nat:
  match t:
    case 0n:
      7n
    case 1n:
      3n
    case 2n:
      2n
    case 3n:
      4n
    case 4n:
      2n
    case 5n:
      1n
    case 6n:
      4n
    case 7n:
      1n
    case 8n:
      0n
    case 9n:
      4n
    case 10n+_:
      0n

def znn_tick_base_excess(t: Nat) -> Nat:
  match t:
    case 0n:
      0n
    case 1n:
      210n
    case 2n:
      300n
    case 3n:
      360n
    case 4n:
      480n
    case 5n:
      540n
    case 6n:
      570n
    case 7n:
      690n
    case 8n:
      720n
    case 9n:
      720n
    case 10n+_:
      840n

def znn_cum_excess_at(+t: Nat, r: Nat) -> Nat:
  Nat.add(znn_tick_base_excess(t), Nat.mul(znn_tick_excess(t), r))

law znn_units_eq_excess_plus_3:
  for t: Nat
  {M.znn_units_at_tick(t) == Nat.add(znn_tick_excess(t), 3n) : Nat}

def znn_units_eq_excess_plus_3(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n:
      {==}
    case 8n:
      {==}
    case 9n:
      {==}
    case 10n+_:
      {==}

law znn_cum_excess_succ_r:
  for +t: Nat
  for +r: Nat
  {Nat.add(znn_cum_excess_at(t, r), znn_tick_excess(t)) == znn_cum_excess_at(t, 1n+r) : Nat}

def znn_cum_excess_succ_r(t, r):
  +b = znn_tick_base_excess(t)
  +x = znn_tick_excess(t)
  Equal.trans(Nat,
    Nat.add(Nat.add(b, Nat.mul(x, r)), x),
    Nat.add(b, Nat.add(Nat.mul(x, r), x)),
    Nat.add(b, Nat.mul(x, 1n+r)),
    Arith.add_assoc(b, Nat.mul(x, r), x),
    cong(Nat, Nat, Nat.add(Nat.mul(x, r), x), Nat.mul(x, 1n+r), v => Nat.add(b, v),
      Equal.trans(Nat,
        Nat.add(Nat.mul(x, r), x),
        Nat.add(x, Nat.mul(x, r)),
        Nat.mul(x, 1n+r),
        Arith.add_comm(Nat.mul(x, r), x),
        Equal.sym(Nat, Nat.mul(x, 1n+r), Nat.add(x, Nat.mul(x, r)), Arith.mul_succ_r(x, r)))))

law znn_tick_wrap:
  for t: Nat
  {Nat.add(znn_cum_excess_at(t, 29n), znn_tick_excess(t)) == znn_cum_excess_at(1n+t, 0n) : Nat}

def znn_tick_wrap(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n:
      {==}
    case 8n:
      {==}
    case 9n:
      {==}
    case 10n+_:
      {==}

law znn_cum_step_excess_go:
  for lt: Bool
  for +np: Nat
  for hlt: {Nat.is_lt(1n+Nat.mod(np, 30n), 30n) == lt : Bool}
  {Nat.add(znn_cum_excess_at(Nat.div(np, 30n), Nat.mod(np, 30n)), znn_tick_excess(Nat.div(np, 30n))) ==
   znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)) : Nat}

def znn_cum_step_excess_go(lt, np, hlt):
  match lt hlt:
    case True{} ht:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +q1 = Nat.div(1n+np, 30n)
      +r1 = Nat.mod(1n+np, 30n)
      pair_k(
        {q1 == q : Nat}, {r1 == 1n+r : Nat},
        {Nat.add(znn_cum_excess_at(q, r), znn_tick_excess(q)) == znn_cum_excess_at(q1, r1) : Nat},
        divmod_succ_lt(np, 29n, ht),
        eq_q => eq_r =>
          Equal.trans(Nat,
            Nat.add(znn_cum_excess_at(q, r), znn_tick_excess(q)),
            znn_cum_excess_at(q, 1n+r),
            znn_cum_excess_at(q1, r1),
            znn_cum_excess_succ_r(q, r),
            Equal.trans(Nat,
              znn_cum_excess_at(q, 1n+r),
              znn_cum_excess_at(q1, 1n+r),
              znn_cum_excess_at(q1, r1),
              cong(Nat, Nat, q, q1, v => znn_cum_excess_at(v, 1n+r), Equal.sym(Nat, q1, q, eq_q)),
              cong(Nat, Nat, 1n+r, r1, v => znn_cum_excess_at(q1, v), Equal.sym(Nat, r1, 1n+r, eq_r)))))
    case False{} hf:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +q1 = Nat.div(1n+np, 30n)
      +r1 = Nat.mod(1n+np, 30n)
      pair_k(
        {r == 29n : Nat}, {q1 == 1n+q : Nat} & {r1 == 0n : Nat},
        {Nat.add(znn_cum_excess_at(q, r), znn_tick_excess(q)) == znn_cum_excess_at(q1, r1) : Nat},
        divmod_succ_wrap(np, 29n, hf),
        eq_r29 => p2 =>
          pair_k(
            {q1 == 1n+q : Nat}, {r1 == 0n : Nat},
            {Nat.add(znn_cum_excess_at(q, r), znn_tick_excess(q)) == znn_cum_excess_at(q1, r1) : Nat},
            p2,
            eq_q1 => eq_r0 =>
              Equal.trans(Nat,
                Nat.add(znn_cum_excess_at(q, r), znn_tick_excess(q)),
                Nat.add(znn_cum_excess_at(q, 29n), znn_tick_excess(q)),
                znn_cum_excess_at(q1, r1),
                cong(Nat, Nat, r, 29n, v => Nat.add(znn_cum_excess_at(q, v), znn_tick_excess(q)), eq_r29),
                Equal.trans(Nat,
                  Nat.add(znn_cum_excess_at(q, 29n), znn_tick_excess(q)),
                  znn_cum_excess_at(1n+q, 0n),
                  znn_cum_excess_at(q1, r1),
                  znn_tick_wrap(q),
                  Equal.trans(Nat,
                    znn_cum_excess_at(1n+q, 0n),
                    znn_cum_excess_at(q1, 0n),
                    znn_cum_excess_at(q1, r1),
                    cong(Nat, Nat, 1n+q, q1, v => znn_cum_excess_at(v, 0n), Equal.sym(Nat, q1, 1n+q, eq_q1)),
                    cong(Nat, Nat, 0n, r1, v => znn_cum_excess_at(q1, v), Equal.sym(Nat, r1, 0n, eq_r0)))))))

law znn_cum_units_exact:
  for +n: Nat
  {M.znn_cum_units(n) == Nat.add(znn_cum_excess_at(Nat.div(n, 30n), Nat.mod(n, 30n)), Nat.mul(3n, n)) : Nat}

def znn_cum_units_exact(n):
  match n:
    case 0n:
      {==}
    case 1n+np:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +ex = znn_cum_excess_at(q, r)
      +dx = znn_tick_excess(q)
      ih = znn_cum_units_exact(np)
      e_u = znn_units_eq_excess_plus_3(q)
      e1 = Equal.trans(Nat,
        Nat.add(M.znn_cum_units(np), M.znn_epoch_units(np)),
        Nat.add(Nat.add(ex, Nat.mul(3n, np)), M.znn_epoch_units(np)),
        Nat.add(Nat.add(ex, Nat.mul(3n, np)), Nat.add(dx, 3n)),
        cong(Nat, Nat, M.znn_cum_units(np), Nat.add(ex, Nat.mul(3n, np)), x => Nat.add(x, M.znn_epoch_units(np)), ih),
        cong(Nat, Nat, M.znn_epoch_units(np), Nat.add(dx, 3n), x => Nat.add(Nat.add(ex, Nat.mul(3n, np)), x), e_u))
      e2 = add_four_swap(ex, Nat.mul(3n, np), dx, 3n)
      e_3s = Equal.trans(Nat,
        Nat.add(Nat.mul(3n, np), 3n),
        Nat.add(3n, Nat.mul(3n, np)),
        Nat.mul(3n, 1n+np),
        Arith.add_comm(Nat.mul(3n, np), 3n),
        Equal.sym(Nat, Nat.mul(3n, 1n+np), Nat.add(3n, Nat.mul(3n, np)), Arith.mul_succ_r(3n, np)))
      e_ex = znn_cum_step_excess_go(Nat.is_lt(1n+r, 30n), np, {==})
      e3 = Equal.trans(Nat,
        Nat.add(Nat.add(ex, dx), Nat.add(Nat.mul(3n, np), 3n)),
        Nat.add(znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), Nat.add(Nat.mul(3n, np), 3n)),
        Nat.add(znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), Nat.mul(3n, 1n+np)),
        cong(Nat, Nat, Nat.add(ex, dx), znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)),
          x => Nat.add(x, Nat.add(Nat.mul(3n, np), 3n)), e_ex),
        cong(Nat, Nat, Nat.add(Nat.mul(3n, np), 3n), Nat.mul(3n, 1n+np),
          x => Nat.add(znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), x), e_3s))
      Equal.trans(Nat,
        Nat.add(M.znn_cum_units(np), M.znn_epoch_units(np)),
        Nat.add(Nat.add(ex, dx), Nat.add(Nat.mul(3n, np), 3n)),
        Nat.add(znn_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), Nat.mul(3n, 1n+np)),
        Equal.trans(Nat,
          Nat.add(M.znn_cum_units(np), M.znn_epoch_units(np)),
          Nat.add(Nat.add(ex, Nat.mul(3n, np)), Nat.add(dx, 3n)),
          Nat.add(Nat.add(ex, dx), Nat.add(Nat.mul(3n, np), 3n)),
          e1, e2),
        e3)

law znn_cum_excess_29_le_840:
  for t: Nat
  {Nat.is_le(znn_cum_excess_at(t, 29n), 840n) == True{} : Bool}

def znn_cum_excess_29_le_840(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n:
      {==}
    case 8n:
      {==}
    case 9n:
      {==}
    case 10n+_:
      {==}

law znn_cum_excess_le_840:
  for +t: Nat
  for +r: Nat
  for hlt: {Nat.is_lt(r, 30n) == True{} : Bool}
  {Nat.is_le(znn_cum_excess_at(t, r), 840n) == True{} : Bool}

def znn_cum_excess_le_840(t, r, hlt):
  h_le29 = Equal.trans(Bool,
    Nat.is_le(r, 29n), Nat.is_lt(r, 30n), True{},
    Equal.sym(Bool, Nat.is_lt(r, 30n), Nat.is_le(r, 29n), Arith.nat_lt_succ_le(r, 29n)),
    hlt)
  h_step = Arith.nat_add_le_compat_l(znn_tick_base_excess(t),
    Nat.mul(znn_tick_excess(t), r), Nat.mul(znn_tick_excess(t), 29n),
    Arith.nat_mul_le_compat_l(znn_tick_excess(t), r, 29n, h_le29))
  Arith.nat_le_trans(znn_cum_excess_at(t, r), znn_cum_excess_at(t, 29n), 840n,
    h_step, znn_cum_excess_29_le_840(t))

law znn_cum_excess_tail_eq_840:
  for t: Nat
  for r: Nat
  for h: {Nat.is_le(10n, t) == True{} : Bool}
  {znn_cum_excess_at(t, r) == 840n : Nat}

def znn_cum_excess_tail_eq_840(t, r, h):
  match t h:
    case 0n e:
      Arith.absurd({znn_cum_excess_at(0n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 1n e:
      Arith.absurd({znn_cum_excess_at(1n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 2n e:
      Arith.absurd({znn_cum_excess_at(2n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 3n e:
      Arith.absurd({znn_cum_excess_at(3n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 4n e:
      Arith.absurd({znn_cum_excess_at(4n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 5n e:
      Arith.absurd({znn_cum_excess_at(5n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 6n e:
      Arith.absurd({znn_cum_excess_at(6n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 7n e:
      Arith.absurd({znn_cum_excess_at(7n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 8n e:
      Arith.absurd({znn_cum_excess_at(8n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 9n e:
      Arith.absurd({znn_cum_excess_at(9n, r) == 840n : Nat}, Arith.bool_false_ne_true(e))
    case 10n+_ _:
      {==}

def Laws.znn_emission_schedule_bounds(e, k):
  e_tick10 = nat_div_add_mul_gen(k, 10n, 29n)
  p3 = cong(Nat, Nat, Nat.div(Nat.add(300n, k), 30n), Nat.add(10n, Nat.div(k, 30n)), x => M.znn_units_at_tick(x), e_tick10)
  +q = Nat.div(e, 30n)
  +r = Nat.mod(e, 30n)
  +ex = znn_cum_excess_at(q, r)
  p5 = Equal.trans(Bool,
    Nat.is_le(Nat.mul(3n, e), M.znn_cum_units(e)),
    Nat.is_le(Nat.mul(3n, e), Nat.add(ex, Nat.mul(3n, e))),
    True{},
    cong(Nat, Bool, M.znn_cum_units(e), Nat.add(ex, Nat.mul(3n, e)), x => Nat.is_le(Nat.mul(3n, e), x), znn_cum_units_exact(e)),
    nat_le_add_l(ex, Nat.mul(3n, e)))
  p6 = Equal.trans(Bool,
    Nat.is_le(M.znn_cum_units(e), Nat.add(840n, Nat.mul(3n, e))),
    Nat.is_le(Nat.add(ex, Nat.mul(3n, e)), Nat.add(840n, Nat.mul(3n, e))),
    True{},
    cong(Nat, Bool, M.znn_cum_units(e), Nat.add(ex, Nat.mul(3n, e)), x => Nat.is_le(x, Nat.add(840n, Nat.mul(3n, e))), znn_cum_units_exact(e)),
    Arith.nat_add_le_compat_r(ex, 840n, Nat.mul(3n, e), znn_cum_excess_le_840(q, r, Arith.divmod_rem_lt(e, 29n))))
  pair_k(
    {Nat.is_le(3n, M.znn_epoch_units(e)) == True{} : Bool},
    {Nat.is_le(M.znn_epoch_units(e), 10n) == True{} : Bool},
    {Nat.is_le(3n, M.znn_epoch_units(e)) == True{} : Bool}
    & {Nat.is_le(M.znn_epoch_units(e), 10n) == True{} : Bool}
    & {M.znn_epoch_units(300n+k) == 3n : Nat}
    & ({Nat.is_lt(e, 30n) == True{} : Bool} -> {M.znn_epoch_units(e) == 10n : Nat})
    & {Nat.is_le(Nat.mul(3n, e), M.znn_cum_units(e)) == True{} : Bool}
    & {Nat.is_le(M.znn_cum_units(e), Nat.add(840n, Nat.mul(3n, e))) == True{} : Bool}
    & ({Nat.is_le(300n, e) == True{} : Bool} -> {M.znn_cum_units(e) == Nat.add(840n, Nat.mul(3n, e)) : Nat}),
    znn_units_at_tick_bounds(M.epoch_to_reward_tick(e)),
    b1 => b2 => (b1, (b2, (p3, (hlt => cong(Nat, Nat, Nat.div(e, 30n), 0n, x => M.znn_units_at_tick(x), Arith.div_small(e, 29n, hlt)),
      (p5, (p6,
        h300 => Equal.trans(Nat,
          M.znn_cum_units(e),
          Nat.add(ex, Nat.mul(3n, e)),
          Nat.add(840n, Nat.mul(3n, e)),
          znn_cum_units_exact(e),
          cong(Nat, Nat, ex, 840n, x => Nat.add(x, Nat.mul(3n, e)),
            znn_cum_excess_tail_eq_840(q, r, Arith.nat_le_div_of_mul_le(10n, e, 29n, h300)))))))))))

# Law 2: qsr_emission_schedule_bounds
law qsr_units_at_tick_bounds:
  for t: Nat
  {Nat.is_le(1n, M.qsr_units_at_tick(t)) == True{} : Bool}
  & {Nat.is_le(M.qsr_units_at_tick(t), 4n) == True{} : Bool}

def qsr_units_at_tick_bounds(t):
  match t:
    case 0n:
      ({==}, {==})
    case 1n:
      ({==}, {==})
    case 2n:
      ({==}, {==})
    case 3n:
      ({==}, {==})
    case 4n:
      ({==}, {==})
    case 5n:
      ({==}, {==})
    case 6n:
      ({==}, {==})
    case 7n+_:
      ({==}, {==})

law qsr_units_lt4_is_4:
  for +t: Nat
  for h: {Nat.is_lt(t, 4n) == True{} : Bool}
  {M.qsr_units_at_tick(t) == 4n : Nat}

def qsr_units_lt4_is_4(t, h):
  match t h:
    case 0n _:
      {==}
    case 1n _:
      {==}
    case 2n _:
      {==}
    case 3n _:
      {==}
    case 4n+tp e:
      Arith.absurd({M.qsr_units_at_tick(4n+tp) == 4n : Nat},
        Arith.nat_lt_not_le(tp, 0n, e, Arith.nat_le_zero(tp)))

def qsr_tick_excess(t: Nat) -> Nat:
  match t:
    case 0n:
      3n
    case 1n:
      3n
    case 2n:
      3n
    case 3n:
      3n
    case 4n:
      2n
    case 5n:
      2n
    case 6n:
      2n
    case 7n+_:
      0n

def qsr_tick_base_excess(t: Nat) -> Nat:
  match t:
    case 0n:
      0n
    case 1n:
      90n
    case 2n:
      180n
    case 3n:
      270n
    case 4n:
      360n
    case 5n:
      420n
    case 6n:
      480n
    case 7n+_:
      540n

def qsr_cum_excess_at(+t: Nat, r: Nat) -> Nat:
  Nat.add(qsr_tick_base_excess(t), Nat.mul(qsr_tick_excess(t), r))

law qsr_units_eq_excess_plus_1:
  for t: Nat
  {M.qsr_units_at_tick(t) == Nat.add(qsr_tick_excess(t), 1n) : Nat}

def qsr_units_eq_excess_plus_1(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n+_:
      {==}

law qsr_cum_excess_succ_r:
  for +t: Nat
  for +r: Nat
  {Nat.add(qsr_cum_excess_at(t, r), qsr_tick_excess(t)) == qsr_cum_excess_at(t, 1n+r) : Nat}

def qsr_cum_excess_succ_r(t, r):
  +b = qsr_tick_base_excess(t)
  +x = qsr_tick_excess(t)
  Equal.trans(Nat,
    Nat.add(Nat.add(b, Nat.mul(x, r)), x),
    Nat.add(b, Nat.add(Nat.mul(x, r), x)),
    Nat.add(b, Nat.mul(x, 1n+r)),
    Arith.add_assoc(b, Nat.mul(x, r), x),
    cong(Nat, Nat, Nat.add(Nat.mul(x, r), x), Nat.mul(x, 1n+r), v => Nat.add(b, v),
      Equal.trans(Nat,
        Nat.add(Nat.mul(x, r), x),
        Nat.add(x, Nat.mul(x, r)),
        Nat.mul(x, 1n+r),
        Arith.add_comm(Nat.mul(x, r), x),
        Equal.sym(Nat, Nat.mul(x, 1n+r), Nat.add(x, Nat.mul(x, r)), Arith.mul_succ_r(x, r)))))

law qsr_tick_wrap:
  for t: Nat
  {Nat.add(qsr_cum_excess_at(t, 29n), qsr_tick_excess(t)) == qsr_cum_excess_at(1n+t, 0n) : Nat}

def qsr_tick_wrap(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n+_:
      {==}

law qsr_cum_step_excess_go:
  for lt: Bool
  for +np: Nat
  for hlt: {Nat.is_lt(1n+Nat.mod(np, 30n), 30n) == lt : Bool}
  {Nat.add(qsr_cum_excess_at(Nat.div(np, 30n), Nat.mod(np, 30n)), qsr_tick_excess(Nat.div(np, 30n))) ==
   qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)) : Nat}

def qsr_cum_step_excess_go(lt, np, hlt):
  match lt hlt:
    case True{} ht:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +q1 = Nat.div(1n+np, 30n)
      +r1 = Nat.mod(1n+np, 30n)
      pair_k(
        {q1 == q : Nat}, {r1 == 1n+r : Nat},
        {Nat.add(qsr_cum_excess_at(q, r), qsr_tick_excess(q)) == qsr_cum_excess_at(q1, r1) : Nat},
        divmod_succ_lt(np, 29n, ht),
        eq_q => eq_r =>
          Equal.trans(Nat,
            Nat.add(qsr_cum_excess_at(q, r), qsr_tick_excess(q)),
            qsr_cum_excess_at(q, 1n+r),
            qsr_cum_excess_at(q1, r1),
            qsr_cum_excess_succ_r(q, r),
            Equal.trans(Nat,
              qsr_cum_excess_at(q, 1n+r),
              qsr_cum_excess_at(q1, 1n+r),
              qsr_cum_excess_at(q1, r1),
              cong(Nat, Nat, q, q1, v => qsr_cum_excess_at(v, 1n+r), Equal.sym(Nat, q1, q, eq_q)),
              cong(Nat, Nat, 1n+r, r1, v => qsr_cum_excess_at(q1, v), Equal.sym(Nat, r1, 1n+r, eq_r)))))
    case False{} hf:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +q1 = Nat.div(1n+np, 30n)
      +r1 = Nat.mod(1n+np, 30n)
      pair_k(
        {r == 29n : Nat}, {q1 == 1n+q : Nat} & {r1 == 0n : Nat},
        {Nat.add(qsr_cum_excess_at(q, r), qsr_tick_excess(q)) == qsr_cum_excess_at(q1, r1) : Nat},
        divmod_succ_wrap(np, 29n, hf),
        eq_r29 => p2 =>
          pair_k(
            {q1 == 1n+q : Nat}, {r1 == 0n : Nat},
            {Nat.add(qsr_cum_excess_at(q, r), qsr_tick_excess(q)) == qsr_cum_excess_at(q1, r1) : Nat},
            p2,
            eq_q1 => eq_r0 =>
              Equal.trans(Nat,
                Nat.add(qsr_cum_excess_at(q, r), qsr_tick_excess(q)),
                Nat.add(qsr_cum_excess_at(q, 29n), qsr_tick_excess(q)),
                qsr_cum_excess_at(q1, r1),
                cong(Nat, Nat, r, 29n, v => Nat.add(qsr_cum_excess_at(q, v), qsr_tick_excess(q)), eq_r29),
                Equal.trans(Nat,
                  Nat.add(qsr_cum_excess_at(q, 29n), qsr_tick_excess(q)),
                  qsr_cum_excess_at(1n+q, 0n),
                  qsr_cum_excess_at(q1, r1),
                  qsr_tick_wrap(q),
                  Equal.trans(Nat,
                    qsr_cum_excess_at(1n+q, 0n),
                    qsr_cum_excess_at(q1, 0n),
                    qsr_cum_excess_at(q1, r1),
                    cong(Nat, Nat, 1n+q, q1, v => qsr_cum_excess_at(v, 0n), Equal.sym(Nat, q1, 1n+q, eq_q1)),
                    cong(Nat, Nat, 0n, r1, v => qsr_cum_excess_at(q1, v), Equal.sym(Nat, r1, 0n, eq_r0)))))))

law qsr_cum_units_exact:
  for +n: Nat
  {M.qsr_cum_units(n) == Nat.add(qsr_cum_excess_at(Nat.div(n, 30n), Nat.mod(n, 30n)), n) : Nat}

def qsr_cum_units_exact(n):
  match n:
    case 0n:
      {==}
    case 1n+np:
      +q = Nat.div(np, 30n)
      +r = Nat.mod(np, 30n)
      +ex = qsr_cum_excess_at(q, r)
      +dx = qsr_tick_excess(q)
      ih = qsr_cum_units_exact(np)
      e_u = qsr_units_eq_excess_plus_1(q)
      e1 = Equal.trans(Nat,
        Nat.add(M.qsr_cum_units(np), M.qsr_epoch_units(np)),
        Nat.add(Nat.add(ex, np), M.qsr_epoch_units(np)),
        Nat.add(Nat.add(ex, np), Nat.add(dx, 1n)),
        cong(Nat, Nat, M.qsr_cum_units(np), Nat.add(ex, np), x => Nat.add(x, M.qsr_epoch_units(np)), ih),
        cong(Nat, Nat, M.qsr_epoch_units(np), Nat.add(dx, 1n), x => Nat.add(Nat.add(ex, np), x), e_u))
      e2 = add_four_swap(ex, np, dx, 1n)
      e_1s = Arith.add_comm(np, 1n)
      e_ex = qsr_cum_step_excess_go(Nat.is_lt(1n+r, 30n), np, {==})
      e3 = Equal.trans(Nat,
        Nat.add(Nat.add(ex, dx), Nat.add(np, 1n)),
        Nat.add(qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), Nat.add(np, 1n)),
        Nat.add(qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), 1n+np),
        cong(Nat, Nat, Nat.add(ex, dx), qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)),
          x => Nat.add(x, Nat.add(np, 1n)), e_ex),
        cong(Nat, Nat, Nat.add(np, 1n), 1n+np,
          x => Nat.add(qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), x), e_1s))
      Equal.trans(Nat,
        Nat.add(M.qsr_cum_units(np), M.qsr_epoch_units(np)),
        Nat.add(Nat.add(ex, dx), Nat.add(np, 1n)),
        Nat.add(qsr_cum_excess_at(Nat.div(1n+np, 30n), Nat.mod(1n+np, 30n)), 1n+np),
        Equal.trans(Nat,
          Nat.add(M.qsr_cum_units(np), M.qsr_epoch_units(np)),
          Nat.add(Nat.add(ex, np), Nat.add(dx, 1n)),
          Nat.add(Nat.add(ex, dx), Nat.add(np, 1n)),
          e1, e2),
        e3)

law qsr_cum_excess_29_le_540:
  for t: Nat
  {Nat.is_le(qsr_cum_excess_at(t, 29n), 540n) == True{} : Bool}

def qsr_cum_excess_29_le_540(t):
  match t:
    case 0n:
      {==}
    case 1n:
      {==}
    case 2n:
      {==}
    case 3n:
      {==}
    case 4n:
      {==}
    case 5n:
      {==}
    case 6n:
      {==}
    case 7n+_:
      {==}

law qsr_cum_excess_le_540:
  for +t: Nat
  for +r: Nat
  for hlt: {Nat.is_lt(r, 30n) == True{} : Bool}
  {Nat.is_le(qsr_cum_excess_at(t, r), 540n) == True{} : Bool}

def qsr_cum_excess_le_540(t, r, hlt):
  h_le29 = Equal.trans(Bool,
    Nat.is_le(r, 29n), Nat.is_lt(r, 30n), True{},
    Equal.sym(Bool, Nat.is_lt(r, 30n), Nat.is_le(r, 29n), Arith.nat_lt_succ_le(r, 29n)),
    hlt)
  h_step = Arith.nat_add_le_compat_l(qsr_tick_base_excess(t),
    Nat.mul(qsr_tick_excess(t), r), Nat.mul(qsr_tick_excess(t), 29n),
    Arith.nat_mul_le_compat_l(qsr_tick_excess(t), r, 29n, h_le29))
  Arith.nat_le_trans(qsr_cum_excess_at(t, r), qsr_cum_excess_at(t, 29n), 540n,
    h_step, qsr_cum_excess_29_le_540(t))

law qsr_cum_excess_tail_eq_540:
  for t: Nat
  for r: Nat
  for h: {Nat.is_le(7n, t) == True{} : Bool}
  {qsr_cum_excess_at(t, r) == 540n : Nat}

def qsr_cum_excess_tail_eq_540(t, r, h):
  match t h:
    case 0n e:
      Arith.absurd({qsr_cum_excess_at(0n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 1n e:
      Arith.absurd({qsr_cum_excess_at(1n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 2n e:
      Arith.absurd({qsr_cum_excess_at(2n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 3n e:
      Arith.absurd({qsr_cum_excess_at(3n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 4n e:
      Arith.absurd({qsr_cum_excess_at(4n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 5n e:
      Arith.absurd({qsr_cum_excess_at(5n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 6n e:
      Arith.absurd({qsr_cum_excess_at(6n, r) == 540n : Nat}, Arith.bool_false_ne_true(e))
    case 7n+_ _:
      {==}

def Laws.qsr_emission_schedule_bounds(e, k):
  e_tick7 = nat_div_add_mul_gen(k, 7n, 29n)
  p3 = cong(Nat, Nat, Nat.div(Nat.add(210n, k), 30n), Nat.add(7n, Nat.div(k, 30n)), x => M.qsr_units_at_tick(x), e_tick7)
  +q = Nat.div(e, 30n)
  +r = Nat.mod(e, 30n)
  +ex = qsr_cum_excess_at(q, r)
  p5 = Equal.trans(Bool,
    Nat.is_le(e, M.qsr_cum_units(e)),
    Nat.is_le(e, Nat.add(ex, e)),
    True{},
    cong(Nat, Bool, M.qsr_cum_units(e), Nat.add(ex, e), x => Nat.is_le(e, x), qsr_cum_units_exact(e)),
    nat_le_add_l(ex, e))
  p6 = Equal.trans(Bool,
    Nat.is_le(M.qsr_cum_units(e), Nat.add(540n, e)),
    Nat.is_le(Nat.add(ex, e), Nat.add(540n, e)),
    True{},
    cong(Nat, Bool, M.qsr_cum_units(e), Nat.add(ex, e), x => Nat.is_le(x, Nat.add(540n, e)), qsr_cum_units_exact(e)),
    Arith.nat_add_le_compat_r(ex, 540n, e, qsr_cum_excess_le_540(q, r, Arith.divmod_rem_lt(e, 29n))))
  pair_k(
    {Nat.is_le(1n, M.qsr_epoch_units(e)) == True{} : Bool},
    {Nat.is_le(M.qsr_epoch_units(e), 4n) == True{} : Bool},
    {Nat.is_le(1n, M.qsr_epoch_units(e)) == True{} : Bool}
    & {Nat.is_le(M.qsr_epoch_units(e), 4n) == True{} : Bool}
    & {M.qsr_epoch_units(210n+k) == 1n : Nat}
    & ({Nat.is_lt(e, 120n) == True{} : Bool} -> {M.qsr_epoch_units(e) == 4n : Nat})
    & {Nat.is_le(e, M.qsr_cum_units(e)) == True{} : Bool}
    & {Nat.is_le(M.qsr_cum_units(e), Nat.add(540n, e)) == True{} : Bool}
    & ({Nat.is_le(210n, e) == True{} : Bool} -> {M.qsr_cum_units(e) == Nat.add(540n, e) : Nat}),
    qsr_units_at_tick_bounds(M.epoch_to_reward_tick(e)),
    b1 => b2 => (b1, (b2, (p3, (hlt => qsr_units_lt4_is_4(Nat.div(e, 30n), Arith.div_lt_of_lt_mul(e, 29n, 4n, hlt)),
      (p5, (p6,
        h210 => Equal.trans(Nat,
          M.qsr_cum_units(e),
          Nat.add(ex, e),
          Nat.add(540n, e),
          qsr_cum_units_exact(e),
          cong(Nat, Nat, ex, 540n, x => Nat.add(x, e),
            qsr_cum_excess_tail_eq_540(q, r, Arith.nat_le_div_of_mul_le(7n, e, 29n, h210)))))))))))

# Law 3: pool_shares_conserve_budget
def Laws.pool_shares_conserve_budget(budget, pcts, z, q):
  h_znn_list = Arith.share_distribution_conserves_pool(z, [50n, 24n, M.znn_sentinel_pct(), 13n], 100n, {==})
  p_znn = Equal.trans(Bool,
    Nat.is_le(
      Nat.add(M.znn_pillar_prod_pool(z),
        Nat.add(M.znn_pillar_deleg_pool(z),
          Nat.add(M.znn_sentinel_pool(z), M.znn_liquidity_pool(z)))),
      z),
    Nat.is_le(
      Nat.add(M.znn_pillar_prod_pool(z),
        Nat.add(M.znn_pillar_deleg_pool(z),
          Nat.add(M.znn_sentinel_pool(z), Nat.add(M.znn_liquidity_pool(z), 0n)))),
      z),
    True{},
    cong(Nat, Bool, M.znn_liquidity_pool(z), Nat.add(M.znn_liquidity_pool(z), 0n),
      x => Nat.is_le(Nat.add(M.znn_pillar_prod_pool(z), Nat.add(M.znn_pillar_deleg_pool(z), Nat.add(M.znn_sentinel_pool(z), x))), z),
      Equal.sym(Nat, Nat.add(M.znn_liquidity_pool(z), 0n), M.znn_liquidity_pool(z), Arith.add_zero_r(M.znn_liquidity_pool(z)))),
    h_znn_list)
  h_qsr_list = Arith.share_distribution_conserves_pool(q, [25n, 25n, M.qsr_stake_pct()], 100n, {==})
  p_qsr = Equal.trans(Bool,
    Nat.is_le(
      Nat.add(M.qsr_sentinel_pool(q),
        Nat.add(M.qsr_liquidity_pool(q), M.qsr_stake_pool(q))),
      q),
    Nat.is_le(
      Nat.add(M.qsr_sentinel_pool(q),
        Nat.add(M.qsr_liquidity_pool(q), Nat.add(M.qsr_stake_pool(q), 0n))),
      q),
    True{},
    cong(Nat, Bool, M.qsr_stake_pool(q), Nat.add(M.qsr_stake_pool(q), 0n),
      x => Nat.is_le(Nat.add(M.qsr_sentinel_pool(q), Nat.add(M.qsr_liquidity_pool(q), x)), q),
      Equal.sym(Nat, Nat.add(M.qsr_stake_pool(q), 0n), M.qsr_stake_pool(q), Arith.add_zero_r(M.qsr_stake_pool(q)))),
    h_qsr_list)
  (hle => Arith.share_distribution_conserves_pool(budget, pcts, 100n, hle), (p_znn, p_qsr))

# Law 4: pillar_per_momentum_pool_bounded
def Laws.pillar_per_momentum_pool_bounded(z, mp):
  (nat_div_mul_le(M.znn_pillar_prod_pool(z), mp),
   nat_div_mul_le(M.znn_pillar_deleg_pool(z), mp))

# =============================================================================
# Section 2 Proofs: Zero-Lock Delegation & 288-Tick Snapshot Isolation (Laws 5-8)
# =============================================================================

# Law 5: delegation_zero_lock_preserves_balance
law delegate_step_bal:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for old_d: Maybe<&2, Nat>
  for p: Nat
  for +q: Nat
  for +rest1: List<&2, M.DelegAcct>
  for +rest2: List<&2, M.DelegAcct>
  for ih: {M.acct_bal(rest1, q) == M.acct_bal(rest2, q) : Nat}
  {M.acct_bal(M.delegate_acct_step(hit, k, z, old_d, p) <> rest1, q) ==
   M.acct_bal(M.DAcct{k, z, old_d} <> rest2, q) : Nat}

def delegate_step_bal(hit, k, z, old_d, p, q, rest1, rest2, ih):
  match hit:
    case True{}:
      cong(Nat, Nat, M.acct_bal(rest1, q), M.acct_bal(rest2, q), x => M.pick_nat(Nat.is_eq(k, q), z, x), ih)
    case False{}:
      cong(Nat, Nat, M.acct_bal(rest1, q), M.acct_bal(rest2, q), x => M.pick_nat(Nat.is_eq(k, q), z, x), ih)

law delegate_acct_bal_eq:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +p: Nat
  for +q: Nat
  {M.acct_bal(M.delegate_acct(accts, a, p), q) == M.acct_bal(accts, q) : Nat}

def delegate_acct_bal_eq(accts, a, p, q):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{+k, +z, +d} <> +rest:
      delegate_step_bal(Nat.is_eq(k, a), k, z, d, p, q, M.delegate_acct(rest, a, p), rest, delegate_acct_bal_eq(rest, a, p, q))

law undelegate_step_bal:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for old_d: Maybe<&2, Nat>
  for +q: Nat
  for +rest1: List<&2, M.DelegAcct>
  for +rest2: List<&2, M.DelegAcct>
  for ih: {M.acct_bal(rest1, q) == M.acct_bal(rest2, q) : Nat}
  {M.acct_bal(M.undelegate_acct_step(hit, k, z, old_d) <> rest1, q) ==
   M.acct_bal(M.DAcct{k, z, old_d} <> rest2, q) : Nat}

def undelegate_step_bal(hit, k, z, old_d, q, rest1, rest2, ih):
  match hit:
    case True{}:
      cong(Nat, Nat, M.acct_bal(rest1, q), M.acct_bal(rest2, q), x => M.pick_nat(Nat.is_eq(k, q), z, x), ih)
    case False{}:
      cong(Nat, Nat, M.acct_bal(rest1, q), M.acct_bal(rest2, q), x => M.pick_nat(Nat.is_eq(k, q), z, x), ih)

law undelegate_acct_bal_eq:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +q: Nat
  {M.acct_bal(M.undelegate_acct(accts, a), q) == M.acct_bal(accts, q) : Nat}

def undelegate_acct_bal_eq(accts, a, q):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{+k, +z, +d} <> +rest:
      undelegate_step_bal(Nat.is_eq(k, a), k, z, d, q, M.undelegate_acct(rest, a), rest, undelegate_acct_bal_eq(rest, a, q))

law delegate_step_supply:
  for hit: Bool
  for k: Nat
  for +z: Nat
  for old_d: Maybe<&2, Nat>
  for p: Nat
  for +rest1: List<&2, M.DelegAcct>
  for +rest2: List<&2, M.DelegAcct>
  for ih: {M.total_znn_supply(rest1) == M.total_znn_supply(rest2) : Nat}
  {M.total_znn_supply(M.delegate_acct_step(hit, k, z, old_d, p) <> rest1) ==
   M.total_znn_supply(M.DAcct{k, z, old_d} <> rest2) : Nat}

def delegate_step_supply(hit, k, z, old_d, p, rest1, rest2, ih):
  match hit:
    case True{}:
      cong(Nat, Nat, M.total_znn_supply(rest1), M.total_znn_supply(rest2), x => Nat.add(z, x), ih)
    case False{}:
      cong(Nat, Nat, M.total_znn_supply(rest1), M.total_znn_supply(rest2), x => Nat.add(z, x), ih)

law delegate_acct_supply_eq:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +p: Nat
  {M.total_znn_supply(M.delegate_acct(accts, a, p)) == M.total_znn_supply(accts) : Nat}

def delegate_acct_supply_eq(accts, a, p):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{+k, +z, +d} <> +rest:
      delegate_step_supply(Nat.is_eq(k, a), k, z, d, p, M.delegate_acct(rest, a, p), rest, delegate_acct_supply_eq(rest, a, p))

law undelegate_step_supply:
  for hit: Bool
  for k: Nat
  for +z: Nat
  for old_d: Maybe<&2, Nat>
  for +rest1: List<&2, M.DelegAcct>
  for +rest2: List<&2, M.DelegAcct>
  for ih: {M.total_znn_supply(rest1) == M.total_znn_supply(rest2) : Nat}
  {M.total_znn_supply(M.undelegate_acct_step(hit, k, z, old_d) <> rest1) ==
   M.total_znn_supply(M.DAcct{k, z, old_d} <> rest2) : Nat}

def undelegate_step_supply(hit, k, z, old_d, rest1, rest2, ih):
  match hit:
    case True{}:
      cong(Nat, Nat, M.total_znn_supply(rest1), M.total_znn_supply(rest2), x => Nat.add(z, x), ih)
    case False{}:
      cong(Nat, Nat, M.total_znn_supply(rest1), M.total_znn_supply(rest2), x => Nat.add(z, x), ih)

law undelegate_acct_supply_eq:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  {M.total_znn_supply(M.undelegate_acct(accts, a)) == M.total_znn_supply(accts) : Nat}

def undelegate_acct_supply_eq(accts, a):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{+k, +z, +d} <> +rest:
      undelegate_step_supply(Nat.is_eq(k, a), k, z, d, M.undelegate_acct(rest, a), rest, undelegate_acct_supply_eq(rest, a))

def Laws.delegation_zero_lock_preserves_balance(accts, a, p, q):
  (delegate_acct_bal_eq(accts, a, p, q),
   (undelegate_acct_bal_eq(accts, a, q),
    (delegate_acct_supply_eq(accts, a, p),
     undelegate_acct_supply_eq(accts, a))))

# Law 6: delegation_weights_bounded_by_supply
law deleg_amt_if_some_le:
  for d: Maybe<&2, Nat>
  for +z: Nat
  {Nat.is_le(M.deleg_amt_if_some(d, z), z) == True{} : Bool}

def deleg_amt_if_some_le(d, z):
  match d:
    case None{}:
      Arith.nat_le_zero(z)
    case Some{_}:
      Arith.nat_le_refl(z)

law total_deleg_le_supply:
  for accts: List<&2, M.DelegAcct>
  {Nat.is_le(M.total_delegated_weight(accts), M.total_znn_supply(accts)) == True{} : Bool}

def total_deleg_le_supply(accts):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{_, +z, +d} <> +rest:
      Arith.nat_add_le_compat(
        M.deleg_amt_if_some(d, z), z,
        M.total_delegated_weight(rest), M.total_znn_supply(rest),
        deleg_amt_if_some_le(d, z),
        total_deleg_le_supply(rest))

law pick_nat_zero_le:
  for b: Bool
  for +z: Nat
  {Nat.is_le(M.pick_nat(b, z, 0n), z) == True{} : Bool}

def pick_nat_zero_le(b, z):
  match b:
    case True{}:
      Arith.nat_le_refl(z)
    case False{}:
      Arith.nat_le_zero(z)

law disjoint_pick_sum_step:
  for b1: Bool
  for +dp: Nat
  for +z: Nat
  for +p1: Nat
  for +p2: Nat
  for hb1: {Nat.is_eq(dp, p1) == b1 : Bool}
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  {Nat.is_le(Nat.add(M.pick_nat(b1, z, 0n), M.pick_nat(Nat.is_eq(dp, p2), z, 0n)), z) == True{} : Bool}

def disjoint_pick_sum_step(b1, dp, z, p1, p2, hb1, hne):
  match b1 hb1:
    case False{} _:
      pick_nat_zero_le(Nat.is_eq(dp, p2), z)
    case True{} ht:
      eq_dp_p1 = Arith.nat_eq_to_equal(dp, p1, ht)
      h_ne_dp_p2 = Equal.trans(Bool, Nat.is_eq(dp, p2), Nat.is_eq(p1, p2), False{},
        cong(Nat, Bool, dp, p1, x => Nat.is_eq(x, p2), eq_dp_p1), hne)
      %sym_f(Nat.is_eq(dp, p2), h_ne_dp_p2) : {Nat.is_le(Nat.add(z, M.pick_nat(_, z, 0n)), z) == True{} : Bool}
      %Equal.sym(Nat, Nat.add(z, 0n), z, Arith.add_zero_r(z)) : {Nat.is_le(_, z) == True{} : Bool}
      Arith.nat_le_refl(z)

law disjoint_deleg_amt_le:
  for d: Maybe<&2, Nat>
  for +z: Nat
  for +p1: Nat
  for +p2: Nat
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  {Nat.is_le(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.deleg_amt_for_pillar(d, z, p2)),
     M.deleg_amt_if_some(d, z)) == True{} : Bool}

def disjoint_deleg_amt_le(d, z, p1, p2, hne):
  match d:
    case None{}:
      {==}
    case Some{+dp}:
      disjoint_pick_sum_step(Nat.is_eq(dp, p1), dp, z, p1, p2, {==}, hne)

law disjoint_pillars_sum_le_deleg:
  for accts: List<&2, M.DelegAcct>
  for +p1: Nat
  for +p2: Nat
  for hne: {Nat.is_eq(p1, p2) == False{} : Bool}
  {Nat.is_le(Nat.add(M.pillar_deleg_weight(accts, p1), M.pillar_deleg_weight(accts, p2)),
     M.total_delegated_weight(accts)) == True{} : Bool}

def disjoint_pillars_sum_le_deleg(accts, p1, p2, hne):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{_, +z, +d} <> +rest:
      dup_k(Bool, Nat.is_eq(p1, p2), False{},
        {Nat.is_le(Nat.add(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.pillar_deleg_weight(rest, p1)),
           Nat.add(M.deleg_amt_for_pillar(d, z, p2), M.pillar_deleg_weight(rest, p2))),
           Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest))) == True{} : Bool}, hne)(h1 => h2 =>
          e_sw = add_four_swap(
            M.deleg_amt_for_pillar(d, z, p1), M.pillar_deleg_weight(rest, p1),
            M.deleg_amt_for_pillar(d, z, p2), M.pillar_deleg_weight(rest, p2))
          Equal.trans(Bool,
            Nat.is_le(Nat.add(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.pillar_deleg_weight(rest, p1)),
              Nat.add(M.deleg_amt_for_pillar(d, z, p2), M.pillar_deleg_weight(rest, p2))),
              Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest))),
            Nat.is_le(Nat.add(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.deleg_amt_for_pillar(d, z, p2)),
              Nat.add(M.pillar_deleg_weight(rest, p1), M.pillar_deleg_weight(rest, p2))),
              Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest))),
            True{},
            cong(Nat, Bool,
              Nat.add(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.pillar_deleg_weight(rest, p1)),
                Nat.add(M.deleg_amt_for_pillar(d, z, p2), M.pillar_deleg_weight(rest, p2))),
              Nat.add(Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.deleg_amt_for_pillar(d, z, p2)),
                Nat.add(M.pillar_deleg_weight(rest, p1), M.pillar_deleg_weight(rest, p2))),
              x => Nat.is_le(x, Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest))), e_sw),
            Arith.nat_add_le_compat(
              Nat.add(M.deleg_amt_for_pillar(d, z, p1), M.deleg_amt_for_pillar(d, z, p2)),
              M.deleg_amt_if_some(d, z),
              Nat.add(M.pillar_deleg_weight(rest, p1), M.pillar_deleg_weight(rest, p2)),
              M.total_delegated_weight(rest),
              disjoint_deleg_amt_le(d, z, p1, p2, h1),
              disjoint_pillars_sum_le_deleg(rest, p1, p2, h2))))

def Laws.delegation_weights_bounded_by_supply(accts, p1, p2):
  (total_deleg_le_supply(accts),
   hne => disjoint_pillars_sum_le_deleg(accts, p1, p2, hne))

# Law 7: epoch_snapshot_isolated_across_live_ops
law ds_apply_live_op_preserves_snap:
  for op: M.LiveDelegOp
  for ds: M.DelegState
  {M.ds_snap(M.ds_apply_live_op(op, ds)) == M.ds_snap(ds) : List<&2, M.BackerEpochRow>}

def ds_apply_live_op_preserves_snap(op, ds):
  match op:
    case M.OpLiveDelegate{_, _}:
      match ds:
        case M.DState{_, _}:
          {==}
    case M.OpLiveUndelegate{_}:
      match ds:
        case M.DState{_, _}:
          {==}
    case M.OpLiveCredit{_, _}:
      match ds:
        case M.DState{_, _}:
          {==}
    case M.OpLiveTransfer{_, _, _}:
      match ds:
        case M.DState{_, _}:
          {==}

law ds_apply_live_ops_preserves_snap:
  for ops: List<&2, M.LiveDelegOp>
  for +ds: M.DelegState
  {M.ds_snap(M.ds_apply_live_ops(ops, ds)) == M.ds_snap(ds) : List<&2, M.BackerEpochRow>}

def ds_apply_live_ops_preserves_snap(ops, ds):
  match ops:
    case Nil{}:
      {==}
    case +op <> rest:
      Equal.trans(List<&2, M.BackerEpochRow>,
        M.ds_snap(M.ds_apply_live_ops(rest, M.ds_apply_live_op(op, ds))),
        M.ds_snap(M.ds_apply_live_op(op, ds)),
        M.ds_snap(ds),
        ds_apply_live_ops_preserves_snap(rest, M.ds_apply_live_op(op, ds)),
        ds_apply_live_op_preserves_snap(op, ds))

law credit_acct_nil_supply:
  for a: Nat
  for +amt: Nat
  {M.total_znn_supply(M.credit_acct_nil(a, amt)) == amt : Nat}

def credit_acct_nil_supply(a, amt):
  match amt:
    case 0n:
      {==}
    case 1n+ap:
      Arith.add_zero_r(1n+ap)

law credit_acct_step_supply:
  for hit: Bool
  for k: Nat
  for +z: Nat
  for d: Maybe<&2, Nat>
  for +rest: List<&2, M.DelegAcct>
  for +rec_rest: List<&2, M.DelegAcct>
  for +amt: Nat
  for ih: {M.total_znn_supply(rec_rest) == Nat.add(M.total_znn_supply(rest), amt) : Nat}
  {M.total_znn_supply(M.credit_acct_step(hit, k, z, d, rest, rec_rest, amt)) ==
   Nat.add(Nat.add(z, M.total_znn_supply(rest)), amt) : Nat}

def credit_acct_step_supply(hit, k, z, d, rest, rec_rest, amt, ih):
  match hit:
    case True{}:
      +s = M.total_znn_supply(rest)
      Equal.trans(Nat,
        Nat.add(Nat.add(z, amt), s),
        Nat.add(z, Nat.add(amt, s)),
        Nat.add(Nat.add(z, s), amt),
        Arith.add_assoc(z, amt, s),
        Equal.trans(Nat,
          Nat.add(z, Nat.add(amt, s)),
          Nat.add(z, Nat.add(s, amt)),
          Nat.add(Nat.add(z, s), amt),
          cong(Nat, Nat, Nat.add(amt, s), Nat.add(s, amt), x => Nat.add(z, x), Arith.add_comm(amt, s)),
          Equal.sym(Nat, Nat.add(Nat.add(z, s), amt), Nat.add(z, Nat.add(s, amt)), Arith.add_assoc(z, s, amt))))
    case False{}:
      +s = M.total_znn_supply(rest)
      Equal.trans(Nat,
        Nat.add(z, M.total_znn_supply(rec_rest)),
        Nat.add(z, Nat.add(s, amt)),
        Nat.add(Nat.add(z, s), amt),
        cong(Nat, Nat, M.total_znn_supply(rec_rest), Nat.add(s, amt), x => Nat.add(z, x), ih),
        Equal.sym(Nat, Nat.add(Nat.add(z, s), amt), Nat.add(z, Nat.add(s, amt)), Arith.add_assoc(z, s, amt)))

law credit_acct_supply:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  {M.total_znn_supply(M.credit_acct(accts, a, amt)) == Nat.add(M.total_znn_supply(accts), amt) : Nat}

def credit_acct_supply(accts, a, amt):
  match accts:
    case Nil{}:
      credit_acct_nil_supply(a, amt)
    case M.DAcct{+k, +z, +d} <> +rest:
      credit_acct_step_supply(Nat.is_eq(k, a), k, z, d, rest, M.credit_acct(rest, a, amt), amt,
        credit_acct_supply(rest, a, amt))

law debit_acct_step_supply:
  for hit: Bool
  for k: Nat
  for +z: Nat
  for d: Maybe<&2, Nat>
  for +rest: List<&2, M.DelegAcct>
  for +rec_rest: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  for hle: {Nat.is_le(amt, M.pick_nat(hit, z, M.acct_bal(rest, a))) == True{} : Bool}
  for ih: ({Nat.is_le(amt, M.acct_bal(rest, a)) == True{} : Bool} ->
             {Nat.add(M.total_znn_supply(rec_rest), amt) == M.total_znn_supply(rest) : Nat})
  {Nat.add(M.total_znn_supply(M.debit_acct_step(hit, k, z, d, rest, rec_rest, amt)), amt) ==
   Nat.add(z, M.total_znn_supply(rest)) : Nat}

def debit_acct_step_supply(hit, k, z, d, rest, rec_rest, a, amt, hle, ih):
  match hit hle:
    case True{} ht:
      +s = M.total_znn_supply(rest)
      +dz = Nat.sub(z, amt)
      e1 = Equal.trans(Nat,
        Nat.add(Nat.add(dz, s), amt),
        Nat.add(dz, Nat.add(s, amt)),
        Nat.add(dz, Nat.add(amt, s)),
        Arith.add_assoc(dz, s, amt),
        cong(Nat, Nat, Nat.add(s, amt), Nat.add(amt, s), x => Nat.add(dz, x), Arith.add_comm(s, amt)))
      e2 = Equal.trans(Nat,
        Nat.add(dz, Nat.add(amt, s)),
        Nat.add(Nat.add(dz, amt), s),
        Nat.add(Nat.add(amt, dz), s),
        Equal.sym(Nat, Nat.add(Nat.add(dz, amt), s), Nat.add(dz, Nat.add(amt, s)), Arith.add_assoc(dz, amt, s)),
        cong(Nat, Nat, Nat.add(dz, amt), Nat.add(amt, dz), x => Nat.add(x, s), Arith.add_comm(dz, amt)))
      e3 = cong(Nat, Nat, Nat.add(amt, dz), z, x => Nat.add(x, s), Arith.nat_le_add_sub(z, amt, ht))
      Equal.trans(Nat,
        Nat.add(Nat.add(dz, s), amt),
        Nat.add(Nat.add(amt, dz), s),
        Nat.add(z, s),
        Equal.trans(Nat, Nat.add(Nat.add(dz, s), amt), Nat.add(dz, Nat.add(amt, s)), Nat.add(Nat.add(amt, dz), s), e1, e2),
        e3)
    case False{} hf:
      +s = M.total_znn_supply(rest)
      Equal.trans(Nat,
        Nat.add(Nat.add(z, M.total_znn_supply(rec_rest)), amt),
        Nat.add(z, Nat.add(M.total_znn_supply(rec_rest), amt)),
        Nat.add(z, s),
        Arith.add_assoc(z, M.total_znn_supply(rec_rest), amt),
        cong(Nat, Nat, Nat.add(M.total_znn_supply(rec_rest), amt), s, x => Nat.add(z, x), ih(hf)))

law debit_acct_supply:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  for hle: {Nat.is_le(amt, M.acct_bal(accts, a)) == True{} : Bool}
  {Nat.add(M.total_znn_supply(M.debit_acct(accts, a, amt)), amt) == M.total_znn_supply(accts) : Nat}

def debit_acct_supply(accts, a, amt, hle):
  match accts hle:
    case Nil{} h0:
      nat_le_antisym(amt, 0n, h0, Arith.nat_le_zero(amt))
    case M.DAcct{+k, +z, +d} <> +rest h1:
      debit_acct_step_supply(Nat.is_eq(k, a), k, z, d, rest, M.debit_acct(rest, a, amt), a, amt, h1,
        hr => debit_acct_supply(rest, a, amt, hr))

law transfer_acct_go_supply:
  for ok: Bool
  for +accts: List<&2, M.DelegAcct>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hok: {Nat.is_le(amt, M.acct_bal(accts, from)) == ok : Bool}
  {M.total_znn_supply(M.transfer_acct_go(ok, accts, from, to, amt)) == M.total_znn_supply(accts) : Nat}

def transfer_acct_go_supply(ok, accts, from, to, amt, hok):
  match ok hok:
    case False{} _:
      {==}
    case True{} ht:
      Equal.trans(Nat,
        M.total_znn_supply(M.credit_acct(M.debit_acct(accts, from, amt), to, amt)),
        Nat.add(M.total_znn_supply(M.debit_acct(accts, from, amt)), amt),
        M.total_znn_supply(accts),
        credit_acct_supply(M.debit_acct(accts, from, amt), to, amt),
        debit_acct_supply(accts, from, amt, ht))

law transfer_acct_supply:
  for +accts: List<&2, M.DelegAcct>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  {M.total_znn_supply(M.transfer_acct(accts, from, to, amt)) == M.total_znn_supply(accts) : Nat}

def transfer_acct_supply(accts, from, to, amt):
  transfer_acct_go_supply(Nat.is_le(amt, M.acct_bal(accts, from)), accts, from, to, amt, {==})

law ds_apply_live_op_supply:
  for op: M.LiveDelegOp
  for ds: M.DelegState
  {M.total_znn_supply(M.ds_live(M.ds_apply_live_op(op, ds))) ==
   Nat.add(M.total_znn_supply(M.ds_live(ds)), M.live_op_credit_amt(op)) : Nat}

def ds_apply_live_op_supply(op, ds):
  match op:
    case M.OpLiveDelegate{a, p}:
      match ds:
        case M.DState{+live, _}:
          Equal.trans(Nat,
            M.total_znn_supply(M.delegate_acct(live, a, p)),
            M.total_znn_supply(live),
            Nat.add(M.total_znn_supply(live), 0n),
            delegate_acct_supply_eq(live, a, p),
            Equal.sym(Nat, Nat.add(M.total_znn_supply(live), 0n), M.total_znn_supply(live), Arith.add_zero_r(M.total_znn_supply(live))))
    case M.OpLiveUndelegate{a}:
      match ds:
        case M.DState{+live, _}:
          Equal.trans(Nat,
            M.total_znn_supply(M.undelegate_acct(live, a)),
            M.total_znn_supply(live),
            Nat.add(M.total_znn_supply(live), 0n),
            undelegate_acct_supply_eq(live, a),
            Equal.sym(Nat, Nat.add(M.total_znn_supply(live), 0n), M.total_znn_supply(live), Arith.add_zero_r(M.total_znn_supply(live))))
    case M.OpLiveCredit{a, amt}:
      match ds:
        case M.DState{+live, _}:
          credit_acct_supply(live, a, amt)
    case M.OpLiveTransfer{from, to, amt}:
      match ds:
        case M.DState{+live, _}:
          Equal.trans(Nat,
            M.total_znn_supply(M.transfer_acct(live, from, to, amt)),
            M.total_znn_supply(live),
            Nat.add(M.total_znn_supply(live), 0n),
            transfer_acct_supply(live, from, to, amt),
            Equal.sym(Nat, Nat.add(M.total_znn_supply(live), 0n), M.total_znn_supply(live), Arith.add_zero_r(M.total_znn_supply(live))))

law ds_apply_live_ops_supply:
  for ops: List<&2, M.LiveDelegOp>
  for +ds: M.DelegState
  {M.total_znn_supply(M.ds_live(M.ds_apply_live_ops(ops, ds))) ==
   Nat.add(M.total_znn_supply(M.ds_live(ds)), M.live_ops_total_credits(ops)) : Nat}

def ds_apply_live_ops_supply(ops, ds):
  match ops:
    case Nil{}:
      Equal.sym(Nat, Nat.add(M.total_znn_supply(M.ds_live(ds)), 0n), M.total_znn_supply(M.ds_live(ds)),
        Arith.add_zero_r(M.total_znn_supply(M.ds_live(ds))))
    case +op <> +rest:
      +ds1 = M.ds_apply_live_op(op, ds)
      e1 = ds_apply_live_ops_supply(rest, ds1)
      e2 = cong(Nat, Nat, M.total_znn_supply(M.ds_live(ds1)),
             Nat.add(M.total_znn_supply(M.ds_live(ds)), M.live_op_credit_amt(op)),
             x => Nat.add(x, M.live_ops_total_credits(rest)),
             ds_apply_live_op_supply(op, ds))
      e3 = Arith.add_assoc(M.total_znn_supply(M.ds_live(ds)), M.live_op_credit_amt(op), M.live_ops_total_credits(rest))
      Equal.trans(Nat,
        M.total_znn_supply(M.ds_live(M.ds_apply_live_ops(rest, ds1))),
        Nat.add(M.total_znn_supply(M.ds_live(ds1)), M.live_ops_total_credits(rest)),
        Nat.add(M.total_znn_supply(M.ds_live(ds)), Nat.add(M.live_op_credit_amt(op), M.live_ops_total_credits(rest))),
        e1,
        Equal.trans(Nat,
          Nat.add(M.total_znn_supply(M.ds_live(ds1)), M.live_ops_total_credits(rest)),
          Nat.add(Nat.add(M.total_znn_supply(M.ds_live(ds)), M.live_op_credit_amt(op)), M.live_ops_total_credits(rest)),
          Nat.add(M.total_znn_supply(M.ds_live(ds)), Nat.add(M.live_op_credit_amt(op), M.live_ops_total_credits(rest))),
          e2, e3))

law credit_acct_nil_bal:
  for +a: Nat
  for +amt: Nat
  {M.acct_bal(M.credit_acct_nil(a, amt), a) == amt : Nat}

def credit_acct_nil_bal(a, amt):
  match amt:
    case 0n:
      {==}
    case 1n+ap:
      %sym_t(Nat.is_eq(a, a), Arith.nat_eq_refl(a)) : {M.pick_nat(_, 1n+ap, 0n) == 1n+ap : Nat}
      {==}

law credit_acct_step_bal:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for d: Maybe<&2, Nat>
  for +rest: List<&2, M.DelegAcct>
  for +rec_rest: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for ih: {M.acct_bal(rec_rest, a) == Nat.add(M.acct_bal(rest, a), amt) : Nat}
  {M.acct_bal(M.credit_acct_step(hit, k, z, d, rest, rec_rest, amt), a) ==
   Nat.add(M.pick_nat(hit, z, M.acct_bal(rest, a)), amt) : Nat}

def credit_acct_step_bal(hit, k, z, d, rest, rec_rest, a, amt, hhit, ih):
  match hit hhit:
    case True{} ht:
      %sym_t(Nat.is_eq(k, a), ht) : {M.pick_nat(_, Nat.add(z, amt), M.acct_bal(rest, a)) == Nat.add(z, amt) : Nat}
      {==}
    case False{} hf:
      %sym_f(Nat.is_eq(k, a), hf) : {M.pick_nat(_, z, M.acct_bal(rec_rest, a)) == Nat.add(M.acct_bal(rest, a), amt) : Nat}
      ih

law credit_acct_bal_eq:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  {M.acct_bal(M.credit_acct(accts, a, amt), a) == Nat.add(M.acct_bal(accts, a), amt) : Nat}

def credit_acct_bal_eq(accts, a, amt):
  match accts:
    case Nil{}:
      credit_acct_nil_bal(a, amt)
    case M.DAcct{+k, +z, +d} <> +rest:
      credit_acct_step_bal(Nat.is_eq(k, a), k, z, d, rest, M.credit_acct(rest, a, amt), a, amt, {==},
        credit_acct_bal_eq(rest, a, amt))

law credit_acct_nil_deleg:
  for a: Nat
  for amt: Nat
  {M.total_delegated_weight(M.credit_acct_nil(a, amt)) == 0n : Nat}

def credit_acct_nil_deleg(a, amt):
  match amt:
    case 0n:
      {==}
    case 1n+_:
      {==}

law credit_acct_missing_preserves_deleg:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +amt: Nat
  for hno: {M.acct_has(accts, a) == False{} : Bool}
  {M.total_delegated_weight(M.credit_acct(accts, a, amt)) == M.total_delegated_weight(accts) : Nat}

def credit_acct_missing_preserves_deleg(accts, a, amt, hno):
  match accts hno:
    case Nil{} _:
      credit_acct_nil_deleg(a, amt)
    case M.DAcct{+k, +z, +d} <> +rest h1:
      or_false_k(Nat.is_eq(k, a), M.acct_has(rest, a),
        {M.total_delegated_weight(M.credit_acct_step(Nat.is_eq(k, a), k, z, d, rest, M.credit_acct(rest, a, amt), amt)) ==
         Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest)) : Nat}, h1)(hka => hrest =>
          %sym_f(Nat.is_eq(k, a), hka) :
            {M.total_delegated_weight(M.credit_acct_step(_, k, z, d, rest, M.credit_acct(rest, a, amt), amt)) ==
             Nat.add(M.deleg_amt_if_some(d, z), M.total_delegated_weight(rest)) : Nat}
          cong(Nat, Nat, M.total_delegated_weight(M.credit_acct(rest, a, amt)), M.total_delegated_weight(rest),
            x => Nat.add(M.deleg_amt_if_some(d, z), x),
            credit_acct_missing_preserves_deleg(rest, a, amt, hrest)))

law debit_acct_step_bal_other:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for d: Maybe<&2, Nat>
  for +rest: List<&2, M.DelegAcct>
  for +rec_rest: List<&2, M.DelegAcct>
  for +a: Nat
  for +q: Nat
  for +amt: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for hne: {Nat.is_eq(a, q) == False{} : Bool}
  for ih: {M.acct_bal(rec_rest, q) == M.acct_bal(rest, q) : Nat}
  {M.acct_bal(M.debit_acct_step(hit, k, z, d, rest, rec_rest, amt), q) ==
   M.acct_bal(M.DAcct{k, z, d} <> rest, q) : Nat}

def debit_acct_step_bal_other(hit, k, z, d, rest, rec_rest, a, q, amt, hhit, hne, ih):
  match hit hhit:
    case True{} ht:
      eq_ka = Arith.nat_eq_to_equal(k, a, ht)
      hkq = Equal.trans(Bool, Nat.is_eq(k, q), Nat.is_eq(a, q), False{},
        cong(Nat, Bool, k, a, x => Nat.is_eq(x, q), eq_ka), hne)
      %sym_f(Nat.is_eq(k, q), hkq) :
        {M.pick_nat(_, Nat.sub(z, amt), M.acct_bal(rest, q)) == M.pick_nat(_, z, M.acct_bal(rest, q)) : Nat}
      {==}
    case False{} _:
      cong(Nat, Nat, M.acct_bal(rec_rest, q), M.acct_bal(rest, q), x => M.pick_nat(Nat.is_eq(k, q), z, x), ih)

law debit_acct_bal_other:
  for accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +q: Nat
  for +amt: Nat
  for hne: {Nat.is_eq(a, q) == False{} : Bool}
  {M.acct_bal(M.debit_acct(accts, a, amt), q) == M.acct_bal(accts, q) : Nat}

def debit_acct_bal_other(accts, a, q, amt, hne):
  match accts:
    case Nil{}:
      {==}
    case M.DAcct{+k, +z, +d} <> +rest:
      dup_k(Bool, Nat.is_eq(a, q), False{},
        {M.acct_bal(M.debit_acct_step(Nat.is_eq(k, a), k, z, d, rest, M.debit_acct(rest, a, amt), amt), q) ==
         M.acct_bal(M.DAcct{k, z, d} <> rest, q) : Nat}, hne)(h1 => h2 =>
          debit_acct_step_bal_other(Nat.is_eq(k, a), k, z, d, rest, M.debit_acct(rest, a, amt), a, q, amt, {==}, h1,
            debit_acct_bal_other(rest, a, q, amt, h2)))

law transfer_acct_to_bal:
  for +accts: List<&2, M.DelegAcct>
  for +from: Nat
  for +to: Nat
  for +amt: Nat
  for hne: {Nat.is_eq(from, to) == False{} : Bool}
  for hle: {Nat.is_le(amt, M.acct_bal(accts, from)) == True{} : Bool}
  {M.acct_bal(M.transfer_acct(accts, from, to, amt), to) == Nat.add(M.acct_bal(accts, to), amt) : Nat}

def transfer_acct_to_bal(accts, from, to, amt, hne, hle):
  %sym_t(Nat.is_le(amt, M.acct_bal(accts, from)), hle) :
    {M.acct_bal(M.transfer_acct_go(_, accts, from, to, amt), to) == Nat.add(M.acct_bal(accts, to), amt) : Nat}
  Equal.trans(Nat,
    M.acct_bal(M.credit_acct(M.debit_acct(accts, from, amt), to, amt), to),
    Nat.add(M.acct_bal(M.debit_acct(accts, from, amt), to), amt),
    Nat.add(M.acct_bal(accts, to), amt),
    credit_acct_bal_eq(M.debit_acct(accts, from, amt), to, amt),
    cong(Nat, Nat, M.acct_bal(M.debit_acct(accts, from, amt), to), M.acct_bal(accts, to),
      x => Nat.add(x, amt), debit_acct_bal_other(accts, from, to, amt, hne)))

def Laws.epoch_snapshot_isolated_across_live_ops(ops, ds, bk, nt, to, amt):
  +live = M.ds_live(ds)
  dup_k(List<&2, M.BackerEpochRow>,
    M.ds_snap(M.ds_apply_live_ops(ops, ds)), M.ds_snap(ds),
    {M.ds_snap(M.ds_apply_live_ops(ops, ds)) == M.ds_snap(ds) : List<&2, M.BackerEpochRow>}
    & {M.snap_backer_avg(M.ds_snap(M.ds_apply_live_ops(ops, ds)), bk, nt) == M.snap_backer_avg(M.ds_snap(ds), bk, nt) : Nat}
    & {M.total_znn_supply(M.ds_live(M.ds_apply_live_ops(ops, ds))) ==
       Nat.add(M.total_znn_supply(live), M.live_ops_total_credits(ops)) : Nat}
    & {M.total_znn_supply(M.transfer_acct(live, bk, to, amt)) == M.total_znn_supply(live) : Nat}
    & {M.acct_bal(M.credit_acct(live, to, amt), to) == Nat.add(M.acct_bal(live, to), amt) : Nat}
    & ({M.acct_has(live, to) == False{} : Bool} ->
         {M.total_delegated_weight(M.credit_acct(live, to, amt)) == M.total_delegated_weight(live) : Nat})
    & ({Nat.is_eq(bk, to) == False{} : Bool} ->
       {Nat.is_le(amt, M.acct_bal(live, bk)) == True{} : Bool} ->
         {M.acct_bal(M.transfer_acct(live, bk, to, amt), to) == Nat.add(M.acct_bal(live, to), amt) : Nat}),
    ds_apply_live_ops_preserves_snap(ops, ds))(e1 => e2 =>
      (e1,
       (cong(List<&2, M.BackerEpochRow>, Nat, M.ds_snap(M.ds_apply_live_ops(ops, ds)), M.ds_snap(ds),
          s => M.snap_backer_avg(s, bk, nt), e2),
        (ds_apply_live_ops_supply(ops, ds),
         (transfer_acct_supply(live, bk, to, amt),
          (credit_acct_bal_eq(live, to, amt),
           (hno => credit_acct_missing_preserves_deleg(live, to, amt, hno),
            hne => hle => transfer_acct_to_bal(live, bk, to, amt, hne, hle))))))))

# Law 8: epoch_backer_avg_bounded_by_max_tick
law sum_nats_le_cap_mul_len:
  for ws: List<&2, Nat>
  for +cap: Nat
  for hall: {M.all_le_nat(ws, cap) == True{} : Bool}
  {Nat.is_le(M.sum_nats(ws), Nat.mul(cap, List.length(&2, Nat, ws))) == True{} : Bool}

def sum_nats_le_cap_mul_len(ws, cap, hall):
  match ws:
    case Nil{}:
      Arith.nat_le_zero(Nat.mul(cap, 0n))
    case +w <> +rest:
      and_k(Nat.is_le(w, cap), M.all_le_nat(rest, cap),
        {Nat.is_le(Nat.add(w, M.sum_nats(rest)), Nat.mul(cap, 1n+List.length(&2, Nat, rest))) == True{} : Bool}, hall)(hw => hr =>
          h_step = Arith.nat_add_le_compat(w, cap, M.sum_nats(rest), Nat.mul(cap, List.length(&2, Nat, rest)),
            hw, sum_nats_le_cap_mul_len(rest, cap, hr))
          e_rhs = Equal.sym(Nat,
            Nat.mul(cap, 1n+List.length(&2, Nat, rest)),
            Nat.add(cap, Nat.mul(cap, List.length(&2, Nat, rest))),
            Arith.mul_succ_r(cap, List.length(&2, Nat, rest)))
          %e_rhs : {Nat.is_le(Nat.add(w, M.sum_nats(rest)), _) == True{} : Bool}
          h_step)

def Laws.epoch_backer_avg_bounded_by_max_tick(ws, cap, ntp, hall, hlen):
  h1 = sum_nats_le_cap_mul_len(ws, cap, hall)
  h2 = Arith.nat_mul_le_compat_l(cap, List.length(&2, Nat, ws), 1n+ntp, hlen)
  Arith.nat_div_le_of_mul_le(M.sum_nats(ws), cap, ntp,
    Arith.nat_le_trans(M.sum_nats(ws), Nat.mul(cap, List.length(&2, Nat, ws)), Nat.mul(cap, 1n+ntp), h1, h2))

# =============================================================================
# Section 3 Proofs: EpochRewardTermsSpork (Laws 9-12)
# =============================================================================

# Law 9: terms_spork_inactive_uses_live_terms
def Laws.terms_spork_inactive_uses_live_terms(recs, cur, e):
  {==}

# Helper lemmas for strictly sorted TermRec lists, upsert, scan, and prune
law cmp_lt_to_is_lt:
  for +a: Nat
  for +b: Nat
  for h: {Nat.cmp(a, b) == LT{} : Cmp}
  {Nat.is_lt(a, b) == True{} : Bool}

def cmp_lt_to_is_lt(a, b, h):
  cong(Cmp, Bool, Nat.cmp(a, b), LT{}, c => Cmp.is_lt(c), h)

law cmp_gt_to_is_lt_rev:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == GT{} : Cmp}
  {Nat.is_lt(b, a) == True{} : Bool}

def cmp_gt_to_is_lt_rev(a, b, h):
  match a b h:
    case 0n _ e:
      match b e:
        case 0n e2:
          Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(cong(Cmp, Bool, EQ{}, GT{}, c => Cmp.is_gt(c), e2)))
        case 1n+_ e2:
          Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(cong(Cmp, Bool, LT{}, GT{}, c => Cmp.is_gt(c), e2)))
    case 1n+_ 0n _:
      {==}
    case 1n+ap 1n+bp hp:
      cmp_gt_to_is_lt_rev(ap, bp, hp)

law cmp_eq_to_equal:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == EQ{} : Cmp}
  {a == b : Nat}

def cmp_eq_to_equal(a, b, h):
  Arith.nat_eq_to_equal(a, b, cong(Cmp, Bool, Nat.cmp(a, b), EQ{}, c => Cmp.is_eq(c), h))

law terms_sorted_from_weaken:
  for recs: List<&2, M.TermRec>
  for +p1: Nat
  for +p2: Nat
  for hle: {Nat.is_le(p1, p2) == True{} : Bool}
  for hs: {M.terms_sorted_from(recs, p2) == True{} : Bool}
  {M.terms_sorted_from(recs, p1) == True{} : Bool}

def terms_sorted_from_weaken(recs, p1, p2, hle, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+e, _} <> +rest:
      and_k(Nat.is_lt(p2, e), M.terms_sorted_from(rest, e),
        {Bool.and(Nat.is_lt(p1, e), M.terms_sorted_from(rest, e)) == True{} : Bool}, hs)(hlt => hr =>
          Arith.bool_and_intro(Nat.is_lt(p1, e), M.terms_sorted_from(rest, e),
            Arith.nat_le_trans_lt(p1, p2, e, hle, hlt), hr))

law terms_upsert_sorted_from_step:
  for c: Cmp
  for +e: Nat
  for +t: M.TermsPair
  for +re: Nat
  for +rt: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +prev: Nat
  for hc: {Nat.cmp(e, re) == c : Cmp}
  for hpe: {Nat.is_lt(prev, e) == True{} : Bool}
  for hpre: {Nat.is_lt(prev, re) == True{} : Bool}
  for hsrest: {M.terms_sorted_from(rest, re) == True{} : Bool}
  for ih: ({Nat.is_lt(re, e) == True{} : Bool} -> {M.terms_sorted_from(M.terms_upsert(rest, e, t), re) == True{} : Bool})
  {M.terms_sorted_from(M.terms_upsert_step(c, e, t, re, rt, rest, M.terms_upsert(rest, e, t)), prev) == True{} : Bool}

def terms_upsert_sorted_from_step(c, e, t, re, rt, rest, prev, hc, hpe, hpre, hsrest, ih):
  match c hc:
    case LT{} hlt:
      Arith.bool_and_intro(Nat.is_lt(prev, e),
        Bool.and(Nat.is_lt(e, re), M.terms_sorted_from(rest, re)),
        hpe, Arith.bool_and_intro(Nat.is_lt(e, re), M.terms_sorted_from(rest, re), cmp_lt_to_is_lt(e, re, hlt), hsrest))
    case EQ{} heq:
      eq_ere = cmp_eq_to_equal(e, re, heq)
      Arith.bool_and_intro(Nat.is_lt(prev, e), M.terms_sorted_from(rest, e),
        hpe,
        Equal.trans(Bool, M.terms_sorted_from(rest, e), M.terms_sorted_from(rest, re), True{},
          cong(Nat, Bool, e, re, x => M.terms_sorted_from(rest, x), eq_ere), hsrest))
    case GT{} hgt:
      Arith.bool_and_intro(Nat.is_lt(prev, re), M.terms_sorted_from(M.terms_upsert(rest, e, t), re),
        hpre, ih(cmp_gt_to_is_lt_rev(e, re, hgt)))

law terms_upsert_sorted_from:
  for recs: List<&2, M.TermRec>
  for +e: Nat
  for +t: M.TermsPair
  for +prev: Nat
  for hpe: {Nat.is_lt(prev, e) == True{} : Bool}
  for hs: {M.terms_sorted_from(recs, prev) == True{} : Bool}
  {M.terms_sorted_from(M.terms_upsert(recs, e, t), prev) == True{} : Bool}

def terms_upsert_sorted_from(recs, e, t, prev, hpe, hs):
  match recs:
    case Nil{}:
      Arith.bool_and_intro(Nat.is_lt(prev, e), True{}, hpe, {==})
    case M.TRec{+re, +rt} <> +rest:
      and_k(Nat.is_lt(prev, re), M.terms_sorted_from(rest, re),
        {M.terms_sorted_from(M.terms_upsert_step(Nat.cmp(e, re), e, t, re, rt, rest, M.terms_upsert(rest, e, t)), prev) == True{} : Bool}, hs)(hpre => hsr =>
          dup_k(Bool, M.terms_sorted_from(rest, re), True{},
            {M.terms_sorted_from(M.terms_upsert_step(Nat.cmp(e, re), e, t, re, rt, rest, M.terms_upsert(rest, e, t)), prev) == True{} : Bool}, hsr)(hsr1 => hsr2 =>
              terms_upsert_sorted_from_step(Nat.cmp(e, re), e, t, re, rt, rest, prev, {==}, hpe, hpre, hsr1,
                hree => terms_upsert_sorted_from(rest, e, t, re, hree, hsr2))))

law terms_upsert_sorted_step:
  for c: Cmp
  for +e: Nat
  for +t: M.TermsPair
  for +re: Nat
  for +rt: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for hc: {Nat.cmp(e, re) == c : Cmp}
  for hsrest: {M.terms_sorted_from(rest, re) == True{} : Bool}
  {M.terms_strictly_sorted(M.terms_upsert_step(c, e, t, re, rt, rest, M.terms_upsert(rest, e, t))) == True{} : Bool}

def terms_upsert_sorted_step(c, e, t, re, rt, rest, hc, hsrest):
  match c hc:
    case LT{} hlt:
      Arith.bool_and_intro(Nat.is_lt(e, re), M.terms_sorted_from(rest, re), cmp_lt_to_is_lt(e, re, hlt), hsrest)
    case EQ{} heq:
      eq_ere = cmp_eq_to_equal(e, re, heq)
      Equal.trans(Bool, M.terms_sorted_from(rest, e), M.terms_sorted_from(rest, re), True{},
        cong(Nat, Bool, e, re, x => M.terms_sorted_from(rest, x), eq_ere), hsrest)
    case GT{} hgt:
      terms_upsert_sorted_from(rest, e, t, re, cmp_gt_to_is_lt_rev(e, re, hgt), hsrest)

law terms_upsert_sorted:
  for recs: List<&2, M.TermRec>
  for +e: Nat
  for +t: M.TermsPair
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  {M.terms_strictly_sorted(M.terms_upsert(recs, e, t)) == True{} : Bool}

def terms_upsert_sorted(recs, e, t, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+re, +rt} <> +rest:
      terms_upsert_sorted_step(Nat.cmp(e, re), e, t, re, rt, rest, {==}, hs)

law prune_below_sorted_from_step:
  for keep: Bool
  for +e: Nat
  for +t: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +gov: Nat
  for +prev: Nat
  for hpe: {Nat.is_lt(prev, e) == True{} : Bool}
  for ih_e: {M.terms_sorted_from(M.prune_below_gov(rest, gov), e) == True{} : Bool}
  for ih_p: {M.terms_sorted_from(M.prune_below_gov(rest, gov), prev) == True{} : Bool}
  {M.terms_sorted_from(M.keep_rec_if(keep, M.TRec{e, t}, M.prune_below_gov(rest, gov)), prev) == True{} : Bool}

def prune_below_sorted_from_step(keep, e, t, rest, gov, prev, hpe, ih_e, ih_p):
  match keep:
    case True{}:
      Arith.bool_and_intro(Nat.is_lt(prev, e), M.terms_sorted_from(M.prune_below_gov(rest, gov), e), hpe, ih_e)
    case False{}:
      ih_p

law prune_below_sorted_from:
  for recs: List<&2, M.TermRec>
  for +gov: Nat
  for +prev: Nat
  for hs: {M.terms_sorted_from(recs, prev) == True{} : Bool}
  {M.terms_sorted_from(M.prune_below_gov(recs, gov), prev) == True{} : Bool}

def prune_below_sorted_from(recs, gov, prev, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+e, +t} <> +rest:
      and_k(Nat.is_lt(prev, e), M.terms_sorted_from(rest, e),
        {M.terms_sorted_from(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)), prev) == True{} : Bool}, hs)(hpe => hsr =>
          dup_k(Bool, M.terms_sorted_from(rest, e), True{},
            {M.terms_sorted_from(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)), prev) == True{} : Bool}, hsr)(hsr1 => hsr2 =>
              dup_k(Bool, Nat.is_lt(prev, e), True{},
                {M.terms_sorted_from(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)), prev) == True{} : Bool}, hpe)(hp1 => hp2 =>
                  prune_below_sorted_from_step(M.terms_prune_keep(e, gov), e, t, rest, gov, prev, hp1,
                    prune_below_sorted_from(rest, gov, e, hsr1),
                    prune_below_sorted_from(rest, gov, prev,
                      terms_sorted_from_weaken(rest, prev, e, Arith.nat_lt_implies_le(prev, e, hp2), hsr2))))))

law prune_below_sorted_step:
  for keep: Bool
  for +e: Nat
  for +t: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +gov: Nat
  for ih_from: {M.terms_sorted_from(M.prune_below_gov(rest, gov), e) == True{} : Bool}
  for ih_str: {M.terms_strictly_sorted(M.prune_below_gov(rest, gov)) == True{} : Bool}
  {M.terms_strictly_sorted(M.keep_rec_if(keep, M.TRec{e, t}, M.prune_below_gov(rest, gov))) == True{} : Bool}

def prune_below_sorted_step(keep, e, t, rest, gov, ih_from, ih_str):
  match keep:
    case True{}:
      ih_from
    case False{}:
      ih_str

law terms_sorted_from_implies_strict:
  for recs: List<&2, M.TermRec>
  for +prev: Nat
  for hs: {M.terms_sorted_from(recs, prev) == True{} : Bool}
  {M.terms_strictly_sorted(recs) == True{} : Bool}

def terms_sorted_from_implies_strict(recs, prev, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+e, _} <> +rest:
      Arith.bool_and_elim_r(Nat.is_lt(prev, e), M.terms_sorted_from(rest, e), hs)

law prune_below_sorted:
  for recs: List<&2, M.TermRec>
  for +gov: Nat
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  {M.terms_strictly_sorted(M.prune_below_gov(recs, gov)) == True{} : Bool}

def prune_below_sorted(recs, gov, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+e, +t} <> +rest:
      dup_k(Bool, M.terms_sorted_from(rest, e), True{},
        {M.terms_strictly_sorted(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov))) == True{} : Bool}, hs)(h1 => h2 =>
          prune_below_sorted_step(M.terms_prune_keep(e, gov), e, t, rest, gov,
            prune_below_sorted_from(rest, gov, e, h1),
            prune_below_sorted(rest, gov, terms_sorted_from_implies_strict(rest, e, h2))))

law prune_opt_sorted:
  for gov_opt: Maybe<&2, Nat>
  for +recs: List<&2, M.TermRec>
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  {M.terms_strictly_sorted(M.prune_with_opt(gov_opt, recs)) == True{} : Bool}

def prune_opt_sorted(gov_opt, recs, hs):
  match gov_opt:
    case None{}:
      hs
    case Some{g}:
      prune_below_sorted(recs, g, hs)

law update_nonempty_sorted:
  for recs: List<&2, M.TermRec>
  for +old_t: M.TermsPair
  for +new_t: M.TermsPair
  for +cur_e: Nat
  for +u: Nat
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  {M.terms_strictly_sorted(M.update_terms_nonempty(recs, old_t, new_t, cur_e, u)) == True{} : Bool}

def update_nonempty_sorted(recs, old_t, new_t, cur_e, u, hs):
  match recs:
    case Nil{}:
      {==}
    case +r <> +rest:
      terms_upsert_sorted(M.prune_terms_for_epoch(r <> rest, u), 1n+cur_e, new_t,
        prune_opt_sorted(M.governing_eff_scan(r <> rest, u, None{}), r <> rest, hs))

# Law 10: terms_update_effective_next_epoch_spec
def Laws.terms_update_effective_next_epoch_spec(recs, old_t, mid_t, new_t, cur_e, u):
  +nxt = {1n+cur_e : Nat}
  ((%sym_t(Nat.is_le(nxt, nxt), Arith.nat_le_refl(nxt)) :
      {M.pick_terms_step(_, new_t, old_t) == new_t : M.TermsPair}
    {==}),
   (hs => update_nonempty_sorted(recs, old_t, new_t, cur_e, u, hs),
    (hu =>
      h_lt_u = Arith.nat_le_trans_lt(u, cur_e, nxt, hu, Arith.nat_lt_succ_self(cur_e))
      hf_nxt_u = Arith.nat_le_false_of_lt(u, nxt, h_lt_u)
      %sym_t(Nat.is_le(0n, u), Arith.nat_le_zero(u)) : {
        M.resolve_terms_scan(
          M.terms_upsert(M.prune_with_opt(M.pick_maybe_nat_step(Nat.is_le(nxt, u), nxt, M.pick_maybe_nat_step(_, 0n, None{})), [M.TRec{0n, old_t}, M.TRec{nxt, mid_t}]), nxt, new_t),
          nxt, new_t) == new_t : M.TermsPair}
      %sym_f(Nat.is_le(nxt, u), hf_nxt_u) : {
        M.resolve_terms_scan(
          M.terms_upsert(M.prune_with_opt(M.pick_maybe_nat_step(_, nxt, Some{0n}), [M.TRec{0n, old_t}, M.TRec{nxt, mid_t}]), nxt, new_t),
          nxt, new_t) == new_t : M.TermsPair}
      %Equal.sym(Cmp, Nat.cmp(nxt, nxt), EQ{}, Arith.cmp_refl(nxt)) : {
        M.resolve_terms_scan(
          M.TRec{0n, old_t} <> M.terms_upsert_step(_, nxt, new_t, nxt, mid_t, Nil{}, [M.TRec{nxt, new_t}]),
          nxt, new_t) == new_t : M.TermsPair}
      %sym_t(Nat.is_le(nxt, nxt), Arith.nat_le_refl(nxt)) : {M.pick_terms_step(_, new_t, old_t) == new_t : M.TermsPair}
      {==},
     hu =>
      h_lt_u = Arith.nat_le_trans_lt(u, cur_e, nxt, hu, Arith.nat_lt_succ_self(cur_e))
      hf_nxt_u = Arith.nat_le_false_of_lt(u, nxt, h_lt_u)
      hf_nxt_cur = Arith.nat_le_false_of_lt(cur_e, nxt, Arith.nat_lt_succ_self(cur_e))
      %sym_t(Nat.is_le(0n, u), Arith.nat_le_zero(u)) : {
        M.resolve_terms_scan(
          M.terms_upsert(M.prune_with_opt(M.pick_maybe_nat_step(Nat.is_le(nxt, u), nxt, M.pick_maybe_nat_step(_, 0n, None{})), [M.TRec{0n, old_t}, M.TRec{nxt, mid_t}]), nxt, new_t),
          cur_e, new_t) == old_t : M.TermsPair}
      %sym_f(Nat.is_le(nxt, u), hf_nxt_u) : {
        M.resolve_terms_scan(
          M.terms_upsert(M.prune_with_opt(M.pick_maybe_nat_step(_, nxt, Some{0n}), [M.TRec{0n, old_t}, M.TRec{nxt, mid_t}]), nxt, new_t),
          cur_e, new_t) == old_t : M.TermsPair}
      %Equal.sym(Cmp, Nat.cmp(nxt, nxt), EQ{}, Arith.cmp_refl(nxt)) : {
        M.resolve_terms_scan(
          M.TRec{0n, old_t} <> M.terms_upsert_step(_, nxt, new_t, nxt, mid_t, Nil{}, [M.TRec{nxt, new_t}]),
          cur_e, new_t) == old_t : M.TermsPair}
      %sym_t(Nat.is_le(0n, cur_e), Arith.nat_le_zero(cur_e)) : {
        M.pick_terms_step(Nat.is_le(nxt, cur_e), new_t, M.pick_terms_step(_, old_t, new_t)) == old_t : M.TermsPair}
      %sym_f(Nat.is_le(nxt, cur_e), hf_nxt_cur) : {M.pick_terms_step(_, new_t, old_t) == old_t : M.TermsPair}
      {==})))

# Law 11: terms_unsettled_epochs_preserved
law terms_first_change_protects:
  for +old_t: M.TermsPair
  for +new_t: M.TermsPair
  for +cur_e: Nat
  for +u: Nat
  for +e: Nat
  for hle: {Nat.is_le(e, cur_e) == True{} : Bool}
  {M.resolve_terms(True{}, M.update_pillar_terms(True{}, Nil{}, old_t, new_t, cur_e, u), new_t, e) == old_t : M.TermsPair}

def terms_first_change_protects(old_t, new_t, cur_e, u, e, hle):
  hlt = Arith.nat_le_trans_lt(e, cur_e, 1n+cur_e, hle, Arith.nat_lt_succ_self(cur_e))
  hf = Arith.nat_le_false_of_lt(e, 1n+cur_e, hlt)
  %sym_t(Nat.is_le(0n, e), Arith.nat_le_zero(e)) :
    {M.pick_terms_step(Nat.is_le(1n+cur_e, e), new_t, M.pick_terms_step(_, old_t, new_t)) == old_t : M.TermsPair}
  %sym_f(Nat.is_le(1n+cur_e, e), hf) : {M.pick_terms_step(_, new_t, old_t) == old_t : M.TermsPair}
  {==}

def terms_has_eff(recs: List<&2, M.TermRec>, +g: Nat) -> Bool:
  match recs:
    case Nil{}:
      False{}
    case M.TRec{e, _} <> rest:
      Bool.or(Nat.is_eq(e, g), terms_has_eff(rest, g))

def maybe_nat_val(m: Maybe<&2, Nat>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{v}:
      v

def maybe_nat_is_some(m: Maybe<&2, Nat>) -> Bool:
  match m:
    case None{}:
      False{}
    case Some{_}:
      True{}

law some_nat_inj:
  for a: Nat
  for b: Nat
  for e: {Some{a} == Some{b} : Maybe<&2, Nat>}
  {a == b : Nat}

def some_nat_inj(a, b, e):
  cong(Maybe<&2, Nat>, Nat, Some{a}, Some{b}, m => maybe_nat_val(m), e)

law pick_maybe_nat_le_step:
  for le: Bool
  for +e: Nat
  for +best: Maybe<&2, Nat>
  for +target: Nat
  for +x: Nat
  for hle: {Nat.is_le(e, target) == le : Bool}
  for hb: (@+y: Nat -> {best == Some{y} : Maybe<&2, Nat>} -> {Nat.is_le(y, target) == True{} : Bool})
  for hx: {M.pick_maybe_nat_step(le, e, best) == Some{x} : Maybe<&2, Nat>}
  {Nat.is_le(x, target) == True{} : Bool}

def pick_maybe_nat_le_step(le, e, best, target, x, hle, hb, hx):
  match le hle hx:
    case True{} ht hs:
      ex = some_nat_inj(e, x, hs)
      %ex : {Nat.is_le(_, target) == True{} : Bool}
      ht
    case False{} _ hs:
      hb(x, hs)

law governing_scan_some_has_and_le:
  for recs: List<&2, M.TermRec>
  for +target: Nat
  for +best: Maybe<&2, Nat>
  for +g: Nat
  for hb: (@+x: Nat -> {best == Some{x} : Maybe<&2, Nat>} -> {Nat.is_le(x, target) == True{} : Bool})
  for heq: {M.governing_eff_scan(recs, target, best) == Some{g} : Maybe<&2, Nat>}
  {Nat.is_le(g, target) == True{} : Bool}

def governing_scan_some_has_and_le(recs, target, best, g, hb, heq):
  match recs:
    case Nil{}:
      hb(g, heq)
    case M.TRec{+e, _} <> rest:
      governing_scan_some_has_and_le(rest, target, M.pick_maybe_nat_step(Nat.is_le(e, target), e, best), g,
        x => hx => pick_maybe_nat_le_step(Nat.is_le(e, target), e, best, target, x, {==}, hb, hx), heq)

def maybe_eq_nat(m: Maybe<&2, Nat>, g: Nat) -> Bool:
  match m:
    case None{}:
      False{}
    case Some{v}:
      Nat.is_eq(v, g)

law pick_maybe_mem_false_step:
  for mb: Bool
  for +e: Nat
  for +rest: List<&2, M.TermRec>
  for +g: Nat
  for h: {Bool.or(mb, terms_has_eff(rest, g)) == True{} : Bool}
  {Bool.or(mb, Bool.or(Nat.is_eq(e, g), terms_has_eff(rest, g))) == True{} : Bool}

def pick_maybe_mem_false_step(mb, e, rest, g, h):
  match mb h:
    case True{} _:
      {==}
    case False{} hr:
      bool_or_true_r(Nat.is_eq(e, g), terms_has_eff(rest, g), hr)

law pick_maybe_mem_step:
  for le: Bool
  for +e: Nat
  for +best: Maybe<&2, Nat>
  for +rest: List<&2, M.TermRec>
  for +g: Nat
  for h: {Bool.or(maybe_eq_nat(M.pick_maybe_nat_step(le, e, best), g), terms_has_eff(rest, g)) == True{} : Bool}
  {Bool.or(maybe_eq_nat(best, g), Bool.or(Nat.is_eq(e, g), terms_has_eff(rest, g))) == True{} : Bool}

def pick_maybe_mem_step(le, e, best, rest, g, h):
  match le h:
    case True{} ht:
      bool_or_true_r(maybe_eq_nat(best, g), Bool.or(Nat.is_eq(e, g), terms_has_eff(rest, g)), ht)
    case False{} hf:
      pick_maybe_mem_false_step(maybe_eq_nat(best, g), e, rest, g, hf)

law governing_scan_mem_or_best:
  for recs: List<&2, M.TermRec>
  for +target: Nat
  for +best: Maybe<&2, Nat>
  for +g: Nat
  for heq: {M.governing_eff_scan(recs, target, best) == Some{g} : Maybe<&2, Nat>}
  {Bool.or(maybe_eq_nat(best, g), terms_has_eff(recs, g)) == True{} : Bool}

def governing_scan_mem_or_best(recs, target, best, g, heq):
  match recs:
    case Nil{}:
      match best heq:
        case None{} e_abs:
          Arith.absurd({False{} == True{} : Bool},
            Arith.bool_false_ne_true(cong(Maybe<&2, Nat>, Bool, None{}, Some{g}, m => maybe_nat_is_some(m), e_abs)))
        case Some{+v} es:
          bool_or_true_l(Nat.is_eq(v, g), False{}, nat_eq_of_equal(v, g, some_nat_inj(v, g, es)))
    case M.TRec{+e, _} <> +rest:
      ih = governing_scan_mem_or_best(rest, target, M.pick_maybe_nat_step(Nat.is_le(e, target), e, best), g, heq)
      pick_maybe_mem_step(Nat.is_le(e, target), e, best, rest, g, ih)

law prune_below_scan_eq_step:
  for eqg: Bool
  for keep: Bool
  for +e: Nat
  for +t: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +gov: Nat
  for +target: Nat
  for +b1: M.TermsPair
  for +b2: M.TermsPair
  for heqg: {Nat.is_eq(e, gov) == eqg : Bool}
  for hkeep: {M.terms_prune_keep(e, gov) == keep : Bool}
  for hgle: {Nat.is_le(gov, target) == True{} : Bool}
  for hmem: {Bool.or(eqg, terms_has_eff(rest, gov)) == True{} : Bool}
  for ih: (@+x1: M.TermsPair -> @+x2: M.TermsPair -> {terms_has_eff(rest, gov) == True{} : Bool} ->
           {M.resolve_terms_scan(M.prune_below_gov(rest, gov), target, x1) == M.resolve_terms_scan(rest, target, x2) : M.TermsPair})
  for h_same: (@+x: M.TermsPair -> {e == gov : Nat} -> {M.resolve_terms_scan(M.prune_below_gov(rest, gov), target, x) == M.resolve_terms_scan(rest, target, x) : M.TermsPair})
  {M.resolve_terms_scan(M.keep_rec_if(keep, M.TRec{e, t}, M.prune_below_gov(rest, gov)), target, b1) ==
   M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(e, target), t, b2)) : M.TermsPair}

def prune_below_scan_eq_step(eqg, keep, e, t, rest, gov, target, b1, b2, heqg, hkeep, hgle, hmem, ih, h_same):
  match eqg keep heqg hkeep:
    case True{} True{} ht _:
      eq_eg = Arith.nat_eq_to_equal(e, gov, ht)
      dup_k(Nat, e, gov,
        {M.resolve_terms_scan(M.prune_below_gov(rest, gov), target, M.pick_terms_step(Nat.is_le(e, target), t, b1)) ==
         M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(e, target), t, b2)) : M.TermsPair}, eq_eg)(eq1 => eq2 =>
          he_le = Equal.trans(Bool, Nat.is_le(e, target), Nat.is_le(gov, target), True{},
            cong(Nat, Bool, e, gov, x => Nat.is_le(x, target), eq1), hgle)
          %sym_t(Nat.is_le(e, target), he_le) : {
            M.resolve_terms_scan(M.prune_below_gov(rest, gov), target, M.pick_terms_step(_, t, b1)) ==
            M.resolve_terms_scan(rest, target, M.pick_terms_step(_, t, b2)) : M.TermsPair}
          h_same(t, eq2))
    case True{} False{} ht hf:
      eq_eg = Arith.nat_eq_to_equal(e, gov, ht)
      h_ge_t = Equal.trans(Bool, Nat.is_le(gov, e), Nat.is_le(gov, gov), True{},
        cong(Nat, Bool, e, gov, x => Nat.is_le(gov, x), eq_eg), Arith.nat_le_refl(gov))
      Arith.absurd({M.resolve_terms_scan(M.prune_below_gov(rest, gov), target, b1) ==
        M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(e, target), t, b2)) : M.TermsPair},
        Arith.bool_true_ne_false(Equal.trans(Bool, True{}, Nat.is_le(gov, e), False{}, Equal.sym(Bool, Nat.is_le(gov, e), True{}, h_ge_t), hf)))
    case False{} True{} _ _:
      ih(M.pick_terms_step(Nat.is_le(e, target), t, b1), M.pick_terms_step(Nat.is_le(e, target), t, b2), hmem)
    case False{} False{} _ _:
      ih(b1, M.pick_terms_step(Nat.is_le(e, target), t, b2), hmem)

law prune_below_all_ge_id:
  for recs: List<&2, M.TermRec>
  for +gov: Nat
  for hs: {M.terms_sorted_from(recs, gov) == True{} : Bool}
  {M.prune_below_gov(recs, gov) == recs : List<&2, M.TermRec>}

def prune_below_all_ge_id(recs, gov, hs):
  match recs:
    case Nil{}:
      {==}
    case M.TRec{+e, +t} <> +rest:
      and_k(Nat.is_lt(gov, e), M.terms_sorted_from(rest, e),
        {M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)) == M.TRec{e, t} <> rest : List<&2, M.TermRec>}, hs)(hlt => hsr =>
          dup_k(Bool, Nat.is_lt(gov, e), True{},
            {M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)) == M.TRec{e, t} <> rest : List<&2, M.TermRec>}, hlt)(h1 => h2 =>
              hle = Arith.nat_lt_implies_le(gov, e, h1)
              %sym_t(Nat.is_le(gov, e), hle) : {M.keep_rec_if(_, M.TRec{e, t}, M.prune_below_gov(rest, gov)) == M.TRec{e, t} <> rest : List<&2, M.TermRec>}
              cong(List<&2, M.TermRec>, List<&2, M.TermRec>, M.prune_below_gov(rest, gov), rest, rs => M.TRec{e, t} <> rs,
                prune_below_all_ge_id(rest, gov, terms_sorted_from_weaken(rest, gov, e, Arith.nat_lt_implies_le(gov, e, h2), hsr)))))

law prune_below_scan_eq:
  for recs: List<&2, M.TermRec>
  for +gov: Nat
  for +target: Nat
  for +b1: M.TermsPair
  for +b2: M.TermsPair
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  for hgle: {Nat.is_le(gov, target) == True{} : Bool}
  for hmem: {terms_has_eff(recs, gov) == True{} : Bool}
  {M.resolve_terms_scan(M.prune_below_gov(recs, gov), target, b1) == M.resolve_terms_scan(recs, target, b2) : M.TermsPair}

def prune_below_scan_eq(recs, gov, target, b1, b2, hs, hgle, hmem):
  match recs:
    case Nil{}:
      Arith.absurd({b1 == b2 : M.TermsPair}, Arith.bool_false_ne_true(hmem))
    case M.TRec{+e, +t} <> +rest:
      dup_k(Bool, M.terms_sorted_from(rest, e), True{},
        {M.resolve_terms_scan(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)), target, b1) ==
         M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(e, target), t, b2)) : M.TermsPair}, hs)(hs1 => hs2 =>
          dup_k(Bool, Nat.is_le(gov, target), True{},
            {M.resolve_terms_scan(M.keep_rec_if(M.terms_prune_keep(e, gov), M.TRec{e, t}, M.prune_below_gov(rest, gov)), target, b1) ==
             M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(e, target), t, b2)) : M.TermsPair}, hgle)(hg1 => hg2 =>
              prune_below_scan_eq_step(Nat.is_eq(e, gov), M.terms_prune_keep(e, gov), e, t, rest, gov, target, b1, b2, {==}, {==}, hg1, hmem,
                x1 => x2 => hm => prune_below_scan_eq(rest, gov, target, x1, x2, terms_sorted_from_implies_strict(rest, e, hs1), hg2, hm),
                x => eq_eg =>
                  hs_gov = Equal.trans(Bool, M.terms_sorted_from(rest, gov), M.terms_sorted_from(rest, e), True{},
                    cong(Nat, Bool, gov, e, k => M.terms_sorted_from(rest, k), Equal.sym(Nat, e, gov, eq_eg)), hs2)
                  cong(List<&2, M.TermRec>, M.TermsPair, M.prune_below_gov(rest, gov), rest, rs => M.resolve_terms_scan(rs, target, x),
                    prune_below_all_ge_id(rest, gov, hs_gov)))))

law none_ne_some_nat_le:
  for +x: Nat
  for +target: Nat
  for e: {None{} == Some{x} : Maybe<&2, Nat>}
  {Nat.is_le(x, target) == True{} : Bool}

def none_ne_some_nat_le(x, target, e):
  Arith.absurd({Nat.is_le(x, target) == True{} : Bool},
    Arith.bool_false_ne_true(cong(Maybe<&2, Nat>, Bool, None{}, Some{x}, m => maybe_nat_is_some(m), e)))

law prune_with_opt_scan_eq:
  for gov_opt: Maybe<&2, Nat>
  for +recs: List<&2, M.TermRec>
  for +cur: M.TermsPair
  for +target: Nat
  for +e: Nat
  for hgov: {M.governing_eff_scan(recs, target, None{}) == gov_opt : Maybe<&2, Nat>}
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  for hge: {Nat.is_le(target, e) == True{} : Bool}
  {M.resolve_terms_scan(M.prune_with_opt(gov_opt, recs), e, cur) == M.resolve_terms_scan(recs, e, cur) : M.TermsPair}

def prune_with_opt_scan_eq(gov_opt, recs, cur, target, e, hgov, hs, hge):
  match gov_opt hgov:
    case None{} _:
      {==}
    case Some{+g} hg:
      dup_k(Maybe<&2, Nat>, M.governing_eff_scan(recs, target, None{}), Some{g},
        {M.resolve_terms_scan(M.prune_below_gov(recs, g), e, cur) == M.resolve_terms_scan(recs, e, cur) : M.TermsPair}, hg)(hg1 => hg2 =>
          h_g_le_t = governing_scan_some_has_and_le(recs, target, None{}, g, x => hx => none_ne_some_nat_le(x, target, hx), hg1)
          h_g_le_e = Arith.nat_le_trans(g, target, e, h_g_le_t, hge)
          h_mem = governing_scan_mem_or_best(recs, target, None{}, g, hg2)
          prune_below_scan_eq(recs, g, e, cur, cur, hs, h_g_le_e, h_mem))

law upsert_gt_scan_unchanged_step:
  for c: Cmp
  for +ins_e: Nat
  for +ins_t: M.TermsPair
  for +re: Nat
  for +rt: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +target: Nat
  for +best: M.TermsPair
  for hc: {Nat.cmp(ins_e, re) == c : Cmp}
  for hgt: {Nat.is_lt(target, ins_e) == True{} : Bool}
  for ih: (@+b: M.TermsPair -> {M.resolve_terms_scan(M.terms_upsert(rest, ins_e, ins_t), target, b) == M.resolve_terms_scan(rest, target, b) : M.TermsPair})
  {M.resolve_terms_scan(M.terms_upsert_step(c, ins_e, ins_t, re, rt, rest, M.terms_upsert(rest, ins_e, ins_t)), target, best) ==
   M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, best)) : M.TermsPair}

def upsert_gt_scan_unchanged_step(c, ins_e, ins_t, re, rt, rest, target, best, hc, hgt, ih):
  match c hc:
    case LT{} _:
      hf = Arith.nat_le_false_of_lt(target, ins_e, hgt)
      %sym_f(Nat.is_le(ins_e, target), hf) : {
        M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, M.pick_terms_step(_, ins_t, best))) ==
        M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, best)) : M.TermsPair}
      {==}
    case EQ{} heq:
      eq_ir = cmp_eq_to_equal(ins_e, re, heq)
      hf_i = Arith.nat_le_false_of_lt(target, ins_e, hgt)
      dup_k(Bool, Nat.is_le(ins_e, target), False{},
        {M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(ins_e, target), ins_t, best)) ==
         M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, best)) : M.TermsPair}, hf_i)(hfi1 => hfi2 =>
          hf_r = Equal.trans(Bool, Nat.is_le(re, target), Nat.is_le(ins_e, target), False{},
            cong(Nat, Bool, re, ins_e, x => Nat.is_le(x, target), Equal.sym(Nat, ins_e, re, eq_ir)), hfi1)
          %sym_f(Nat.is_le(ins_e, target), hfi2) : {
            M.resolve_terms_scan(rest, target, M.pick_terms_step(_, ins_t, best)) ==
            M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, best)) : M.TermsPair}
          %sym_f(Nat.is_le(re, target), hf_r) : {
            M.resolve_terms_scan(rest, target, best) ==
            M.resolve_terms_scan(rest, target, M.pick_terms_step(_, rt, best)) : M.TermsPair}
          {==})
    case GT{} _:
      ih(M.pick_terms_step(Nat.is_le(re, target), rt, best))

law upsert_gt_scan_unchanged:
  for recs: List<&2, M.TermRec>
  for +ins_e: Nat
  for +ins_t: M.TermsPair
  for +target: Nat
  for +best: M.TermsPair
  for hgt: {Nat.is_lt(target, ins_e) == True{} : Bool}
  {M.resolve_terms_scan(M.terms_upsert(recs, ins_e, ins_t), target, best) == M.resolve_terms_scan(recs, target, best) : M.TermsPair}

def upsert_gt_scan_unchanged(recs, ins_e, ins_t, target, best, hgt):
  match recs:
    case Nil{}:
      hf = Arith.nat_le_false_of_lt(target, ins_e, hgt)
      %sym_f(Nat.is_le(ins_e, target), hf) : {M.pick_terms_step(_, ins_t, best) == best : M.TermsPair}
      {==}
    case M.TRec{+re, +rt} <> +rest:
      dup_k(Bool, Nat.is_lt(target, ins_e), True{},
        {M.resolve_terms_scan(M.terms_upsert_step(Nat.cmp(ins_e, re), ins_e, ins_t, re, rt, rest, M.terms_upsert(rest, ins_e, ins_t)), target, best) ==
         M.resolve_terms_scan(rest, target, M.pick_terms_step(Nat.is_le(re, target), rt, best)) : M.TermsPair}, hgt)(h1 => h2 =>
          upsert_gt_scan_unchanged_step(Nat.cmp(ins_e, re), ins_e, ins_t, re, rt, rest, target, best, {==}, h1,
            b => upsert_gt_scan_unchanged(rest, ins_e, ins_t, target, b, h2)))

law scan_indep_of_best_when_head_le:
  for +e0: Nat
  for +t0: M.TermsPair
  for +rest: List<&2, M.TermRec>
  for +target: Nat
  for +b1: M.TermsPair
  for +b2: M.TermsPair
  for hle: {Nat.is_le(e0, target) == True{} : Bool}
  {M.resolve_terms_scan(M.TRec{e0, t0} <> rest, target, b1) == M.resolve_terms_scan(M.TRec{e0, t0} <> rest, target, b2) : M.TermsPair}

def scan_indep_of_best_when_head_le(e0, t0, rest, target, b1, b2, hle):
  %sym_t(Nat.is_le(e0, target), hle) : {
    M.resolve_terms_scan(rest, target, M.pick_terms_step(_, t0, b1)) ==
    M.resolve_terms_scan(rest, target, M.pick_terms_step(_, t0, b2)) : M.TermsPair}
  {==}

law terms_update_preserves_unsettled:
  for +recs: List<&2, M.TermRec>
  for +old_t: M.TermsPair
  for +new_t: M.TermsPair
  for +cur_e: Nat
  for +u: Nat
  for +e: Nat
  for hs: {M.terms_strictly_sorted(recs) == True{} : Bool}
  for hcov: {M.terms_head_le(recs, u) == True{} : Bool}
  for hue: {Nat.is_le(u, e) == True{} : Bool}
  for hec: {Nat.is_le(e, cur_e) == True{} : Bool}
  {M.resolve_terms(True{}, M.update_pillar_terms(True{}, recs, old_t, new_t, cur_e, u), new_t, e) ==
   M.resolve_terms(True{}, recs, old_t, e) : M.TermsPair}

def terms_update_preserves_unsettled(recs, old_t, new_t, cur_e, u, e, hs, hcov, hue, hec):
  match recs hs hcov:
    case Nil{} _ _:
      terms_first_change_protects(old_t, new_t, cur_e, u, e, hec)
    case M.TRec{+e0, +t0} <> +rest hs0 hle0:
      +rs = {M.TRec{e0, t0} <> rest : List<&2, M.TermRec>}
      +pruned = M.prune_terms_for_epoch(rs, u)
      h_lt = Arith.nat_le_trans_lt(e, cur_e, 1n+cur_e, hec, Arith.nat_lt_succ_self(cur_e))
      dup_k(Bool, Nat.is_le(u, e), True{},
        {M.resolve_terms_scan(M.terms_upsert(pruned, 1n+cur_e, new_t), e, new_t) ==
         M.resolve_terms_scan(rs, e, old_t) : M.TermsPair}, hue)(hue1 => hue2 =>
          e1 = upsert_gt_scan_unchanged(pruned, 1n+cur_e, new_t, e, new_t, h_lt)
          e2 = prune_with_opt_scan_eq(M.governing_eff_scan(rs, u, None{}), rs, new_t, u, e, {==}, hs0, hue1)
          e3 = scan_indep_of_best_when_head_le(e0, t0, rest, e, new_t, old_t, Arith.nat_le_trans(e0, u, e, hle0, hue2))
          Equal.trans(M.TermsPair,
            M.resolve_terms_scan(M.terms_upsert(pruned, 1n+cur_e, new_t), e, new_t),
            M.resolve_terms_scan(pruned, e, new_t),
            M.resolve_terms_scan(rs, e, old_t),
            e1, Equal.trans(M.TermsPair, M.resolve_terms_scan(pruned, e, new_t), M.resolve_terms_scan(rs, e, new_t), M.resolve_terms_scan(rs, e, old_t), e2, e3)))

def Laws.terms_unsettled_epochs_preserved(recs, old_t, new_t, cur_e, u, e):
  (hle => terms_first_change_protects(old_t, new_t, cur_e, u, e, hle),
   (hs => hcov => hue => hec => terms_update_preserves_unsettled(recs, old_t, new_t, cur_e, u, e, hs, hcov, hue, hec),
    hs => hge =>
      dup_k(Bool, M.terms_strictly_sorted(recs), True{},
        {M.resolve_terms(True{}, M.prune_terms_for_epoch(recs, u), old_t, e) == M.resolve_terms(True{}, recs, old_t, e) : M.TermsPair}
        & {M.terms_strictly_sorted(M.prune_terms_for_epoch(recs, u)) == True{} : Bool}, hs)(hs1 => hs2 =>
          (prune_with_opt_scan_eq(M.governing_eff_scan(recs, u, None{}), recs, old_t, u, e, {==}, hs1, hge),
           prune_opt_sorted(M.governing_eff_scan(recs, u, None{}), recs, hs2)))))

# Law 12: terms_percentages_bounded_by_100
def Laws.terms_percentages_bounded_by_100(gb, gd, hv):
  and_k(Nat.is_le(gb, 100n), Nat.is_le(gd, 100n),
    {Nat.is_le(gb, 100n) == True{} : Bool} & {Nat.is_le(gd, 100n) == True{} : Bool}, hv)(h1 => h2 => (h1, h2))

# =============================================================================
# Section 4 Proofs: Pillar Two-Pool Split & Zero-Backer Fallback (Laws 13-17)
# =============================================================================

# Law 13: pillar_zero_denominator_earns_zero
law pillar_deleg_zero_exp:
  for d_mom: Nat
  for prod: Nat
  for w_p: Nat
  for b_exp: Nat
  for w_tot: Nat
  {M.pillar_deleg_reward(d_mom, prod, 0n, w_p, b_exp, w_tot) == 0n : Nat}

def pillar_deleg_zero_exp(d_mom, prod, w_p, b_exp, w_tot):
  match w_tot:
    case 0n:
      {==}
    case 1n+_:
      {==}

law pillar_deleg_zero_wtot:
  for d_mom: Nat
  for prod: Nat
  for exp_n: Nat
  for w_p: Nat
  for b_exp: Nat
  {M.pillar_deleg_reward(d_mom, prod, exp_n, w_p, b_exp, 0n) == 0n : Nat}

def pillar_deleg_zero_wtot(d_mom, prod, exp_n, w_p, b_exp):
  match exp_n:
    case 0n:
      {==}
    case 1n+_:
      {==}

def Laws.pillar_zero_denominator_earns_zero(p_mom, d_mom, prod, exp_n, w_p, b_exp, w_tot):
  ({==},
   (pillar_deleg_zero_exp(d_mom, prod, w_p, b_exp, w_tot),
    pillar_deleg_zero_wtot(d_mom, prod, exp_n, w_p, b_exp)))

# Law 14: pillar_owner_plus_to_give_equals_total
law pillar_to_give_le_total:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  for hgb: {Nat.is_le(gb, 100n) == True{} : Bool}
  for hgd: {Nat.is_le(gd, 100n) == True{} : Bool}
  {Nat.is_le(M.pillar_to_give(br, dr, gb, gd), Nat.add(br, dr)) == True{} : Bool}

def pillar_to_give_le_total(br, dr, gb, gd, hgb, hgd):
  h1 = Arith.nat_mul_le_compat_r(gb, 100n, br, hgb)
  h2 = Arith.nat_mul_le_compat_r(gd, 100n, dr, hgd)
  h_sum = Arith.nat_add_le_compat(Nat.mul(gb, br), Nat.mul(100n, br), Nat.mul(gd, dr), Nat.mul(100n, dr), h1, h2)
  e_rhs = Equal.trans(Nat,
    Nat.add(Nat.mul(100n, br), Nat.mul(100n, dr)),
    Nat.mul(100n, Nat.add(br, dr)),
    Nat.mul(Nat.add(br, dr), 100n),
    Equal.sym(Nat, Nat.mul(100n, Nat.add(br, dr)), Nat.add(Nat.mul(100n, br), Nat.mul(100n, dr)), Arith.mul_add_distr_l(100n, br, dr)),
    Arith.mul_comm(100n, Nat.add(br, dr)))
  h_bound = Equal.trans(Bool,
    Nat.is_le(Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr)), Nat.mul(Nat.add(br, dr), 100n)),
    Nat.is_le(Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr)), Nat.add(Nat.mul(100n, br), Nat.mul(100n, dr))),
    True{},
    cong(Nat, Bool, Nat.mul(Nat.add(br, dr), 100n), Nat.add(Nat.mul(100n, br), Nat.mul(100n, dr)),
      x => Nat.is_le(Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr)), x),
      Equal.sym(Nat, Nat.add(Nat.mul(100n, br), Nat.mul(100n, dr)), Nat.mul(Nat.add(br, dr), 100n), e_rhs)),
    h_sum)
  Arith.nat_div_le_of_mul_le(Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr)), Nat.add(br, dr), 99n, h_bound)

law pillar_owner_plus_tg_eq:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  for hgb: {Nat.is_le(gb, 100n) == True{} : Bool}
  for hgd: {Nat.is_le(gd, 100n) == True{} : Bool}
  {Nat.add(Nat.sub(Nat.add(br, dr), M.pillar_to_give(br, dr, gb, gd)),
     M.pillar_to_give(br, dr, gb, gd)) == Nat.add(br, dr) : Nat}

def pillar_owner_plus_tg_eq(br, dr, gb, gd, hgb, hgd):
  +tg = M.pillar_to_give(br, dr, gb, gd)
  +tot = Nat.add(br, dr)
  hle = pillar_to_give_le_total(br, dr, gb, gd, hgb, hgd)
  Equal.trans(Nat,
    Nat.add(Nat.sub(tot, tg), tg),
    Nat.add(tg, Nat.sub(tot, tg)),
    tot,
    Arith.add_comm(Nat.sub(tot, tg), tg),
    Arith.nat_le_add_sub(tot, tg, hle))

def Laws.pillar_owner_plus_to_give_equals_total(br, dr, gb, gd):
  ({==},
   hgb => hgd =>
     dup_k(Bool, Nat.is_le(gb, 100n), True{},
       {Nat.is_le(M.pillar_to_give(br, dr, gb, gd), Nat.add(br, dr)) == True{} : Bool}
       & {Nat.add(Nat.sub(Nat.add(br, dr), M.pillar_to_give(br, dr, gb, gd)),
            M.pillar_to_give(br, dr, gb, gd)) == Nat.add(br, dr) : Nat}, hgb)(hgb1 => hgb2 =>
         dup_k(Bool, Nat.is_le(gd, 100n), True{},
           {Nat.is_le(M.pillar_to_give(br, dr, gb, gd), Nat.add(br, dr)) == True{} : Bool}
           & {Nat.add(Nat.sub(Nat.add(br, dr), M.pillar_to_give(br, dr, gb, gd)),
                M.pillar_to_give(br, dr, gb, gd)) == Nat.add(br, dr) : Nat}, hgd)(hgd1 => hgd2 =>
             (pillar_to_give_le_total(br, dr, gb, gd, hgb1, hgd1),
              pillar_owner_plus_tg_eq(br, dr, gb, gd, hgb2, hgd2)))))

# Law 15: pillar_zero_backer_fallback_pays_withdraw_addr
def Laws.pillar_zero_backer_fallback_pays_withdraw_addr(br, dr, gb, gd, ws, hgb, hgd):
  (pillar_owner_plus_tg_eq(br, dr, gb, gd, hgb, hgd), {==})

# Law 16: pillar_deleg_reward_monotone_in_produced
def Laws.pillar_deleg_reward_monotone_in_produced(d_mom, p1, p2, exp_n, w_p, b_exp, w_tot, hle):
  match exp_n w_tot:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      {==}
    case 1n+_ 0n:
      {==}
    case 1n+ep 1n+wp:
      +k = Nat.mul(w_p, b_exp)
      h_inner = Arith.nat_mul_le_compat_r(p1, p2, k, hle)
      h_num = Arith.nat_mul_le_compat_l(d_mom, Nat.mul(p1, k), Nat.mul(p2, k), h_inner)
      h_div1 = nat_div_monotone(Nat.mul(d_mom, Nat.mul(p1, k)), Nat.mul(d_mom, Nat.mul(p2, k)), ep, h_num)
      nat_div_monotone(
        Nat.div(Nat.mul(d_mom, Nat.mul(p1, k)), 1n+ep),
        Nat.div(Nat.mul(d_mom, Nat.mul(p2, k)), 1n+ep),
        wp, h_div1)

# Law 17: pillar_full_production_bounded_by_epoch_deleg_pool
def Laws.pillar_full_production_bounded_by_epoch_deleg_pool(d_mom, prod, ep, w_p, b_exp, wp, hpe, hww):
  +e = {1n+ep : Nat}
  +wt = {1n+wp : Nat}
  +pool = Nat.mul(d_mom, b_exp)
  +num = Nat.mul(d_mom, Nat.mul(prod, Nat.mul(w_p, b_exp)))
  +mid = Nat.mul(d_mom, Nat.mul(w_p, b_exp))
  h1 = Arith.nat_mul_le_compat_l(d_mom, Nat.mul(prod, Nat.mul(w_p, b_exp)), Nat.mul(e, Nat.mul(w_p, b_exp)),
    Arith.nat_mul_le_compat_r(prod, e, Nat.mul(w_p, b_exp), hpe))
  e_rearr1 = Equal.trans(Nat,
    Nat.mul(d_mom, Nat.mul(e, Nat.mul(w_p, b_exp))),
    Nat.mul(Nat.mul(d_mom, e), Nat.mul(w_p, b_exp)),
    Nat.mul(mid, e),
    Equal.sym(Nat, Nat.mul(Nat.mul(d_mom, e), Nat.mul(w_p, b_exp)), Nat.mul(d_mom, Nat.mul(e, Nat.mul(w_p, b_exp))),
      Arith.mul_assoc(d_mom, e, Nat.mul(w_p, b_exp))),
    Equal.trans(Nat,
      Nat.mul(Nat.mul(d_mom, e), Nat.mul(w_p, b_exp)),
      Nat.mul(Nat.mul(e, d_mom), Nat.mul(w_p, b_exp)),
      Nat.mul(mid, e),
      cong(Nat, Nat, Nat.mul(d_mom, e), Nat.mul(e, d_mom), x => Nat.mul(x, Nat.mul(w_p, b_exp)), Arith.mul_comm(d_mom, e)),
      Equal.trans(Nat,
        Nat.mul(Nat.mul(e, d_mom), Nat.mul(w_p, b_exp)),
        Nat.mul(e, mid),
        Nat.mul(mid, e),
        Arith.mul_assoc(e, d_mom, Nat.mul(w_p, b_exp)),
        Arith.mul_comm(e, mid))))
  h1_m = Equal.trans(Bool, Nat.is_le(num, Nat.mul(mid, e)), Nat.is_le(num, Nat.mul(d_mom, Nat.mul(e, Nat.mul(w_p, b_exp)))), True{},
    cong(Nat, Bool, Nat.mul(mid, e), Nat.mul(d_mom, Nat.mul(e, Nat.mul(w_p, b_exp))), x => Nat.is_le(num, x),
      Equal.sym(Nat, Nat.mul(d_mom, Nat.mul(e, Nat.mul(w_p, b_exp))), Nat.mul(mid, e), e_rearr1)), h1)
  h_div_e = Arith.nat_div_le_of_mul_le(num, mid, ep, h1_m)
  e_mid = Equal.trans(Nat,
    mid,
    Nat.mul(d_mom, Nat.mul(b_exp, w_p)),
    Nat.mul(pool, w_p),
    cong(Nat, Nat, Nat.mul(w_p, b_exp), Nat.mul(b_exp, w_p), x => Nat.mul(d_mom, x), Arith.mul_comm(w_p, b_exp)),
    Equal.sym(Nat, Nat.mul(pool, w_p), Nat.mul(d_mom, Nat.mul(b_exp, w_p)), Arith.mul_assoc(d_mom, b_exp, w_p)))
  h_mid_le = Equal.trans(Bool,
    Nat.is_le(mid, Nat.mul(pool, wt)),
    Nat.is_le(Nat.mul(pool, w_p), Nat.mul(pool, wt)),
    True{},
    cong(Nat, Bool, mid, Nat.mul(pool, w_p), x => Nat.is_le(x, Nat.mul(pool, wt)), e_mid),
    Arith.nat_mul_le_compat_l(pool, w_p, wt, hww))
  Arith.nat_div_le_of_mul_le(Nat.div(num, e), pool, wp, Arith.nat_le_trans(Nat.div(num, e), mid, Nat.mul(pool, wt), h_div_e, h_mid_le))

# =============================================================================
# Section 5 Proofs: Sentinel Strict `> 90%` Uptime & Re-Registration (Laws 18-19)
# =============================================================================

# Law 18: sentinel_uptime_eligible_iff
law pick_bool_and_false:
  for a: Bool
  for b: Bool
  {M.pick_bool(a, b, False{}) == Bool.and(a, b) : Bool}

def pick_bool_and_false(a, b):
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

law nat_mul_lt_iff_r_go:
  for lt: Bool
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  for hlt: {Nat.is_lt(a, b) == lt : Bool}
  {Nat.is_lt(Nat.mul(a, 1n+dp), Nat.mul(b, 1n+dp)) == lt : Bool}

def nat_mul_lt_iff_r_go(lt, a, b, dp, hlt):
  match lt hlt:
    case True{} ht:
      +d = {1n+dp : Nat}
      h_sa_le_b = Equal.trans(Bool,
        Nat.is_le(1n+a, b), Nat.is_lt(a, b), True{},
        Equal.sym(Bool, Nat.is_lt(a, b), Nat.is_le(1n+a, b), Arith.nat_lt_to_succ_le(a, b)),
        ht)
      h_mul_le = Arith.nat_mul_le_compat_r(1n+a, b, d, h_sa_le_b)
      h_lt_step = Arith.nat_lt_add_r(Nat.mul(a, d), dp)
      Arith.nat_lt_trans_le(Nat.mul(a, d), Nat.mul(1n+a, d), Nat.mul(b, d), h_lt_step, h_mul_le)
    case False{} hf:
      +d = {1n+dp : Nat}
      h_b_le_a = Arith.nat_lt_false_implies_le(a, b, hf)
      h_mul_le = Arith.nat_mul_le_compat_r(b, a, d, h_b_le_a)
      Arith.nat_lt_false_of_le(Nat.mul(a, d), Nat.mul(b, d), h_mul_le)

law nat_mul_lt_iff_r:
  for +a: Nat
  for +b: Nat
  for +dp: Nat
  {Nat.is_lt(Nat.mul(a, 1n+dp), Nat.mul(b, 1n+dp)) == Nat.is_lt(a, b) : Bool}

def nat_mul_lt_iff_r(a, b, dp):
  nat_mul_lt_iff_r_go(Nat.is_lt(a, b), a, b, dp, {==})

def Laws.sentinel_uptime_eligible_iff(day_secs, start_t, end_t):
  +delta = Nat.sub(end_t, start_t)
  e_lhs = Equal.trans(Nat,
    Nat.mul(day_secs, 90n),
    Nat.mul(Nat.mul(day_secs, 9n), 10n),
    Nat.mul(Nat.mul(9n, day_secs), 10n),
    Equal.sym(Nat, Nat.mul(Nat.mul(day_secs, 9n), 10n), Nat.mul(day_secs, 90n), Arith.mul_assoc(day_secs, 9n, 10n)),
    cong(Nat, Nat, Nat.mul(day_secs, 9n), Nat.mul(9n, day_secs), x => Nat.mul(x, 10n), Arith.mul_comm(day_secs, 9n)))
  e_rhs = Equal.trans(Nat,
    Nat.mul(delta, 100n),
    Nat.mul(Nat.mul(delta, 10n), 10n),
    Nat.mul(Nat.mul(10n, delta), 10n),
    Equal.sym(Nat, Nat.mul(Nat.mul(delta, 10n), 10n), Nat.mul(delta, 100n), Arith.mul_assoc(delta, 10n, 10n)),
    cong(Nat, Nat, Nat.mul(delta, 10n), Nat.mul(10n, delta), x => Nat.mul(x, 10n), Arith.mul_comm(delta, 10n)))
  e_cmp = Equal.trans(Bool,
    Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n)),
    Nat.is_lt(Nat.mul(Nat.mul(9n, day_secs), 10n), Nat.mul(Nat.mul(10n, delta), 10n)),
    Nat.is_lt(Nat.mul(9n, day_secs), Nat.mul(10n, delta)),
    Equal.trans(Bool,
      Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n)),
      Nat.is_lt(Nat.mul(Nat.mul(9n, day_secs), 10n), Nat.mul(delta, 100n)),
      Nat.is_lt(Nat.mul(Nat.mul(9n, day_secs), 10n), Nat.mul(Nat.mul(10n, delta), 10n)),
      cong(Nat, Bool, Nat.mul(day_secs, 90n), Nat.mul(Nat.mul(9n, day_secs), 10n), x => Nat.is_lt(x, Nat.mul(delta, 100n)), e_lhs),
      cong(Nat, Bool, Nat.mul(delta, 100n), Nat.mul(Nat.mul(10n, delta), 10n), y => Nat.is_lt(Nat.mul(Nat.mul(9n, day_secs), 10n), y), e_rhs)),
    nat_mul_lt_iff_r(Nat.mul(9n, day_secs), Nat.mul(10n, delta), 9n))
  Equal.trans(Bool,
    M.pick_bool(Nat.is_lt(start_t, end_t), Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n)), False{}),
    Bool.and(Nat.is_lt(start_t, end_t), Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n))),
    Bool.and(Nat.is_lt(start_t, end_t), Nat.is_lt(Nat.mul(9n, day_secs), Nat.mul(10n, delta))),
    pick_bool_and_false(Nat.is_lt(start_t, end_t), Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n))),
    cong(Bool, Bool, Nat.is_lt(Nat.mul(day_secs, 90n), Nat.mul(delta, 100n)),
      Nat.is_lt(Nat.mul(9n, day_secs), Nat.mul(10n, delta)),
      x => Bool.and(Nat.is_lt(start_t, end_t), x), e_cmp))

# Law 19: sentinel_revoked_address_cannot_reregister
def Laws.sentinel_revoked_address_cannot_reregister(znn_amt, req_znn):
  {==}

# =============================================================================
# Section 6 Proofs: Stake Duration Weighting & Pruning (Laws 20-22)
# =============================================================================

# Law 20: stake_weight_monotone_in_months_and_amount
def Laws.stake_weight_monotone_in_months_and_amount(a1, a2, m1, m2):
  ({==},
   ha => hm =>
     h_m = Arith.nat_add_le_compat_l(9n, m1, m2, hm)
     h_mul1 = Arith.nat_mul_le_compat_r(Nat.add(9n, m1), Nat.add(9n, m2), a1, h_m)
     h_mul2 = Arith.nat_mul_le_compat_l(Nat.add(9n, m2), a1, a2, ha)
     nat_div_monotone(
       Nat.mul(Nat.add(9n, m1), a1),
       Nat.mul(Nat.add(9n, m2), a2),
       9n,
       Arith.nat_le_trans(Nat.mul(Nat.add(9n, m1), a1), Nat.mul(Nat.add(9n, m2), a1), Nat.mul(Nat.add(9n, m2), a2), h_mul1, h_mul2)))

# Law 21: stake_revoked_before_epoch_earns_zero
def Laws.stake_revoked_before_epoch_earns_zero(w, st, rp, s_ep, e_ep, hle):
  +hi = M.nat_min(e_ep, 1n+rp)
  +lo = M.nat_max(s_ep, st)
  h_hi_le_rev = nat_min_le_r(e_ep, 1n+rp)
  h_hi_le_s = Arith.nat_le_trans(hi, 1n+rp, s_ep, h_hi_le_rev, hle)
  h_hi_le_lo = Arith.nat_le_trans(hi, s_ep, lo, h_hi_le_s, nat_max_ge_l(s_ep, st))
  e_sub0 = nat_sub_zero_of_le(hi, lo, h_hi_le_lo)
  cong(Nat, Nat, Nat.sub(hi, lo), 0n, x => Nat.mul(x, w), e_sub0)

# Law 22: stake_prune_post_dp_vs_pre_dp_when_zero_sum
def Laws.stake_prune_post_dp_vs_pre_dp_when_zero_sum(rp, e_ep, hlt):
  (Arith.bool_and_intro(Nat.is_lt(1n+rp, e_ep), True{}, hlt, {==}),
   (bool_and_false_r(Nat.is_lt(1n+rp, e_ep), False{}, {==}),
    {==}))

# =============================================================================
# Section 7 Proofs: Unified Pro-Rata & Floored-Average Conservation (Law 23)
# =============================================================================

law sum_nats_eq_arith_sum:
  for xs: List<&2, Nat>
  {M.sum_nats(xs) == Arith.nat_list_sum(xs) : Nat}

def sum_nats_eq_arith_sum(xs):
  match xs:
    case Nil{}:
      {==}
    case h <> t:
      cong(Nat, Nat, M.sum_nats(t), Arith.nat_list_sum(t), x => Nat.add(h, x), sum_nats_eq_arith_sum(t))

def ones_list(n: Nat) -> List<&2, Nat>:
  match n:
    case 0n:
      Nil{}
    case 1n+np:
      1n <> ones_list(np)

law arith_sum_ones:
  for n: Nat
  {Arith.nat_list_sum(ones_list(n)) == n : Nat}

def arith_sum_ones(n):
  match n:
    case 0n:
      {==}
    case 1n+np:
      cong(Nat, Nat, Arith.nat_list_sum(ones_list(np)), np, x => 1n+x, arith_sum_ones(np))

law arith_sum_pro_rata_ones:
  for n: Nat
  for +pool: Nat
  for +dp: Nat
  {Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(n), pool, 1n+dp)) == Nat.mul(n, Nat.div(pool, 1n+dp)) : Nat}

def arith_sum_pro_rata_ones(n, pool, dp):
  match n:
    case 0n:
      {==}
    case 1n+np:
      +d = {1n+dp : Nat}
      e_p1 = cong(Nat, Nat, Nat.mul(pool, 1n), pool, x => Nat.div(x, d), Arith.mul_one_r(pool))
      Equal.trans(Nat,
        Nat.add(Nat.div(Nat.mul(pool, 1n), d), Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(np), pool, d))),
        Nat.add(Nat.div(pool, d), Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(np), pool, d))),
        Nat.add(Nat.div(pool, d), Nat.mul(np, Nat.div(pool, d))),
        cong(Nat, Nat, Nat.div(Nat.mul(pool, 1n), d), Nat.div(pool, d),
          x => Nat.add(x, Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(np), pool, d))), e_p1),
        cong(Nat, Nat, Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(np), pool, d)),
          Nat.mul(np, Nat.div(pool, d)),
          x => Nat.add(Nat.div(pool, d), x),
          arith_sum_pro_rata_ones(np, pool, dp)))

law equal_share_pos_conserves_pool:
  for +pool: Nat
  for +cp: Nat
  {Nat.is_le(Nat.mul(Nat.div(pool, 1n+cp), 1n+cp), pool) == True{} : Bool}

def equal_share_pos_conserves_pool(pool, cp):
  +c = {1n+cp : Nat}
  h_sum_le = Equal.trans(Bool,
    Nat.is_le(Arith.nat_list_sum(ones_list(c)), c),
    Nat.is_le(c, c),
    True{},
    cong(Nat, Bool, Arith.nat_list_sum(ones_list(c)), c, x => Nat.is_le(x, c), arith_sum_ones(c)),
    Arith.nat_le_refl(c))
  h_pro = Arith.share_distribution_conserves_pool(pool, ones_list(c), c, h_sum_le)
  e_eq = Equal.trans(Nat,
    Nat.mul(Nat.div(pool, c), c),
    Nat.mul(c, Nat.div(pool, c)),
    Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(c), pool, c)),
    Arith.mul_comm(Nat.div(pool, c), c),
    Equal.sym(Nat, Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(c), pool, c)),
      Nat.mul(c, Nat.div(pool, c)), arith_sum_pro_rata_ones(c, pool, cp)))
  Equal.trans(Bool,
    Nat.is_le(Nat.mul(Nat.div(pool, c), c), pool),
    Nat.is_le(Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(c), pool, c)), pool),
    True{},
    cong(Nat, Bool, Nat.mul(Nat.div(pool, c), c), Arith.nat_list_sum(Arith.pro_rata_shares_pos(ones_list(c), pool, c)),
      x => Nat.is_le(x, pool), e_eq),
    h_pro)

law sentinel_dist_conserves_znn:
  for +br: Nat
  for +dr: Nat
  for +c: Nat
  {Nat.is_le(Nat.mul(M.sshare_znn(M.sentinel_distribute(br, dr, c)), c), br) == True{} : Bool}

def sentinel_dist_conserves_znn(br, dr, c):
  match c:
    case 0n:
      Arith.nat_le_zero(br)
    case 1n+cp:
      equal_share_pos_conserves_pool(br, cp)

law sentinel_dist_conserves_qsr:
  for +br: Nat
  for +dr: Nat
  for +c: Nat
  {Nat.is_le(Nat.mul(M.sshare_qsr(M.sentinel_distribute(br, dr, c)), c), dr) == True{} : Bool}

def sentinel_dist_conserves_qsr(br, dr, c):
  match c:
    case 0n:
      Arith.nat_le_zero(dr)
    case 1n+cp:
      equal_share_pos_conserves_pool(dr, cp)

law stake_payouts_eq_pro_rata:
  for ws: List<&2, Nat>
  for +q_tot: Nat
  for +sp: Nat
  {M.stake_payouts_go(ws, q_tot, 1n+sp) == Arith.pro_rata_shares_pos(ws, q_tot, 1n+sp) : List<&2, Nat>}

def stake_payouts_eq_pro_rata(ws, q_tot, sp):
  match ws:
    case Nil{}:
      {==}
    case w <> rest:
      cong(List<&2, Nat>, List<&2, Nat>,
        M.stake_payouts_go(rest, q_tot, 1n+sp), Arith.pro_rata_shares_pos(rest, q_tot, 1n+sp),
        rs => Nat.div(Nat.mul(q_tot, w), 1n+sp) <> rs,
        stake_payouts_eq_pro_rata(rest, q_tot, sp))

law stake_dist_conserves:
  for +dr: Nat
  for +ws: List<&2, Nat>
  for +sum_w: Nat
  for hws: {Nat.is_le(M.sum_nats(ws), sum_w) == True{} : Bool}
  {Nat.is_le(M.sum_nats(M.stake_distribute(dr, ws, sum_w)), dr) == True{} : Bool}

def stake_dist_conserves(dr, ws, sum_w, hws):
  match sum_w hws:
    case 0n _:
      Arith.nat_le_zero(dr)
    case 1n+sp hws1:
      h_ws_arith = Equal.trans(Bool,
        Nat.is_le(Arith.nat_list_sum(ws), 1n+sp),
        Nat.is_le(M.sum_nats(ws), 1n+sp),
        True{},
        cong(Nat, Bool, Arith.nat_list_sum(ws), M.sum_nats(ws), x => Nat.is_le(x, 1n+sp),
          Equal.sym(Nat, M.sum_nats(ws), Arith.nat_list_sum(ws), sum_nats_eq_arith_sum(ws))),
        hws1)
      h_pro = Arith.share_distribution_conserves_pool(dr, ws, 1n+sp, h_ws_arith)
      e_sum = Equal.trans(Nat,
        M.sum_nats(M.stake_payouts_go(ws, dr, 1n+sp)),
        Arith.nat_list_sum(M.stake_payouts_go(ws, dr, 1n+sp)),
        Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, dr, 1n+sp)),
        sum_nats_eq_arith_sum(M.stake_payouts_go(ws, dr, 1n+sp)),
        cong(List<&2, Nat>, Nat, M.stake_payouts_go(ws, dr, 1n+sp), Arith.pro_rata_shares_pos(ws, dr, 1n+sp),
          xs => Arith.nat_list_sum(xs), stake_payouts_eq_pro_rata(ws, dr, sp)))
      Equal.trans(Bool,
        Nat.is_le(M.sum_nats(M.stake_payouts_go(ws, dr, 1n+sp)), dr),
        Nat.is_le(Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, dr, 1n+sp)), dr),
        True{},
        cong(Nat, Bool, M.sum_nats(M.stake_payouts_go(ws, dr, 1n+sp)), Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, dr, 1n+sp)),
          x => Nat.is_le(x, dr), e_sum),
        h_pro)

law backer_payouts_eq_pro_rata:
  for ws: List<&2, Nat>
  for +tg: Nat
  for +tw: Nat
  {M.backer_payouts_go(ws, tg, 1n+tw) == Arith.pro_rata_shares_pos(ws, tg, 1n+tw) : List<&2, Nat>}

def backer_payouts_eq_pro_rata(ws, tg, tw):
  match ws:
    case Nil{}:
      {==}
    case w <> rest:
      cong(List<&2, Nat>, List<&2, Nat>,
        M.backer_payouts_go(rest, tg, 1n+tw), Arith.pro_rata_shares_pos(rest, tg, 1n+tw),
        rs => Nat.div(Nat.mul(tg, w), 1n+tw) <> rs,
        backer_payouts_eq_pro_rata(rest, tg, tw))

law pillar_split_conserves:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  for +sum_w: Nat
  for +ws: List<&2, Nat>
  for hgb: {Nat.is_le(gb, 100n) == True{} : Bool}
  for hgd: {Nat.is_le(gd, 100n) == True{} : Bool}
  for hws: {Nat.is_le(M.sum_nats(ws), sum_w) == True{} : Bool}
  {Nat.is_le(
     Nat.add(M.psplit_owner(M.pillar_split(br, dr, gb, gd, sum_w, ws)),
       M.sum_nats(M.psplit_backers(M.pillar_split(br, dr, gb, gd, sum_w, ws)))),
     Nat.add(br, dr)) == True{} : Bool}

def pillar_split_conserves(br, dr, gb, gd, sum_w, ws, hgb, hgd, hws):
  match sum_w hws:
    case 0n _:
      +tot = Nat.add(br, dr)
      +tg = M.pillar_to_give(br, dr, gb, gd)
      +ob = Nat.sub(tot, tg)
      e_own = pillar_owner_plus_tg_eq(br, dr, gb, gd, hgb, hgd)
      Equal.trans(Bool,
        Nat.is_le(Nat.add(Nat.add(ob, tg), 0n), tot),
        Nat.is_le(tot, tot),
        True{},
        cong(Nat, Bool, Nat.add(Nat.add(ob, tg), 0n), tot, x => Nat.is_le(x, tot),
          Equal.trans(Nat, Nat.add(Nat.add(ob, tg), 0n), Nat.add(ob, tg), tot, Arith.add_zero_r(Nat.add(ob, tg)), e_own)),
        Arith.nat_le_refl(tot))
    case 1n+tw hws1:
      +tot = Nat.add(br, dr)
      +tg = M.pillar_to_give(br, dr, gb, gd)
      +ob = Nat.sub(tot, tg)
      +d = {1n+tw : Nat}
      h_ws_arith = Equal.trans(Bool,
        Nat.is_le(Arith.nat_list_sum(ws), d),
        Nat.is_le(M.sum_nats(ws), d),
        True{},
        cong(Nat, Bool, Arith.nat_list_sum(ws), M.sum_nats(ws), x => Nat.is_le(x, d),
          Equal.sym(Nat, M.sum_nats(ws), Arith.nat_list_sum(ws), sum_nats_eq_arith_sum(ws))),
        hws1)
      h_pro = Arith.share_distribution_conserves_pool(tg, ws, d, h_ws_arith)
      e_sum = Equal.trans(Nat,
        M.sum_nats(M.backer_payouts_go(ws, tg, d)),
        Arith.nat_list_sum(M.backer_payouts_go(ws, tg, d)),
        Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, tg, d)),
        sum_nats_eq_arith_sum(M.backer_payouts_go(ws, tg, d)),
        cong(List<&2, Nat>, Nat, M.backer_payouts_go(ws, tg, d), Arith.pro_rata_shares_pos(ws, tg, d),
          xs => Arith.nat_list_sum(xs), backer_payouts_eq_pro_rata(ws, tg, tw)))
      h_backers_le_tg = Equal.trans(Bool,
        Nat.is_le(M.sum_nats(M.backer_payouts_go(ws, tg, d)), tg),
        Nat.is_le(Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, tg, d)), tg),
        True{},
        cong(Nat, Bool, M.sum_nats(M.backer_payouts_go(ws, tg, d)), Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, tg, d)),
          x => Nat.is_le(x, tg), e_sum),
        h_pro)
      h_add = Arith.nat_add_le_compat_l(ob, M.sum_nats(M.backer_payouts_go(ws, tg, d)), tg, h_backers_le_tg)
      e_tot = pillar_owner_plus_tg_eq(br, dr, gb, gd, hgb, hgd)
      %e_tot : {Nat.is_le(Nat.add(ob, M.sum_nats(M.backer_payouts_go(ws, tg, d))), _) == True{} : Bool}
      h_add

def row_sums(rows: List<&2, List<&2, Nat>>) -> List<&2, Nat>:
  match rows:
    case Nil{}:
      Nil{}
    case ws <> rest:
      M.sum_nats(ws) <> row_sums(rest)

law sum_all_rows_eq_arith:
  for rows: List<&2, List<&2, Nat>>
  {M.sum_all_rows(rows) == Arith.nat_list_sum(row_sums(rows)) : Nat}

def sum_all_rows_eq_arith(rows):
  match rows:
    case Nil{}:
      {==}
    case ws <> rest:
      cong(Nat, Nat, M.sum_all_rows(rest), Arith.nat_list_sum(row_sums(rest)),
        x => Nat.add(M.sum_nats(ws), x), sum_all_rows_eq_arith(rest))

law sum_backer_avgs_eq_arith:
  for rows: List<&2, List<&2, Nat>>
  for +ntp: Nat
  {M.sum_backer_avgs(rows, 1n+ntp) == Arith.nat_list_sum(Arith.map_div(row_sums(rows), 1n+ntp)) : Nat}

def sum_backer_avgs_eq_arith(rows, ntp):
  match rows:
    case Nil{}:
      {==}
    case ws <> rest:
      cong(Nat, Nat, M.sum_backer_avgs(rest, 1n+ntp), Arith.nat_list_sum(Arith.map_div(row_sums(rest), 1n+ntp)),
        x => Nat.add(Nat.div(M.sum_nats(ws), 1n+ntp), x), sum_backer_avgs_eq_arith(rest, ntp))

law backer_avgs_conserve_total:
  for +rows: List<&2, List<&2, Nat>>
  for +ntp: Nat
  {Nat.is_le(M.sum_backer_avgs(rows, 1n+ntp), Nat.div(M.sum_all_rows(rows), 1n+ntp)) == True{} : Bool}

def backer_avgs_conserve_total(rows, ntp):
  +d = {1n+ntp : Nat}
  +rs = row_sums(rows)
  h_gen = Arith.floor_div_list_sum_le(rs, ntp)
  Equal.trans(Bool,
    Nat.is_le(M.sum_backer_avgs(rows, d), Nat.div(M.sum_all_rows(rows), d)),
    Nat.is_le(Arith.nat_list_sum(Arith.map_div(rs, d)), Nat.div(Arith.nat_list_sum(rs), d)),
    True{},
    Equal.trans(Bool,
      Nat.is_le(M.sum_backer_avgs(rows, d), Nat.div(M.sum_all_rows(rows), d)),
      Nat.is_le(Arith.nat_list_sum(Arith.map_div(rs, d)), Nat.div(M.sum_all_rows(rows), d)),
      Nat.is_le(Arith.nat_list_sum(Arith.map_div(rs, d)), Nat.div(Arith.nat_list_sum(rs), d)),
      cong(Nat, Bool, M.sum_backer_avgs(rows, d), Arith.nat_list_sum(Arith.map_div(rs, d)),
        x => Nat.is_le(x, Nat.div(M.sum_all_rows(rows), d)), sum_backer_avgs_eq_arith(rows, ntp)),
      cong(Nat, Bool, M.sum_all_rows(rows), Arith.nat_list_sum(rs),
        x => Nat.is_le(Arith.nat_list_sum(Arith.map_div(rs, d)), Nat.div(x, d)), sum_all_rows_eq_arith(rows))),
    h_gen)

def Laws.pro_rata_distribution_conserves_pools(br, dr, gb, gd, c, ws, sum_w, rows, ntp):
  (sentinel_dist_conserves_znn(br, dr, c),
   (sentinel_dist_conserves_qsr(br, dr, c),
    ({==},
     ({==},
      (hws => stake_dist_conserves(dr, ws, sum_w, hws),
       ({==},
        (hgb => hgd => hws => pillar_split_conserves(br, dr, gb, gd, sum_w, ws, hgb, hgd, hws),
         backer_avgs_conserve_total(rows, ntp))))))))

# =============================================================================
# Section 8 Proofs: MaxRewardEpochsPerCall = 50 Cap & Update Delays (Laws 24-26)
# =============================================================================

# Law 24: update_height_gap_enforced
def Laws.update_height_gap_enforced(lh, fh, gap):
  (hlt => Arith.nat_le_false_of_lt(fh, Nat.add(lh, gap), hlt),
   hle => hle)

# Law 25: update_epoch_settle_delay_enforced
def Laws.update_epoch_settle_delay_enforced(fts, ets, delay):
  (hlt => Arith.nat_le_false_of_lt(fts, Nat.add(ets, delay), hlt),
   hle => hle)

# Law 26: update_epoch_cap_and_monotonicity
def Laws.update_epoch_cap_and_monotonicity(lp1, is_dp, pre_lim, due):
  +lim = M.max_epochs_per_call(is_dp, pre_lim)
  (nat_min_le_r(due, 50n),
   (nat_min_le_l(due, 50n),
    (hge => nat_min_eq_r_of_ge(due, 50n, hge),
     (Arith.nat_le_add_r(lp1, M.epochs_settled_in_call(is_dp, pre_lim, due)),
      (Arith.nat_add_le_compat_l(lp1, M.epochs_settled_in_call(is_dp, pre_lim, due), due,
         nat_min_le_l(due, lim)),
       (%sym_t(Nat.is_le(0n, lim), Arith.nat_le_zero(lim)) : {Nat.add(lp1, M.nat_min_step(_, 0n, lim)) == lp1 : Nat}
        Arith.add_zero_r(lp1)))))))

# =============================================================================
# Section 9 Proofs: Isolated CollectReward, Conservation & PR #359 Guard (Laws 27-29)
# =============================================================================

law dep_get_znn_remove_step:
  for hit: Bool
  for +k: Nat
  for z: Nat
  for q: Nat
  for +rest: List<&2, M.DepRec>
  for +a: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for ih: {M.dep_get_znn(M.dep_remove(rest, a), a) == 0n : Nat}
  {M.dep_get_znn(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a)), a) == 0n : Nat}

def dep_get_znn_remove_step(hit, k, z, q, rest, a, hhit, ih):
  match hit hhit:
    case True{} _:
      ih
    case False{} hf:
      %sym_f(Nat.is_eq(k, a), hf) : {M.pick_nat(_, z, M.dep_get_znn(M.dep_remove(rest, a), a)) == 0n : Nat}
      ih

law dep_get_znn_remove_eq:
  for ds: List<&2, M.DepRec>
  for +a: Nat
  {M.dep_get_znn(M.dep_remove(ds, a), a) == 0n : Nat}

def dep_get_znn_remove_eq(ds, a):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      dep_get_znn_remove_step(Nat.is_eq(k, a), k, z, q, rest, a, {==}, dep_get_znn_remove_eq(rest, a))

law dep_get_qsr_remove_step:
  for hit: Bool
  for +k: Nat
  for z: Nat
  for q: Nat
  for +rest: List<&2, M.DepRec>
  for +a: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for ih: {M.dep_get_qsr(M.dep_remove(rest, a), a) == 0n : Nat}
  {M.dep_get_qsr(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a)), a) == 0n : Nat}

def dep_get_qsr_remove_step(hit, k, z, q, rest, a, hhit, ih):
  match hit hhit:
    case True{} _:
      ih
    case False{} hf:
      %sym_f(Nat.is_eq(k, a), hf) : {M.pick_nat(_, q, M.dep_get_qsr(M.dep_remove(rest, a), a)) == 0n : Nat}
      ih

law dep_get_qsr_remove_eq:
  for ds: List<&2, M.DepRec>
  for +a: Nat
  {M.dep_get_qsr(M.dep_remove(ds, a), a) == 0n : Nat}

def dep_get_qsr_remove_eq(ds, a):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      dep_get_qsr_remove_step(Nat.is_eq(k, a), k, z, q, rest, a, {==}, dep_get_qsr_remove_eq(rest, a))

law dep_get_znn_remove_ne_step:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for q: Nat
  for +rest: List<&2, M.DepRec>
  for +a1: Nat
  for +a2: Nat
  for hhit: {Nat.is_eq(k, a1) == hit : Bool}
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  for ih: {M.dep_get_znn(M.dep_remove(rest, a1), a2) == M.dep_get_znn(rest, a2) : Nat}
  {M.dep_get_znn(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a1)), a2) ==
   M.pick_nat(Nat.is_eq(k, a2), z, M.dep_get_znn(rest, a2)) : Nat}

def dep_get_znn_remove_ne_step(hit, k, z, q, rest, a1, a2, hhit, hne, ih):
  match hit hhit:
    case True{} ht:
      eq_ka1 = Arith.nat_eq_to_equal(k, a1, ht)
      hne_k = Equal.trans(Bool, Nat.is_eq(k, a2), Nat.is_eq(a1, a2), False{},
        cong(Nat, Bool, k, a1, x => Nat.is_eq(x, a2), eq_ka1), hne)
      %sym_f(Nat.is_eq(k, a2), hne_k) : {M.dep_get_znn(M.dep_remove(rest, a1), a2) == M.pick_nat(_, z, M.dep_get_znn(rest, a2)) : Nat}
      ih
    case False{} _:
      cong(Nat, Nat, M.dep_get_znn(M.dep_remove(rest, a1), a2), M.dep_get_znn(rest, a2), x => M.pick_nat(Nat.is_eq(k, a2), z, x), ih)

law dep_get_znn_remove_ne:
  for ds: List<&2, M.DepRec>
  for +a1: Nat
  for +a2: Nat
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  {M.dep_get_znn(M.dep_remove(ds, a1), a2) == M.dep_get_znn(ds, a2) : Nat}

def dep_get_znn_remove_ne(ds, a1, a2, hne):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      dup_k(Bool, Nat.is_eq(a1, a2), False{},
        {M.dep_get_znn(M.dep_remove_keep(Nat.is_eq(k, a1), M.DRec{k, z, q}, M.dep_remove(rest, a1)), a2) ==
         M.pick_nat(Nat.is_eq(k, a2), z, M.dep_get_znn(rest, a2)) : Nat}, hne)(h1 => h2 =>
          dep_get_znn_remove_ne_step(Nat.is_eq(k, a1), k, z, q, rest, a1, a2, {==}, h1, dep_get_znn_remove_ne(rest, a1, a2, h2)))

law dep_get_qsr_remove_ne_step:
  for hit: Bool
  for +k: Nat
  for z: Nat
  for +q: Nat
  for +rest: List<&2, M.DepRec>
  for +a1: Nat
  for +a2: Nat
  for hhit: {Nat.is_eq(k, a1) == hit : Bool}
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  for ih: {M.dep_get_qsr(M.dep_remove(rest, a1), a2) == M.dep_get_qsr(rest, a2) : Nat}
  {M.dep_get_qsr(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a1)), a2) ==
   M.pick_nat(Nat.is_eq(k, a2), q, M.dep_get_qsr(rest, a2)) : Nat}

def dep_get_qsr_remove_ne_step(hit, k, z, q, rest, a1, a2, hhit, hne, ih):
  match hit hhit:
    case True{} ht:
      eq_ka1 = Arith.nat_eq_to_equal(k, a1, ht)
      hne_k = Equal.trans(Bool, Nat.is_eq(k, a2), Nat.is_eq(a1, a2), False{},
        cong(Nat, Bool, k, a1, x => Nat.is_eq(x, a2), eq_ka1), hne)
      %sym_f(Nat.is_eq(k, a2), hne_k) : {M.dep_get_qsr(M.dep_remove(rest, a1), a2) == M.pick_nat(_, q, M.dep_get_qsr(rest, a2)) : Nat}
      ih
    case False{} _:
      cong(Nat, Nat, M.dep_get_qsr(M.dep_remove(rest, a1), a2), M.dep_get_qsr(rest, a2), x => M.pick_nat(Nat.is_eq(k, a2), q, x), ih)

law dep_get_qsr_remove_ne:
  for ds: List<&2, M.DepRec>
  for +a1: Nat
  for +a2: Nat
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  {M.dep_get_qsr(M.dep_remove(ds, a1), a2) == M.dep_get_qsr(ds, a2) : Nat}

def dep_get_qsr_remove_ne(ds, a1, a2, hne):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      dup_k(Bool, Nat.is_eq(a1, a2), False{},
        {M.dep_get_qsr(M.dep_remove_keep(Nat.is_eq(k, a1), M.DRec{k, z, q}, M.dep_remove(rest, a1)), a2) ==
         M.pick_nat(Nat.is_eq(k, a2), q, M.dep_get_qsr(rest, a2)) : Nat}, hne)(h1 => h2 =>
          dep_get_qsr_remove_ne_step(Nat.is_eq(k, a1), k, z, q, rest, a1, a2, {==}, h1, dep_get_qsr_remove_ne(rest, a1, a2, h2)))

law get_set_ledger_eq:
  for sys: M.RewardsSys
  for cid: M.ContractId
  for led: M.ContractLedger
  {M.get_ledger(M.set_ledger(sys, cid, led), cid) == led : M.ContractLedger}

def get_set_ledger_eq(sys, cid, led):
  match sys cid:
    case M.RSys{_, _, _} M.CPillar{}:
      {==}
    case M.RSys{_, _, _} M.CSentinel{}:
      {==}
    case M.RSys{_, _, _} M.CStake{}:
      {==}

law get_set_ledger_ne:
  for sys: M.RewardsSys
  for c1: M.ContractId
  for c2: M.ContractId
  for led: M.ContractLedger
  for hne: {M.cid_eq(c1, c2) == False{} : Bool}
  {M.get_ledger(M.set_ledger(sys, c1, led), c2) == M.get_ledger(sys, c2) : M.ContractLedger}

def get_set_ledger_ne(sys, c1, c2, led, hne):
  match sys c1 c2 hne:
    case M.RSys{_, _, _} M.CPillar{} M.CPillar{} e:
      Arith.absurd({led == M.get_ledger(sys, M.CPillar{}) : M.ContractLedger}, Arith.bool_true_ne_false(e))
    case M.RSys{_, _, _} M.CPillar{} M.CSentinel{} _:
      {==}
    case M.RSys{_, _, _} M.CPillar{} M.CStake{} _:
      {==}
    case M.RSys{_, _, _} M.CSentinel{} M.CPillar{} _:
      {==}
    case M.RSys{_, _, _} M.CSentinel{} M.CSentinel{} e:
      Arith.absurd({led == M.get_ledger(sys, M.CSentinel{}) : M.ContractLedger}, Arith.bool_true_ne_false(e))
    case M.RSys{_, _, _} M.CSentinel{} M.CStake{} _:
      {==}
    case M.RSys{_, _, _} M.CStake{} M.CPillar{} _:
      {==}
    case M.RSys{_, _, _} M.CStake{} M.CSentinel{} _:
      {==}
    case M.RSys{_, _, _} M.CStake{} M.CStake{} e:
      Arith.absurd({led == M.get_ledger(sys, M.CStake{}) : M.ContractLedger}, Arith.bool_true_ne_false(e))

law ledger_eta:
  for l: M.ContractLedger
  {l == M.CLed{M.led_deps(l), M.led_hist(l)} : M.ContractLedger}

def ledger_eta(l):
  match l:
    case M.CLed{_, _}:
      {==}

# Law 27: collect_reward_claim_once_and_empty_refused
law collect_twice_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for h_led: {M.get_ledger(sys, cid) == M.CLed{ds, hs} : M.ContractLedger}
  for h_z: {M.dep_get_znn(ds, addr) == z : Nat}
  for h_q: {M.dep_get_qsr(ds, addr) == q : Nat}
  for h_any: {Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(q, 0n)) == has_any : Bool}
  {M.cres_ok(M.collect_reward(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid, addr)) == False{} : Bool}
  & {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid, addr)) == 0n : Nat}
  & {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid, addr)) == 0n : Nat}

def collect_twice_step(has_any, sys, cid, ds, hs, addr, z, q, h_led, h_z, h_q, h_any):
  match has_any h_any:
    case False{} hf:
      %Equal.sym(M.ContractLedger, M.get_ledger(sys, cid), M.CLed{ds, hs}, h_led) : {
        M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == 0n : Nat}
      %Equal.sym(Nat, M.dep_get_znn(ds, addr), z, h_z) : {
        M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds, addr), 0n)), sys, cid, ds, hs, addr, _, M.dep_get_qsr(ds, addr))) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds, addr), 0n)), sys, cid, ds, hs, addr, _, M.dep_get_qsr(ds, addr))) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds, addr), 0n)), sys, cid, ds, hs, addr, _, M.dep_get_qsr(ds, addr))) == 0n : Nat}
      %Equal.sym(Nat, M.dep_get_qsr(ds, addr), q, h_q) : {
        M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(_, 0n)), sys, cid, ds, hs, addr, z, _)) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(_, 0n)), sys, cid, ds, hs, addr, z, _)) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(_, 0n)), sys, cid, ds, hs, addr, z, _)) == 0n : Nat}
      %sym_f(Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(q, 0n)), hf) : {
        M.cres_ok(M.collect_step(_, sys, cid, ds, hs, addr, z, q)) == False{} : Bool}
        & {M.cres_znn(M.collect_step(_, sys, cid, ds, hs, addr, z, q)) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(_, sys, cid, ds, hs, addr, z, q)) == 0n : Nat}
      ({==}, ({==}, {==}))
    case True{} _:
      +ds1 = M.dep_remove(ds, addr)
      +led1 = {M.CLed{ds1, hs} : M.ContractLedger}
      +sys1 = M.set_ledger(sys, cid, led1)
      e_gl = get_set_ledger_eq(sys, cid, led1)
      e_z0 = dep_get_znn_remove_eq(ds, addr)
      e_q0 = dep_get_qsr_remove_eq(ds, addr)
      %Equal.sym(M.ContractLedger, M.get_ledger(sys1, cid), led1, e_gl) : {
        M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys1, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys1, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(Nat.is_gt(M.dep_get_znn(M.led_deps(_), addr), 0n), Nat.is_gt(M.dep_get_qsr(M.led_deps(_), addr), 0n)),
          sys1, cid, M.led_deps(_), M.led_hist(_), addr, M.dep_get_znn(M.led_deps(_), addr), M.dep_get_qsr(M.led_deps(_), addr))) == 0n : Nat}
      %Equal.sym(Nat, M.dep_get_znn(ds1, addr), 0n, e_z0) : {
        M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds1, addr), 0n)), sys1, cid, ds1, hs, addr, _, M.dep_get_qsr(ds1, addr))) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds1, addr), 0n)), sys1, cid, ds1, hs, addr, _, M.dep_get_qsr(ds1, addr))) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds1, addr), 0n)), sys1, cid, ds1, hs, addr, _, M.dep_get_qsr(ds1, addr))) == 0n : Nat}
      %Equal.sym(Nat, M.dep_get_qsr(ds1, addr), 0n, e_q0) : {
        M.cres_ok(M.collect_step(Bool.or(False{}, Nat.is_gt(_, 0n)), sys1, cid, ds1, hs, addr, 0n, _)) == False{} : Bool}
        & {M.cres_znn(M.collect_step(Bool.or(False{}, Nat.is_gt(_, 0n)), sys1, cid, ds1, hs, addr, 0n, _)) == 0n : Nat}
        & {M.cres_qsr(M.collect_step(Bool.or(False{}, Nat.is_gt(_, 0n)), sys1, cid, ds1, hs, addr, 0n, _)) == 0n : Nat}
      ({==}, ({==}, {==}))

def Laws.collect_reward_claim_once_and_empty_refused(sys, cid, addr):
  +led = M.get_ledger(sys, cid)
  +ds = M.led_deps(led)
  +hs = M.led_hist(led)
  +z = M.dep_get_znn(ds, addr)
  +q = M.dep_get_qsr(ds, addr)
  pair_k(
    {M.cres_ok(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == False{} : Bool},
    {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
    & {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat},
    {M.cres_ok(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == False{} : Bool}
    & {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
    & {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
    & ({M.dep_get_znn(ds, addr) == 0n : Nat} ->
       {M.dep_get_qsr(ds, addr) == 0n : Nat} ->
       {M.cres_ok(M.collect_reward(sys, cid, addr)) == False{} : Bool}
       & {M.cres_sys(M.collect_reward(sys, cid, addr)) == sys : M.RewardsSys}),
    collect_twice_step(Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(q, 0n)), sys, cid, ds, hs, addr, z, q, ledger_eta(led), {==}, {==}, {==}),
    c1 => c23 =>
      pair_k(
        {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat},
        {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat},
        {M.cres_ok(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == False{} : Bool}
        & {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
        & {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
        & ({M.dep_get_znn(ds, addr) == 0n : Nat} ->
           {M.dep_get_qsr(ds, addr) == 0n : Nat} ->
           {M.cres_ok(M.collect_reward(sys, cid, addr)) == False{} : Bool}
           & {M.cres_sys(M.collect_reward(sys, cid, addr)) == sys : M.RewardsSys}),
        c23,
        c2 => c3 =>
          (c1,
           (c2,
            (c3,
             hz => hq =>
               %Equal.sym(Nat, M.dep_get_znn(ds, addr), 0n, hz) : {
                 M.cres_ok(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds, addr), 0n)), sys, cid, ds, hs, addr, _, M.dep_get_qsr(ds, addr))) == False{} : Bool}
                 & {M.cres_sys(M.collect_step(Bool.or(Nat.is_gt(_, 0n), Nat.is_gt(M.dep_get_qsr(ds, addr), 0n)), sys, cid, ds, hs, addr, _, M.dep_get_qsr(ds, addr))) == sys : M.RewardsSys}
               %Equal.sym(Nat, M.dep_get_qsr(ds, addr), 0n, hq) : {
                 M.cres_ok(M.collect_step(Bool.or(False{}, Nat.is_gt(_, 0n)), sys, cid, ds, hs, addr, 0n, _)) == False{} : Bool}
                 & {M.cres_sys(M.collect_step(Bool.or(False{}, Nat.is_gt(_, 0n)), sys, cid, ds, hs, addr, 0n, _)) == sys : M.RewardsSys}
               ({==}, {==}))))))

# Law 28: reward_ledger_isolation_and_conservation
law collect_iso_c_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +c1: M.ContractId
  for +c2: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +a1: Nat
  for +z: Nat
  for +q: Nat
  for hne: {M.cid_eq(c1, c2) == False{} : Bool}
  {M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, c1, ds, hs, a1, z, q)), c2) == M.get_ledger(sys, c2) : M.ContractLedger}

def collect_iso_c_step(has_any, sys, c1, c2, ds, hs, a1, z, q, hne):
  match has_any:
    case False{}:
      {==}
    case True{}:
      get_set_ledger_ne(sys, c1, c2, M.CLed{M.collect_remove_if(M.collect_deletes_deposit(), ds, a1), hs}, hne)

law collect_iso_az_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +c1: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +a1: Nat
  for +a2: Nat
  for +z: Nat
  for +q: Nat
  for h_ds: {M.led_deps(M.get_ledger(sys, c1)) == ds : List<&2, M.DepRec>}
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  {M.dep_get_znn(M.led_deps(M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, c1, ds, hs, a1, z, q)), c1)), a2) ==
   M.dep_get_znn(M.led_deps(M.get_ledger(sys, c1)), a2) : Nat}

def collect_iso_az_step(has_any, sys, c1, ds, hs, a1, a2, z, q, h_ds, hne):
  match has_any:
    case False{}:
      {==}
    case True{}:
      +led1 = {M.CLed{M.dep_remove(ds, a1), hs} : M.ContractLedger}
      Equal.trans(Nat,
        M.dep_get_znn(M.led_deps(M.get_ledger(M.set_ledger(sys, c1, led1), c1)), a2),
        M.dep_get_znn(M.dep_remove(ds, a1), a2),
        M.dep_get_znn(M.led_deps(M.get_ledger(sys, c1)), a2),
        cong(M.ContractLedger, Nat, M.get_ledger(M.set_ledger(sys, c1, led1), c1), led1, l => M.dep_get_znn(M.led_deps(l), a2),
          get_set_ledger_eq(sys, c1, led1)),
        Equal.trans(Nat,
          M.dep_get_znn(M.dep_remove(ds, a1), a2),
          M.dep_get_znn(ds, a2),
          M.dep_get_znn(M.led_deps(M.get_ledger(sys, c1)), a2),
          dep_get_znn_remove_ne(ds, a1, a2, hne),
          cong(List<&2, M.DepRec>, Nat, ds, M.led_deps(M.get_ledger(sys, c1)), d => M.dep_get_znn(d, a2),
            Equal.sym(List<&2, M.DepRec>, M.led_deps(M.get_ledger(sys, c1)), ds, h_ds))))

law collect_iso_aq_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +c1: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +a1: Nat
  for +a2: Nat
  for +z: Nat
  for +q: Nat
  for h_ds: {M.led_deps(M.get_ledger(sys, c1)) == ds : List<&2, M.DepRec>}
  for hne: {Nat.is_eq(a1, a2) == False{} : Bool}
  {M.dep_get_qsr(M.led_deps(M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, c1, ds, hs, a1, z, q)), c1)), a2) ==
   M.dep_get_qsr(M.led_deps(M.get_ledger(sys, c1)), a2) : Nat}

def collect_iso_aq_step(has_any, sys, c1, ds, hs, a1, a2, z, q, h_ds, hne):
  match has_any:
    case False{}:
      {==}
    case True{}:
      +led1 = {M.CLed{M.dep_remove(ds, a1), hs} : M.ContractLedger}
      Equal.trans(Nat,
        M.dep_get_qsr(M.led_deps(M.get_ledger(M.set_ledger(sys, c1, led1), c1)), a2),
        M.dep_get_qsr(M.dep_remove(ds, a1), a2),
        M.dep_get_qsr(M.led_deps(M.get_ledger(sys, c1)), a2),
        cong(M.ContractLedger, Nat, M.get_ledger(M.set_ledger(sys, c1, led1), c1), led1, l => M.dep_get_qsr(M.led_deps(l), a2),
          get_set_ledger_eq(sys, c1, led1)),
        Equal.trans(Nat,
          M.dep_get_qsr(M.dep_remove(ds, a1), a2),
          M.dep_get_qsr(ds, a2),
          M.dep_get_qsr(M.led_deps(M.get_ledger(sys, c1)), a2),
          dep_get_qsr_remove_ne(ds, a1, a2, hne),
          cong(List<&2, M.DepRec>, Nat, ds, M.led_deps(M.get_ledger(sys, c1)), d => M.dep_get_qsr(d, a2),
            Equal.sym(List<&2, M.DepRec>, M.led_deps(M.get_ledger(sys, c1)), ds, h_ds))))

law pick_bool_same_true:
  for b: Bool
  {M.pick_bool(b, True{}, True{}) == True{} : Bool}

def pick_bool_same_true(b):
  match b:
    case True{}:
      {==}
    case False{}:
      {==}

law ledger_add_has:
  for led: M.ContractLedger
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  {M.dep_has(M.led_deps(M.ledger_add_reward(led, ep, addr, z, q)), addr) == True{} : Bool}

def ledger_add_has(led, ep, addr, z, q):
  match led:
    case M.CLed{+ds, hs}:
      +nz = Nat.add(M.dep_get_znn(ds, addr), z)
      +nq = Nat.add(M.dep_get_qsr(ds, addr), q)
      +isz = Bool.and(Nat.is_eq(z, 0n), Nat.is_eq(q, 0n))
      %sym_t(M.pick_bool(isz, M.add_reward_writes_zero_entry(), True{}), pick_bool_same_true(isz)) :
        {M.dep_has(M.dep_add_step(_, ds, addr, nz, nq), addr) == True{} : Bool}
      bool_or_true_l(Nat.is_eq(addr, addr), M.dep_has(M.dep_remove(ds, addr), addr), Arith.nat_eq_refl(addr))

law ledger_add_znn:
  for led: M.ContractLedger
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  {M.dep_get_znn(M.led_deps(M.ledger_add_reward(led, ep, addr, z, q)), addr) == Nat.add(M.dep_get_znn(M.led_deps(led), addr), z) : Nat}

def ledger_add_znn(led, ep, addr, z, q):
  match led:
    case M.CLed{+ds, hs}:
      +nz = Nat.add(M.dep_get_znn(ds, addr), z)
      +nq = Nat.add(M.dep_get_qsr(ds, addr), q)
      +isz = Bool.and(Nat.is_eq(z, 0n), Nat.is_eq(q, 0n))
      %sym_t(M.pick_bool(isz, M.add_reward_writes_zero_entry(), True{}), pick_bool_same_true(isz)) :
        {M.dep_get_znn(M.dep_add_step(_, ds, addr, nz, nq), addr) == nz : Nat}
      %sym_t(Nat.is_eq(addr, addr), Arith.nat_eq_refl(addr)) :
        {M.pick_nat(_, nz, M.dep_get_znn(M.dep_remove(ds, addr), addr)) == nz : Nat}
      {==}

law ledger_add_qsr:
  for led: M.ContractLedger
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  {M.dep_get_qsr(M.led_deps(M.ledger_add_reward(led, ep, addr, z, q)), addr) == Nat.add(M.dep_get_qsr(M.led_deps(led), addr), q) : Nat}

def ledger_add_qsr(led, ep, addr, z, q):
  match led:
    case M.CLed{+ds, hs}:
      +nz = Nat.add(M.dep_get_znn(ds, addr), z)
      +nq = Nat.add(M.dep_get_qsr(ds, addr), q)
      +isz = Bool.and(Nat.is_eq(z, 0n), Nat.is_eq(q, 0n))
      %sym_t(M.pick_bool(isz, M.add_reward_writes_zero_entry(), True{}), pick_bool_same_true(isz)) :
        {M.dep_get_qsr(M.dep_add_step(_, ds, addr, nz, nq), addr) == nq : Nat}
      %sym_t(Nat.is_eq(addr, addr), Arith.nat_eq_refl(addr)) :
        {M.pick_nat(_, nq, M.dep_get_qsr(M.dep_remove(ds, addr), addr)) == nq : Nat}
      {==}

law ledger_add_hznn:
  for led: M.ContractLedger
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  {M.hist_get_znn(M.led_hist(M.ledger_add_reward(led, ep, addr, z, q)), addr, ep) == Nat.add(M.hist_get_znn(M.led_hist(led), addr, ep), z) : Nat}

def ledger_add_hznn(led, ep, addr, z, q):
  match led:
    case M.CLed{ds, +hs}:
      +hz = Nat.add(M.hist_get_znn(hs, addr, ep), z)
      e_he = Arith.bool_and_intro(Nat.is_eq(addr, addr), Nat.is_eq(ep, ep), Arith.nat_eq_refl(addr), Arith.nat_eq_refl(ep))
      %sym_t(M.hist_key_eq(addr, ep, addr, ep), e_he) :
        {M.pick_nat(_, hz, M.hist_get_znn(M.hist_remove(hs, addr, ep), addr, ep)) == hz : Nat}
      {==}

law ledger_add_hqsr:
  for led: M.ContractLedger
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  {M.hist_get_qsr(M.led_hist(M.ledger_add_reward(led, ep, addr, z, q)), addr, ep) == Nat.add(M.hist_get_qsr(M.led_hist(led), addr, ep), q) : Nat}

def ledger_add_hqsr(led, ep, addr, z, q):
  match led:
    case M.CLed{ds, +hs}:
      +hq = Nat.add(M.hist_get_qsr(hs, addr, ep), q)
      e_he = Arith.bool_and_intro(Nat.is_eq(addr, addr), Nat.is_eq(ep, ep), Arith.nat_eq_refl(addr), Arith.nat_eq_refl(ep))
      %sym_t(M.hist_key_eq(addr, ep, addr, ep), e_he) :
        {M.pick_nat(_, hq, M.hist_get_qsr(M.hist_remove(hs, addr, ep), addr, ep)) == hq : Nat}
      {==}

law dep_remove_absent_id:
  for ds: List<&2, M.DepRec>
  for +a: Nat
  for habs: {M.dep_has(ds, a) == False{} : Bool}
  {M.dep_remove(ds, a) == ds : List<&2, M.DepRec>}

def dep_remove_absent_id(ds, a, habs):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      or_false_k(Nat.is_eq(k, a), M.dep_has(rest, a),
        {M.dep_remove_keep(Nat.is_eq(k, a), M.DRec{k, z, q}, M.dep_remove(rest, a)) == M.DRec{k, z, q} <> rest : List<&2, M.DepRec>}, habs)(hne => hr =>
          %sym_f(Nat.is_eq(k, a), hne) : {M.dep_remove_keep(_, M.DRec{k, z, q}, M.dep_remove(rest, a)) == M.DRec{k, z, q} <> rest : List<&2, M.DepRec>}
          cong(List<&2, M.DepRec>, List<&2, M.DepRec>, M.dep_remove(rest, a), rest, rs => M.DRec{k, z, q} <> rs, dep_remove_absent_id(rest, a, hr)))

law bool_not_true_to_false:
  for b: Bool
  for h: {Bool.not(b) == True{} : Bool}
  {b == False{} : Bool}

def bool_not_true_to_false(b, h):
  match b h:
    case False{} _:
      {==}
    case True{} e:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(e))

law dep_total_znn_remove_step:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for +q: Nat
  for +rest: List<&2, M.DepRec>
  for +a: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for habs_k: {M.dep_has(rest, k) == False{} : Bool}
  for ih: {Nat.add(M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a))) == M.dep_total_znn(rest) : Nat}
  {Nat.add(M.pick_nat(hit, z, M.dep_get_znn(rest, a)),
     M.dep_total_znn(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a)))) ==
   Nat.add(z, M.dep_total_znn(rest)) : Nat}

def dep_total_znn_remove_step(hit, k, z, q, rest, a, hhit, habs_k, ih):
  match hit hhit:
    case True{} ht:
      eq_ka = Arith.nat_eq_to_equal(k, a, ht)
      habs_a = Equal.trans(Bool, M.dep_has(rest, a), M.dep_has(rest, k), False{},
        cong(Nat, Bool, a, k, x => M.dep_has(rest, x), Equal.sym(Nat, k, a, eq_ka)), habs_k)
      cong(List<&2, M.DepRec>, Nat, M.dep_remove(rest, a), rest, rs => Nat.add(z, M.dep_total_znn(rs)), dep_remove_absent_id(rest, a, habs_a))
    case False{} _:
      Equal.trans(Nat,
        Nat.add(M.dep_get_znn(rest, a), Nat.add(z, M.dep_total_znn(M.dep_remove(rest, a)))),
        Nat.add(z, Nat.add(M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a)))),
        Nat.add(z, M.dep_total_znn(rest)),
        Equal.trans(Nat,
          Nat.add(M.dep_get_znn(rest, a), Nat.add(z, M.dep_total_znn(M.dep_remove(rest, a)))),
          Nat.add(Nat.add(M.dep_get_znn(rest, a), z), M.dep_total_znn(M.dep_remove(rest, a))),
          Nat.add(z, Nat.add(M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a)))),
          Equal.sym(Nat, Nat.add(Nat.add(M.dep_get_znn(rest, a), z), M.dep_total_znn(M.dep_remove(rest, a))),
            Nat.add(M.dep_get_znn(rest, a), Nat.add(z, M.dep_total_znn(M.dep_remove(rest, a)))),
            Arith.add_assoc(M.dep_get_znn(rest, a), z, M.dep_total_znn(M.dep_remove(rest, a)))),
          Equal.trans(Nat,
            Nat.add(Nat.add(M.dep_get_znn(rest, a), z), M.dep_total_znn(M.dep_remove(rest, a))),
            Nat.add(Nat.add(z, M.dep_get_znn(rest, a)), M.dep_total_znn(M.dep_remove(rest, a))),
            Nat.add(z, Nat.add(M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a)))),
            cong(Nat, Nat, Nat.add(M.dep_get_znn(rest, a), z), Nat.add(z, M.dep_get_znn(rest, a)),
              x => Nat.add(x, M.dep_total_znn(M.dep_remove(rest, a))), Arith.add_comm(M.dep_get_znn(rest, a), z)),
            Arith.add_assoc(z, M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a))))),
        cong(Nat, Nat, Nat.add(M.dep_get_znn(rest, a), M.dep_total_znn(M.dep_remove(rest, a))), M.dep_total_znn(rest),
          x => Nat.add(z, x), ih))

law dep_total_znn_remove:
  for ds: List<&2, M.DepRec>
  for +a: Nat
  for hnd: {M.deps_no_dups(ds) == True{} : Bool}
  {Nat.add(M.dep_get_znn(ds, a), M.dep_total_znn(M.dep_remove(ds, a))) == M.dep_total_znn(ds) : Nat}

def dep_total_znn_remove(ds, a, hnd):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      and_k(Bool.not(M.dep_has(rest, k)), M.deps_no_dups(rest),
        {Nat.add(M.pick_nat(Nat.is_eq(k, a), z, M.dep_get_znn(rest, a)),
           M.dep_total_znn(M.dep_remove_keep(Nat.is_eq(k, a), M.DRec{k, z, q}, M.dep_remove(rest, a)))) ==
         Nat.add(z, M.dep_total_znn(rest)) : Nat}, hnd)(hnot => hnr =>
          dep_total_znn_remove_step(Nat.is_eq(k, a), k, z, q, rest, a, {==},
            bool_not_true_to_false(M.dep_has(rest, k), hnot),
            dep_total_znn_remove(rest, a, hnr)))

law dep_total_qsr_remove_step:
  for hit: Bool
  for +k: Nat
  for +z: Nat
  for +q: Nat
  for +rest: List<&2, M.DepRec>
  for +a: Nat
  for hhit: {Nat.is_eq(k, a) == hit : Bool}
  for habs_k: {M.dep_has(rest, k) == False{} : Bool}
  for ih: {Nat.add(M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a))) == M.dep_total_qsr(rest) : Nat}
  {Nat.add(M.pick_nat(hit, q, M.dep_get_qsr(rest, a)),
     M.dep_total_qsr(M.dep_remove_keep(hit, M.DRec{k, z, q}, M.dep_remove(rest, a)))) ==
   Nat.add(q, M.dep_total_qsr(rest)) : Nat}

def dep_total_qsr_remove_step(hit, k, z, q, rest, a, hhit, habs_k, ih):
  match hit hhit:
    case True{} ht:
      eq_ka = Arith.nat_eq_to_equal(k, a, ht)
      habs_a = Equal.trans(Bool, M.dep_has(rest, a), M.dep_has(rest, k), False{},
        cong(Nat, Bool, a, k, x => M.dep_has(rest, x), Equal.sym(Nat, k, a, eq_ka)), habs_k)
      cong(List<&2, M.DepRec>, Nat, M.dep_remove(rest, a), rest, rs => Nat.add(q, M.dep_total_qsr(rs)), dep_remove_absent_id(rest, a, habs_a))
    case False{} _:
      Equal.trans(Nat,
        Nat.add(M.dep_get_qsr(rest, a), Nat.add(q, M.dep_total_qsr(M.dep_remove(rest, a)))),
        Nat.add(q, Nat.add(M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a)))),
        Nat.add(q, M.dep_total_qsr(rest)),
        Equal.trans(Nat,
          Nat.add(M.dep_get_qsr(rest, a), Nat.add(q, M.dep_total_qsr(M.dep_remove(rest, a)))),
          Nat.add(Nat.add(M.dep_get_qsr(rest, a), q), M.dep_total_qsr(M.dep_remove(rest, a))),
          Nat.add(q, Nat.add(M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a)))),
          Equal.sym(Nat, Nat.add(Nat.add(M.dep_get_qsr(rest, a), q), M.dep_total_qsr(M.dep_remove(rest, a))),
            Nat.add(M.dep_get_qsr(rest, a), Nat.add(q, M.dep_total_qsr(M.dep_remove(rest, a)))),
            Arith.add_assoc(M.dep_get_qsr(rest, a), q, M.dep_total_qsr(M.dep_remove(rest, a)))),
          Equal.trans(Nat,
            Nat.add(Nat.add(M.dep_get_qsr(rest, a), q), M.dep_total_qsr(M.dep_remove(rest, a))),
            Nat.add(Nat.add(q, M.dep_get_qsr(rest, a)), M.dep_total_qsr(M.dep_remove(rest, a))),
            Nat.add(q, Nat.add(M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a)))),
            cong(Nat, Nat, Nat.add(M.dep_get_qsr(rest, a), q), Nat.add(q, M.dep_get_qsr(rest, a)),
              x => Nat.add(x, M.dep_total_qsr(M.dep_remove(rest, a))), Arith.add_comm(M.dep_get_qsr(rest, a), q)),
            Arith.add_assoc(q, M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a))))),
        cong(Nat, Nat, Nat.add(M.dep_get_qsr(rest, a), M.dep_total_qsr(M.dep_remove(rest, a))), M.dep_total_qsr(rest),
          x => Nat.add(q, x), ih))

law dep_total_qsr_remove:
  for ds: List<&2, M.DepRec>
  for +a: Nat
  for hnd: {M.deps_no_dups(ds) == True{} : Bool}
  {Nat.add(M.dep_get_qsr(ds, a), M.dep_total_qsr(M.dep_remove(ds, a))) == M.dep_total_qsr(ds) : Nat}

def dep_total_qsr_remove(ds, a, hnd):
  match ds:
    case Nil{}:
      {==}
    case M.DRec{+k, +z, +q} <> +rest:
      and_k(Bool.not(M.dep_has(rest, k)), M.deps_no_dups(rest),
        {Nat.add(M.pick_nat(Nat.is_eq(k, a), q, M.dep_get_qsr(rest, a)),
           M.dep_total_qsr(M.dep_remove_keep(Nat.is_eq(k, a), M.DRec{k, z, q}, M.dep_remove(rest, a)))) ==
         Nat.add(q, M.dep_total_qsr(rest)) : Nat}, hnd)(hnot => hnr =>
          dep_total_qsr_remove_step(Nat.is_eq(k, a), k, z, q, rest, a, {==},
            bool_not_true_to_false(M.dep_has(rest, k), hnot),
            dep_total_qsr_remove(rest, a, hnr)))

law collect_preserves_hist_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for h_led: {M.get_ledger(sys, cid) == M.CLed{ds, hs} : M.ContractLedger}
  {M.led_hist(M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid)) ==
   M.led_hist(M.get_ledger(sys, cid)) : List<&2, M.HistRec>}

def collect_preserves_hist_step(has_any, sys, cid, ds, hs, addr, z, q, h_led):
  match has_any:
    case False{}:
      {==}
    case True{}:
      +led1 = {M.CLed{M.dep_remove(ds, addr), hs} : M.ContractLedger}
      +sys1 = M.set_ledger(sys, cid, led1)
      Equal.trans(List<&2, M.HistRec>,
        M.led_hist(M.get_ledger(sys1, cid)),
        hs,
        M.led_hist(M.get_ledger(sys, cid)),
        cong(M.ContractLedger, List<&2, M.HistRec>, M.get_ledger(sys1, cid), led1, l => M.led_hist(l), get_set_ledger_eq(sys, cid, led1)),
        cong(M.ContractLedger, List<&2, M.HistRec>, M.CLed{ds, hs}, M.get_ledger(sys, cid), l => M.led_hist(l),
          Equal.sym(M.ContractLedger, M.get_ledger(sys, cid), M.CLed{ds, hs}, h_led)))

law collect_conserves_znn_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for h_led: {M.get_ledger(sys, cid) == M.CLed{ds, hs} : M.ContractLedger}
  for h_z: {M.dep_get_znn(ds, addr) == z : Nat}
  for hnd: {M.deps_no_dups(ds) == True{} : Bool}
  {Nat.add(M.cres_znn(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)),
     M.dep_total_znn(M.led_deps(M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid)))) ==
   M.dep_total_znn(M.led_deps(M.get_ledger(sys, cid))) : Nat}

def collect_conserves_znn_step(has_any, sys, cid, ds, hs, addr, z, q, h_led, h_z, hnd):
  match has_any:
    case False{}:
      {==}
    case True{}:
      +led1 = {M.CLed{M.dep_remove(ds, addr), hs} : M.ContractLedger}
      +sys1 = M.set_ledger(sys, cid, led1)
      Equal.trans(Nat,
        Nat.add(z, M.dep_total_znn(M.led_deps(M.get_ledger(sys1, cid)))),
        Nat.add(M.dep_get_znn(ds, addr), M.dep_total_znn(M.dep_remove(ds, addr))),
        M.dep_total_znn(M.led_deps(M.get_ledger(sys, cid))),
        Equal.trans(Nat,
          Nat.add(z, M.dep_total_znn(M.led_deps(M.get_ledger(sys1, cid)))),
          Nat.add(z, M.dep_total_znn(M.dep_remove(ds, addr))),
          Nat.add(M.dep_get_znn(ds, addr), M.dep_total_znn(M.dep_remove(ds, addr))),
          cong(M.ContractLedger, Nat, M.get_ledger(sys1, cid), led1, l => Nat.add(z, M.dep_total_znn(M.led_deps(l))), get_set_ledger_eq(sys, cid, led1)),
          cong(Nat, Nat, z, M.dep_get_znn(ds, addr), x => Nat.add(x, M.dep_total_znn(M.dep_remove(ds, addr))),
            Equal.sym(Nat, M.dep_get_znn(ds, addr), z, h_z))),
        Equal.trans(Nat,
          Nat.add(M.dep_get_znn(ds, addr), M.dep_total_znn(M.dep_remove(ds, addr))),
          M.dep_total_znn(ds),
          M.dep_total_znn(M.led_deps(M.get_ledger(sys, cid))),
          dep_total_znn_remove(ds, addr, hnd),
          cong(M.ContractLedger, Nat, M.CLed{ds, hs}, M.get_ledger(sys, cid), l => M.dep_total_znn(M.led_deps(l)),
            Equal.sym(M.ContractLedger, M.get_ledger(sys, cid), M.CLed{ds, hs}, h_led))))

law collect_conserves_qsr_step:
  for has_any: Bool
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +ds: List<&2, M.DepRec>
  for +hs: List<&2, M.HistRec>
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  for h_led: {M.get_ledger(sys, cid) == M.CLed{ds, hs} : M.ContractLedger}
  for h_q: {M.dep_get_qsr(ds, addr) == q : Nat}
  for hnd: {M.deps_no_dups(ds) == True{} : Bool}
  {Nat.add(M.cres_qsr(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)),
     M.dep_total_qsr(M.led_deps(M.get_ledger(M.cres_sys(M.collect_step(has_any, sys, cid, ds, hs, addr, z, q)), cid)))) ==
   M.dep_total_qsr(M.led_deps(M.get_ledger(sys, cid))) : Nat}

def collect_conserves_qsr_step(has_any, sys, cid, ds, hs, addr, z, q, h_led, h_q, hnd):
  match has_any:
    case False{}:
      {==}
    case True{}:
      +led1 = {M.CLed{M.dep_remove(ds, addr), hs} : M.ContractLedger}
      +sys1 = M.set_ledger(sys, cid, led1)
      Equal.trans(Nat,
        Nat.add(q, M.dep_total_qsr(M.led_deps(M.get_ledger(sys1, cid)))),
        Nat.add(M.dep_get_qsr(ds, addr), M.dep_total_qsr(M.dep_remove(ds, addr))),
        M.dep_total_qsr(M.led_deps(M.get_ledger(sys, cid))),
        Equal.trans(Nat,
          Nat.add(q, M.dep_total_qsr(M.led_deps(M.get_ledger(sys1, cid)))),
          Nat.add(q, M.dep_total_qsr(M.dep_remove(ds, addr))),
          Nat.add(M.dep_get_qsr(ds, addr), M.dep_total_qsr(M.dep_remove(ds, addr))),
          cong(M.ContractLedger, Nat, M.get_ledger(sys1, cid), led1, l => Nat.add(q, M.dep_total_qsr(M.led_deps(l))), get_set_ledger_eq(sys, cid, led1)),
          cong(Nat, Nat, q, M.dep_get_qsr(ds, addr), x => Nat.add(x, M.dep_total_qsr(M.dep_remove(ds, addr))),
            Equal.sym(Nat, M.dep_get_qsr(ds, addr), q, h_q))),
        Equal.trans(Nat,
          Nat.add(M.dep_get_qsr(ds, addr), M.dep_total_qsr(M.dep_remove(ds, addr))),
          M.dep_total_qsr(ds),
          M.dep_total_qsr(M.led_deps(M.get_ledger(sys, cid))),
          dep_total_qsr_remove(ds, addr, hnd),
          cong(M.ContractLedger, Nat, M.CLed{ds, hs}, M.get_ledger(sys, cid), l => M.dep_total_qsr(M.led_deps(l)),
            Equal.sym(M.ContractLedger, M.get_ledger(sys, cid), M.CLed{ds, hs}, h_led))))

def Laws.reward_ledger_isolation_and_conservation(sys, c1, c2, ep, a1, a2, z, q):
  +led = M.get_ledger(sys, c1)
  +ds = M.led_deps(led)
  +hs = M.led_hist(led)
  +cz = M.dep_get_znn(ds, a1)
  +cq = M.dep_get_qsr(ds, a1)
  +ha = Bool.or(Nat.is_gt(cz, 0n), Nat.is_gt(cq, 0n))
  +led1 = M.ledger_add_reward(led, ep, a1, z, q)
  +sys1 = M.set_ledger(sys, c1, led1)
  (hne => collect_iso_c_step(ha, sys, c1, c2, ds, hs, a1, cz, cq, hne),
   (hne => collect_iso_az_step(ha, sys, c1, ds, hs, a1, a2, cz, cq, {==}, hne),
    (hne => collect_iso_aq_step(ha, sys, c1, ds, hs, a1, a2, cz, cq, {==}, hne),
     (Equal.trans(Bool, M.dep_has(M.led_deps(M.get_ledger(sys1, c1)), a1), M.dep_has(M.led_deps(led1), a1), True{},
        cong(M.ContractLedger, Bool, M.get_ledger(sys1, c1), led1, l => M.dep_has(M.led_deps(l), a1), get_set_ledger_eq(sys, c1, led1)),
        ledger_add_has(led, ep, a1, z, q)),
      (Equal.trans(Nat, M.dep_get_znn(M.led_deps(M.get_ledger(sys1, c1)), a1), M.dep_get_znn(M.led_deps(led1), a1),
         Nat.add(M.dep_get_znn(ds, a1), z),
         cong(M.ContractLedger, Nat, M.get_ledger(sys1, c1), led1, l => M.dep_get_znn(M.led_deps(l), a1), get_set_ledger_eq(sys, c1, led1)),
         ledger_add_znn(led, ep, a1, z, q)),
       (Equal.trans(Nat, M.dep_get_qsr(M.led_deps(M.get_ledger(sys1, c1)), a1), M.dep_get_qsr(M.led_deps(led1), a1),
          Nat.add(M.dep_get_qsr(ds, a1), q),
          cong(M.ContractLedger, Nat, M.get_ledger(sys1, c1), led1, l => M.dep_get_qsr(M.led_deps(l), a1), get_set_ledger_eq(sys, c1, led1)),
          ledger_add_qsr(led, ep, a1, z, q)),
        (Equal.trans(Nat, M.hist_get_znn(M.led_hist(M.get_ledger(sys1, c1)), a1, ep), M.hist_get_znn(M.led_hist(led1), a1, ep),
           Nat.add(M.hist_get_znn(hs, a1, ep), z),
           cong(M.ContractLedger, Nat, M.get_ledger(sys1, c1), led1, l => M.hist_get_znn(M.led_hist(l), a1, ep), get_set_ledger_eq(sys, c1, led1)),
           ledger_add_hznn(led, ep, a1, z, q)),
         (Equal.trans(Nat, M.hist_get_qsr(M.led_hist(M.get_ledger(sys1, c1)), a1, ep), M.hist_get_qsr(M.led_hist(led1), a1, ep),
            Nat.add(M.hist_get_qsr(hs, a1, ep), q),
            cong(M.ContractLedger, Nat, M.get_ledger(sys1, c1), led1, l => M.hist_get_qsr(M.led_hist(l), a1, ep), get_set_ledger_eq(sys, c1, led1)),
            ledger_add_hqsr(led, ep, a1, z, q)),
          (hne => get_set_ledger_ne(sys, c1, c2, led1, hne),
           hnd =>
             dup_k(Bool, M.deps_no_dups(ds), True{},
               {M.led_hist(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)) == M.led_hist(M.get_ledger(sys, c1)) : List<&2, M.HistRec>}
               & {Nat.add(M.cres_znn(M.collect_reward(sys, c1, a1)),
                    M.dep_total_znn(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)))) ==
                  M.dep_total_znn(M.led_deps(M.get_ledger(sys, c1))) : Nat}
               & {Nat.add(M.cres_qsr(M.collect_reward(sys, c1, a1)),
                    M.dep_total_qsr(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)))) ==
                  M.dep_total_qsr(M.led_deps(M.get_ledger(sys, c1))) : Nat}, hnd)(hn1 => hn2 =>
                 (collect_preserves_hist_step(ha, sys, c1, ds, hs, a1, cz, cq, ledger_eta(led)),
                  (collect_conserves_znn_step(ha, sys, c1, ds, hs, a1, cz, cq, ledger_eta(led), {==}, hn1),
                   collect_conserves_qsr_step(ha, sys, c1, ds, hs, a1, cz, cq, ledger_eta(led), {==}, hn2)))))))))))))

# Law 29 (PR #359): uint256_overflow_rejected_in_reward_credit
def Laws.uint256_overflow_rejected_in_reward_credit(max_u256, sys, cid, ep, addr, z, q):
  +led = M.get_ledger(sys, cid)
  +ds = M.led_deps(led)
  +hs = M.led_hist(led)
  +dz = Nat.add(M.dep_get_znn(ds, addr), z)
  +dq = Nat.add(M.dep_get_qsr(ds, addr), q)
  +hz = Nat.add(M.hist_get_znn(hs, addr, ep), z)
  +hq = Nat.add(M.hist_get_qsr(hs, addr, ep), q)
  +bdz = Nat.is_le(dz, max_u256)
  +bdq = Nat.is_le(dq, max_u256)
  +bhz = Nat.is_le(hz, max_u256)
  +bhq = Nat.is_le(hq, max_u256)
  (hov =>
    hf1 = Arith.nat_le_false_of_lt(max_u256, dz, hov)
    hf_dep = bool_and_false_l(bdz, bdq, hf1)
    hf_all = bool_and_false_l(Bool.and(bdz, bdq), Bool.and(bhz, bhq), hf_dep)
    %sym_f(M.add_reward_u256_fits(max_u256, dz, dq, hz, hq), hf_all) :
      {M.ares_ok(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == False{} : Bool}
      & {M.ares_sys(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys}
    ({==}, {==}),
   (hov =>
     hf2 = Arith.nat_le_false_of_lt(max_u256, dq, hov)
     hf_dep = bool_and_false_r(bdz, bdq, hf2)
     hf_all = bool_and_false_l(Bool.and(bdz, bdq), Bool.and(bhz, bhq), hf_dep)
     %sym_f(M.add_reward_u256_fits(max_u256, dz, dq, hz, hq), hf_all) :
       {M.ares_ok(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == False{} : Bool}
       & {M.ares_sys(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys}
     ({==}, {==}),
    (hov =>
      hf3 = Arith.nat_le_false_of_lt(max_u256, hz, hov)
      hf_hist = bool_and_false_l(bhz, bhq, hf3)
      hf_all = bool_and_false_r(Bool.and(bdz, bdq), Bool.and(bhz, bhq), hf_hist)
      %sym_f(M.add_reward_u256_fits(max_u256, dz, dq, hz, hq), hf_all) :
        {M.ares_ok(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == False{} : Bool}
        & {M.ares_sys(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys}
      ({==}, {==}),
     (hov =>
       hf4 = Arith.nat_le_false_of_lt(max_u256, hq, hov)
       hf_hist = bool_and_false_r(bhz, bhq, hf4)
       hf_all = bool_and_false_r(Bool.and(bdz, bdq), Bool.and(bhz, bhq), hf_hist)
       %sym_f(M.add_reward_u256_fits(max_u256, dz, dq, hz, hq), hf_all) :
         {M.ares_ok(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == False{} : Bool}
         & {M.ares_sys(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys}
       ({==}, {==}),
      h1 => h2 => h3 => h4 =>
        ht_dep = Arith.bool_and_intro(bdz, bdq, h1, h2)
        ht_hist = Arith.bool_and_intro(bhz, bhq, h3, h4)
        ht_all = Arith.bool_and_intro(Bool.and(bdz, bdq), Bool.and(bhz, bhq), ht_dep, ht_hist)
        %sym_t(M.add_reward_u256_fits(max_u256, dz, dq, hz, hq), ht_all) :
          {M.ares_ok(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == True{} : Bool}
          & {M.ares_sys(M.add_reward_checked_step(_, sys, cid, ep, addr, z, q)) == M.add_reward(sys, cid, ep, addr, z, q) : M.RewardsSys}
        ({==}, {==})))))
