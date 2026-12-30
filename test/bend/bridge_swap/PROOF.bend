import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive Bend 2.0.40 proofs for all 16 universal laws in bridge_swap/LAWS.bend.
# Zero escape hatches, zero unfinished holes, strict structural termination.

# =============================================================================
# 0. Reusable Arithmetic & Boolean Lemmas
# =============================================================================

def bool_and_false_r(a: Bool) -> {Bool.and(a, False{}) == False{} : Bool}:
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

def bool_or_true_r(a: Bool) -> {Bool.or(a, True{}) == True{} : Bool}:
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

def nat_add_lt_cancel_l(
  k: Nat, a: Nat, b: Nat,
  h: {Nat.is_lt(Nat.add(k, a), Nat.add(k, b)) == True{} : Bool}
) -> {Nat.is_lt(a, b) == True{} : Bool}:
  match k:
    case 0n:
      h
    case 1n+kp:
      nat_add_lt_cancel_l(kp, a, b, h)

def nat_sub_le_self(+a: Nat, +b: Nat) -> {Nat.is_le(Nat.sub(a, b), a) == True{} : Bool}:
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.nat_le_refl(1n+ap)
    case 1n+ap 1n+bp:
      Arith.nat_le_trans(Nat.sub(ap, bp), ap, 1n+ap,
        nat_sub_le_self(ap, bp),
        Arith.nat_lt_implies_le(ap, 1n+ap, Arith.nat_lt_succ_self(ap)))

def nat_sub_eq_zero_of_le(a: Nat, b: Nat, h: {Nat.is_le(a, b) == True{} : Bool}) -> {Nat.sub(a, b) == 0n : Nat}:
  match a b:
    case 0n _:
      {==}
    case 1n+ap 0n:
      Arith.absurd({1n+ap == 0n : Nat}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_sub_eq_zero_of_le(ap, bp, h)

def nat_sub_mono_l(+c: Nat, +a: Nat, +b: Nat, h: {Nat.is_le(a, b) == True{} : Bool}) -> {Nat.is_le(Nat.sub(a, c), Nat.sub(b, c)) == True{} : Bool}:
  match c a b:
    case 0n _ _:
      e1 = Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.sub(b, 0n)), Nat.sub(a, 0n), a, Arith.sub_zero_r(a))
      e2 = Equal.cong(Nat, Bool, x => Nat.is_le(a, x), Nat.sub(b, 0n), b, Arith.sub_zero_r(b))
      Equal.trans(Bool, Nat.is_le(Nat.sub(a, 0n), Nat.sub(b, 0n)), Nat.is_le(a, b), True{},
        Equal.trans(Bool, Nat.is_le(Nat.sub(a, 0n), Nat.sub(b, 0n)), Nat.is_le(a, Nat.sub(b, 0n)), Nat.is_le(a, b), e1, e2), h)
    case 1n+cp 0n _:
      Arith.nat_le_zero(Nat.sub(b, 1n+cp))
    case 1n+cp 1n+ap 0n:
      Arith.absurd({Nat.is_le(Nat.sub(ap, cp), 0n) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+cp 1n+ap 1n+bp:
      nat_sub_mono_l(cp, ap, bp, h)

def nat_sub_antimono_r(+a: Nat, +b: Nat, +c: Nat, h: {Nat.is_le(b, c) == True{} : Bool}) -> {Nat.is_le(Nat.sub(a, c), Nat.sub(a, b)) == True{} : Bool}:
  match a b c:
    case 0n _ _:
      {==}
    case 1n+ap 0n _:
      nat_sub_le_self(1n+ap, c)
    case 1n+ap 1n+bp 0n:
      Arith.absurd({Nat.is_le(1n+ap, Nat.sub(ap, bp)) == True{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp 1n+cp:
      nat_sub_antimono_r(ap, bp, cp, h)

def nat_sub_add_r(+b: Nat, +a: Nat, +c: Nat) -> {Nat.sub(a, Nat.add(b, c)) == Nat.sub(Nat.sub(a, b), c) : Nat}:
  match b a:
    case 0n _:
      Equal.sym(Nat, Nat.sub(Nat.sub(a, 0n), c), Nat.sub(a, c),
        Equal.cong(Nat, Nat, x => Nat.sub(x, c), Nat.sub(a, 0n), a, Arith.sub_zero_r(a)))
    case 1n+bp 0n:
      {==}
    case 1n+bp 1n+ap:
      nat_sub_add_r(bp, ap, c)

def nat_sub_add_ge(+b: Nat, +a: Nat, +c: Nat, h: {Nat.is_le(b, a) == True{} : Bool}) -> {Nat.sub(Nat.add(a, c), b) == Nat.add(Nat.sub(a, b), c) : Nat}:
  match b a:
    case 0n _:
      Equal.trans(Nat, Nat.sub(Nat.add(a, c), 0n), Nat.add(a, c), Nat.add(Nat.sub(a, 0n), c),
        Arith.sub_zero_r(Nat.add(a, c)),
        Equal.cong(Nat, Nat, x => Nat.add(x, c), a, Nat.sub(a, 0n), Equal.sym(Nat, Nat.sub(a, 0n), a, Arith.sub_zero_r(a))))
    case 1n+bp 0n:
      Arith.absurd({Nat.sub(c, 1n+bp) == c : Nat}, Arith.bool_false_ne_true(h))
    case 1n+bp 1n+ap:
      nat_sub_add_ge(bp, ap, c, h)

def div_mono_go(
  +a: Nat, +b: Nat, +bp: Nat, +ok: Bool,
  h: {Nat.is_le(a, b) == True{} : Bool},
  eok: {Nat.is_le(Nat.div(a, 1n+bp), Nat.div(b, 1n+bp)) == ok : Bool}
) -> {ok == True{} : Bool}:
  match ok:
    case True{}:
      {==}
    case False{}:
      +qa = Nat.div(a, 1n+bp)
      +qb = Nat.div(b, 1n+bp)
      +rb = Nat.mod(b, 1n+bp)
      +ra = Nat.mod(a, 1n+bp)
      h_qb_lt_qa = Arith.nat_le_false_implies_lt(qa, qb, eok)
      h_1qb_le_qa = Equal.trans(Bool, Nat.is_le(1n+qb, qa), Nat.is_lt(qb, qa), True{},
        Equal.sym(Bool, Nat.is_lt(qb, qa), Nat.is_le(1n+qb, qa), Arith.nat_lt_to_succ_le(qb, qa)), h_qb_lt_qa)
      # b = qb*(1+bp) + rb < qb*(1+bp) + (1+bp) = (1+qb)*(1+bp) <= qa*(1+bp) <= a
      h_rb_lt = Arith.divmod_rem_lt(b, bp)
      h_1rb_le = Equal.trans(Bool, Nat.is_le(1n+rb, 1n+bp), Nat.is_lt(rb, 1n+bp), True{},
        Equal.sym(Bool, Nat.is_lt(rb, 1n+bp), Nat.is_le(1n+rb, 1n+bp), Arith.nat_lt_to_succ_le(rb, 1n+bp)), h_rb_lt)
      h_1b_le = Arith.nat_add_le_compat_l(Nat.mul(qb, 1n+bp), 1n+rb, 1n+bp, h_1rb_le)
      e_1b = Arith.add_succ_r(Nat.mul(qb, 1n+bp), rb)
      e_1qb = Arith.add_comm(Nat.mul(qb, 1n+bp), 1n+bp)
      h_b_lt_1qb = Equal.trans(Bool,
        Nat.is_lt(b, Nat.mul(1n+qb, 1n+bp)),
        Nat.is_lt(Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
        True{},
        Equal.cong(Nat, Bool, x => Nat.is_lt(x, Nat.mul(1n+qb, 1n+bp)), b, Nat.add(Nat.mul(qb, 1n+bp), rb),
          Equal.sym(Nat, Nat.add(Nat.mul(qb, 1n+bp), rb), b, Arith.divmod_euclid(b, bp))),
        Equal.trans(Bool,
          Nat.is_lt(Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
          Nat.is_le(1n+Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
          True{},
          Arith.nat_lt_to_succ_le(Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
          Equal.trans(Bool,
            Nat.is_le(1n+Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
            Nat.is_le(Nat.add(Nat.mul(qb, 1n+bp), 1n+rb), Nat.add(Nat.mul(qb, 1n+bp), 1n+bp)),
            True{},
            Equal.trans(Bool,
              Nat.is_le(1n+Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.mul(1n+qb, 1n+bp)),
              Nat.is_le(Nat.add(Nat.mul(qb, 1n+bp), 1n+rb), Nat.mul(1n+qb, 1n+bp)),
              Nat.is_le(Nat.add(Nat.mul(qb, 1n+bp), 1n+rb), Nat.add(Nat.mul(qb, 1n+bp), 1n+bp)),
              Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.mul(1n+qb, 1n+bp)), 1n+Nat.add(Nat.mul(qb, 1n+bp), rb), Nat.add(Nat.mul(qb, 1n+bp), 1n+rb),
                Equal.sym(Nat, Nat.add(Nat.mul(qb, 1n+bp), 1n+rb), 1n+Nat.add(Nat.mul(qb, 1n+bp), rb), e_1b)),
              Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(Nat.mul(qb, 1n+bp), 1n+rb), x), Nat.add(1n+bp, Nat.mul(qb, 1n+bp)), Nat.add(Nat.mul(qb, 1n+bp), 1n+bp),
                Equal.sym(Nat, Nat.add(Nat.mul(qb, 1n+bp), 1n+bp), Nat.add(1n+bp, Nat.mul(qb, 1n+bp)), e_1qb))),
            h_1b_le)))
      h_1qb_le_a = Arith.nat_le_trans(Nat.mul(1n+qb, 1n+bp), Nat.mul(qa, 1n+bp), a,
        Arith.nat_mul_le_compat_r(1n+qb, qa, 1n+bp, h_1qb_le_qa),
        Equal.trans(Bool,
          Nat.is_le(Nat.mul(qa, 1n+bp), a),
          Nat.is_le(Nat.mul(qa, 1n+bp), Nat.add(Nat.mul(qa, 1n+bp), ra)),
          True{},
          Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(qa, 1n+bp), x), a, Nat.add(Nat.mul(qa, 1n+bp), ra),
            Equal.sym(Nat, Nat.add(Nat.mul(qa, 1n+bp), ra), a, Arith.divmod_euclid(a, bp))),
          Arith.nat_le_add_r(Nat.mul(qa, 1n+bp), ra)))
      h_b_lt_a = Arith.nat_lt_trans_le(b, Nat.mul(1n+qb, 1n+bp), a, h_b_lt_1qb, h_1qb_le_a)
      Arith.absurd({False{} == True{} : Bool}, Arith.nat_lt_not_le(b, a, h_b_lt_a, h))

def div_mono(
  +a: Nat, +b: Nat, +bp: Nat,
  h: {Nat.is_le(a, b) == True{} : Bool}
) -> {Nat.is_le(Nat.div(a, 1n+bp), Nat.div(b, 1n+bp)) == True{} : Bool}:
  div_mono_go(a, b, bp, Nat.is_le(Nat.div(a, 1n+bp), Nat.div(b, 1n+bp)), h, {==})

def div_add_exact(+a: Nat, +bp: Nat) -> {Nat.div(Nat.add(a, 1n+bp), 1n+bp) == 1n+Nat.div(a, 1n+bp) : Nat}:
  +q = Nat.div(a, 1n+bp)
  +r = Nat.mod(a, 1n+bp)
  e_eu = Equal.sym(Nat, Nat.add(Nat.mul(q, 1n+bp), r), a, Arith.divmod_euclid(a, bp))
  e1 = Equal.cong(Nat, Nat, x => Nat.add(x, 1n+bp), a, Nat.add(Nat.mul(q, 1n+bp), r), e_eu)
  e2 = Arith.add_assoc(Nat.mul(q, 1n+bp), r, 1n+bp)
  e3 = Equal.cong(Nat, Nat, x => Nat.add(Nat.mul(q, 1n+bp), x), Nat.add(r, 1n+bp), Nat.add(1n+bp, r), Arith.add_comm(r, 1n+bp))
  e4 = Equal.sym(Nat, Nat.add(Nat.add(Nat.mul(q, 1n+bp), 1n+bp), r), Nat.add(Nat.mul(q, 1n+bp), Nat.add(1n+bp, r)), Arith.add_assoc(Nat.mul(q, 1n+bp), 1n+bp, r))
  e5 = Equal.cong(Nat, Nat, x => Nat.add(x, r), Nat.add(Nat.mul(q, 1n+bp), 1n+bp), Nat.add(1n+bp, Nat.mul(q, 1n+bp)), Arith.add_comm(Nat.mul(q, 1n+bp), 1n+bp))
  e_sum = Equal.trans(Nat, Nat.add(a, 1n+bp), Nat.add(Nat.mul(q, 1n+bp), Nat.add(1n+bp, r)), Nat.add(Nat.mul(1n+q, 1n+bp), r),
    Equal.trans(Nat, Nat.add(a, 1n+bp), Nat.add(Nat.mul(q, 1n+bp), Nat.add(r, 1n+bp)), Nat.add(Nat.mul(q, 1n+bp), Nat.add(1n+bp, r)),
      Equal.trans(Nat, Nat.add(a, 1n+bp), Nat.add(Nat.add(Nat.mul(q, 1n+bp), r), 1n+bp), Nat.add(Nat.mul(q, 1n+bp), Nat.add(r, 1n+bp)), e1, e2), e3),
    Equal.trans(Nat, Nat.add(Nat.mul(q, 1n+bp), Nat.add(1n+bp, r)), Nat.add(Nat.add(Nat.mul(q, 1n+bp), 1n+bp), r), Nat.add(Nat.mul(1n+q, 1n+bp), r), e4, e5))
  Equal.trans(Nat, Nat.div(Nat.add(a, 1n+bp), 1n+bp), Nat.div(Nat.add(Nat.mul(1n+q, 1n+bp), r), 1n+bp), 1n+q,
    Equal.cong(Nat, Nat, x => Nat.div(x, 1n+bp), Nat.add(a, 1n+bp), Nat.add(Nat.mul(1n+q, 1n+bp), r), e_sum),
    Arith.div_add_mul(1n+q, r, bp, Arith.divmod_rem_lt(a, bp)))

def div_ge_of_mul_le(
  +k: Nat, +a: Nat, +bp: Nat,
  h: {Nat.is_le(Nat.mul(k, 1n+bp), a) == True{} : Bool}
) -> {Nat.is_le(k, Nat.div(a, 1n+bp)) == True{} : Bool}:
  e_k = Equal.trans(Nat,
    Nat.div(Nat.mul(k, 1n+bp), 1n+bp),
    Nat.div(Nat.add(Nat.mul(k, 1n+bp), 0n), 1n+bp),
    k,
    Equal.cong(Nat, Nat, x => Nat.div(x, 1n+bp), Nat.mul(k, 1n+bp), Nat.add(Nat.mul(k, 1n+bp), 0n),
      Equal.sym(Nat, Nat.add(Nat.mul(k, 1n+bp), 0n), Nat.mul(k, 1n+bp), Arith.add_zero_r(Nat.mul(k, 1n+bp)))),
    Arith.div_add_mul(k, 0n, bp, {==}))
  Equal.trans(Bool,
    Nat.is_le(k, Nat.div(a, 1n+bp)),
    Nat.is_le(Nat.div(Nat.mul(k, 1n+bp), 1n+bp), Nat.div(a, 1n+bp)),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.div(a, 1n+bp)), k, Nat.div(Nat.mul(k, 1n+bp), 1n+bp),
      Equal.sym(Nat, Nat.div(Nat.mul(k, 1n+bp), 1n+bp), k, e_k)),
    div_mono(Nat.mul(k, 1n+bp), a, bp, h))

def nat_mul_div_le_self(
  +amt: Nat, +pct: Nat, +bp: Nat,
  h: {Nat.is_le(pct, 1n+bp) == True{} : Bool}
) -> {Nat.is_le(Nat.div(Nat.mul(amt, pct), 1n+bp), amt) == True{} : Bool}:
  h1 = Arith.nat_mul_le_compat_l(amt, pct, 1n+bp, h)
  h_lt = Arith.nat_le_trans_lt(Nat.mul(amt, pct), Nat.mul(amt, 1n+bp), Nat.mul(1n+bp, 1n+amt),
    h1,
    Equal.trans(Bool,
      Nat.is_lt(Nat.mul(amt, 1n+bp), Nat.mul(1n+bp, 1n+amt)),
      Nat.is_lt(Nat.mul(1n+bp, amt), Nat.mul(1n+bp, 1n+amt)),
      True{},
      Equal.cong(Nat, Bool, x => Nat.is_lt(x, Nat.mul(1n+bp, 1n+amt)), Nat.mul(amt, 1n+bp), Nat.mul(1n+bp, amt), Arith.mul_comm(amt, 1n+bp)),
      Equal.trans(Bool,
        Nat.is_lt(Nat.mul(1n+bp, amt), Nat.mul(1n+bp, 1n+amt)),
        Nat.is_lt(Nat.mul(1n+bp, amt), Nat.add(1n+bp, Nat.mul(1n+bp, amt))),
        True{},
        Equal.cong(Nat, Bool, x => Nat.is_lt(Nat.mul(1n+bp, amt), x), Nat.mul(1n+bp, 1n+amt), Nat.add(1n+bp, Nat.mul(1n+bp, amt)), Arith.mul_succ_r(1n+bp, amt)),
        Arith.nat_lt_add_r(Nat.mul(1n+bp, amt), bp))))
  h_div_lt = Arith.div_lt_of_lt_mul(Nat.mul(amt, pct), bp, 1n+amt, h_lt)
  Equal.trans(Bool,
    Nat.is_le(Nat.div(Nat.mul(amt, pct), 1n+bp), amt),
    Nat.is_lt(Nat.div(Nat.mul(amt, pct), 1n+bp), 1n+amt),
    True{},
    Equal.sym(Bool, Nat.is_lt(Nat.div(Nat.mul(amt, pct), 1n+bp), 1n+amt), Nat.is_le(Nat.div(Nat.mul(amt, pct), 1n+bp), amt),
      Arith.nat_lt_succ_le(Nat.div(Nat.mul(amt, pct), 1n+bp), amt)),
    h_div_lt)

# =============================================================================
# 1. SwapContract Proofs (Laws 1-2)
# =============================================================================

# Law 1: swap_claim_once

def swap_find_put_same_step(
  eqk: Bool, +k: Nat, ez: Nat, eq: Nat, +rest: List<&2, M.SwapEntry>,
  +kid: Nat, +z: Nat, +q: Nat,
  heq: {Nat.is_eq(k, kid) == eqk : Bool},
  ih: {M.swap_find(M.swap_put(rest, kid, z, q), kid) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}
) -> {M.swap_find(M.pick_swap_list(eqk, M.SEntry{kid, z, q} <> rest, M.SEntry{k, ez, eq} <> M.swap_put(rest, kid, z, q)), kid) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}:
  match eqk:
    case True{}:
      %Equal.sym(Bool, Nat.is_eq(kid, kid), True{}, Arith.nat_eq_refl(kid)) : {M.pick_maybe_swap(_, Some{M.SEntry{kid, z, q}}, M.swap_find(rest, kid)) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}
      {==}
    case False{}:
      %Equal.sym(Bool, Nat.is_eq(k, kid), False{}, heq) : {M.pick_maybe_swap(_, Some{M.SEntry{k, ez, eq}}, M.swap_find(M.swap_put(rest, kid, z, q), kid)) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}
      ih

def swap_find_put_same(
  es: List<&2, M.SwapEntry>, +kid: Nat, +z: Nat, +q: Nat
) -> {M.swap_find(M.swap_put(es, kid, z, q), kid) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}:
  match es:
    case Nil{}:
      %Equal.sym(Bool, Nat.is_eq(kid, kid), True{}, Arith.nat_eq_refl(kid)) : {M.pick_maybe_swap(_, Some{M.SEntry{kid, z, q}}, None{}) == Some{M.SEntry{kid, z, q}} : Maybe<&2, M.SwapEntry>}
      {==}
    case M.SEntry{+k, ez, eq} <> +rest:
      swap_find_put_same_step(Nat.is_eq(k, kid), k, ez, eq, rest, kid, z, q, {==}, swap_find_put_same(rest, kid, z, q))

def swap_claim_once_found(
  has_pos: Bool, +es: List<&2, M.SwapEntry>, +kid: Nat, z: Nat, q: Nat, +e1: Nat, +e2: Nat,
  hok: {M.swap_status_ok(M.sres_status(M.swap_retrieve_found(has_pos, es, kid, z, q, e1))) == True{} : Bool}
) -> {M.swap_status_ok(M.sres_status(M.swap_retrieve(M.sres_entries(M.swap_retrieve_found(has_pos, es, kid, z, q, e1)), kid, e2))) == False{} : Bool} &
     {M.sres_znn(M.swap_retrieve(M.sres_entries(M.swap_retrieve_found(has_pos, es, kid, z, q, e1)), kid, e2)) == 0n : Nat} &
     {M.sres_qsr(M.swap_retrieve(M.sres_entries(M.swap_retrieve_found(has_pos, es, kid, z, q, e1)), kid, e2)) == 0n : Nat}:
  match has_pos:
    case False{}:
      Arith.absurd(
        {M.swap_status_ok(M.sres_status(M.swap_retrieve(es, kid, e2))) == False{} : Bool} &
        {M.sres_znn(M.swap_retrieve(es, kid, e2)) == 0n : Nat} &
        {M.sres_qsr(M.swap_retrieve(es, kid, e2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case True{}:
      +es1 = M.swap_put(es, kid, 0n, 0n)
      e_find = swap_find_put_same(es, kid, 0n, 0n)
      +e_r2 = Equal.cong(Maybe<&2, M.SwapEntry>, M.SwapRes, f => M.swap_retrieve_step(f, es1, kid, e2), M.swap_find(es1, kid), Some{M.SEntry{kid, 0n, 0n}}, e_find)
      p1 = Equal.cong(M.SwapRes, Bool, r => M.swap_status_ok(M.sres_status(r)), M.swap_retrieve(es1, kid, e2), M.SRes{M.SwapErrMissing{}, 0n, 0n, es1}, e_r2)
      p2 = Equal.cong(M.SwapRes, Nat, M.sres_znn, M.swap_retrieve(es1, kid, e2), M.SRes{M.SwapErrMissing{}, 0n, 0n, es1}, e_r2)
      p3 = Equal.cong(M.SwapRes, Nat, M.sres_qsr, M.swap_retrieve(es1, kid, e2), M.SRes{M.SwapErrMissing{}, 0n, 0n, es1}, e_r2)
      (p1, (p2, p3))

def swap_claim_once_go(
  found: Maybe<&2, M.SwapEntry>, +es: List<&2, M.SwapEntry>, +kid: Nat, +e1: Nat, +e2: Nat,
  hok: {M.swap_status_ok(M.sres_status(M.swap_retrieve_step(found, es, kid, e1))) == True{} : Bool}
) -> {M.swap_status_ok(M.sres_status(M.swap_retrieve(M.sres_entries(M.swap_retrieve_step(found, es, kid, e1)), kid, e2))) == False{} : Bool} &
     {M.sres_znn(M.swap_retrieve(M.sres_entries(M.swap_retrieve_step(found, es, kid, e1)), kid, e2)) == 0n : Nat} &
     {M.sres_qsr(M.swap_retrieve(M.sres_entries(M.swap_retrieve_step(found, es, kid, e1)), kid, e2)) == 0n : Nat}:
  match found:
    case None{}:
      Arith.absurd(
        {M.swap_status_ok(M.sres_status(M.swap_retrieve(es, kid, e2))) == False{} : Bool} &
        {M.sres_znn(M.swap_retrieve(es, kid, e2)) == 0n : Nat} &
        {M.sres_qsr(M.swap_retrieve(es, kid, e2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case Some{M.SEntry{_, +z, +q}}:
      swap_claim_once_found(M.swap_entry_positive(z, q), es, kid, z, q, e1, e2, hok)

def Laws.swap_claim_once(es, kid, e1, e2, hok):
  swap_claim_once_go(M.swap_find(es, kid), es, kid, e1, e2, hok)

# Law 2: swap_decay_spec

def swap_decay_100_go(
  before: Bool, +e: Nat,
  hle: {Nat.is_le(e, 118n) == True{} : Bool},
  ebef: {Nat.is_lt(e, 90n) == before : Bool}
) -> {M.swap_decay_go(before, e) == 100n : Nat}:
  match before:
    case True{}:
      {==}
    case False{}:
      h_sub_le = nat_sub_mono_l(90n, e, 118n, hle)
      h_lt30 = Equal.trans(Bool,
        Nat.is_lt(1n+Nat.sub(e, 90n), 30n),
        Nat.is_le(1n+Nat.sub(e, 90n), 29n),
        True{},
        Arith.nat_lt_succ_le(1n+Nat.sub(e, 90n), 29n),
        h_sub_le)
      e_div0 = Arith.div_small(1n+Nat.sub(e, 90n), 29n, h_lt30)
      Equal.cong(Nat, Nat, t => Nat.sub(100n, Nat.mul(10n, t)), Nat.div(1n+Nat.sub(e, 90n), 30n), 0n, e_div0)

def swap_decay_mono_go(
  b1: Bool, b2: Bool, +e1: Nat, +e2: Nat,
  hle: {Nat.is_le(e1, e2) == True{} : Bool},
  eb1: {Nat.is_lt(e1, 90n) == b1 : Bool},
  eb2: {Nat.is_lt(e2, 90n) == b2 : Bool}
) -> {Nat.is_le(M.swap_decay_go(b2, e2), M.swap_decay_go(b1, e1)) == True{} : Bool}:
  match b1 b2:
    case True{} True{}:
      {==}
    case True{} False{}:
      nat_sub_le_self(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(e2, 90n), 30n)))
    case False{} True{}:
      h90_le_e1 = Arith.nat_lt_false_implies_le(e1, 90n, eb1)
      h90_le_e2 = Arith.nat_le_trans(90n, e1, e2, h90_le_e1, hle)
      Arith.absurd({Nat.is_le(100n, M.swap_decay_go(False{}, e1)) == True{} : Bool}, Arith.nat_lt_not_le(e2, 90n, eb2, h90_le_e2))
    case False{} False{}:
      h_sub = nat_sub_mono_l(90n, e1, e2, hle)
      h_div = div_mono(1n+Nat.sub(e1, 90n), 1n+Nat.sub(e2, 90n), 29n, h_sub)
      h_mul = Arith.nat_mul_le_compat_l(10n, Nat.div(1n+Nat.sub(e1, 90n), 30n), Nat.div(1n+Nat.sub(e2, 90n), 30n), h_div)
      nat_sub_antimono_r(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(e1, 90n), 30n)), Nat.mul(10n, Nat.div(1n+Nat.sub(e2, 90n), 30n)), h_mul)

def swap_decay_step30(+e1: Nat) -> {M.swap_decay_pct(Nat.add(Nat.add(90n, e1), 30n)) == Nat.sub(M.swap_decay_pct(Nat.add(90n, e1)), 10n) : Nat}:
  +a = Nat.add(90n, e1)
  +b = Nat.add(a, 30n)
  +ha_ge = Arith.nat_le_add_r(90n, e1)
  hb_ge = Arith.nat_le_trans(90n, a, b, ha_ge, Arith.nat_le_add_r(a, 30n))
  ea_lt = Arith.nat_lt_false_of_le(a, 90n, ha_ge)
  eb_lt = Arith.nat_lt_false_of_le(b, 90n, hb_ge)
  e_pct_a = Equal.cong(Bool, Nat, c => M.swap_decay_go(c, a), Nat.is_lt(a, 90n), False{}, ea_lt)
  e_pct_b = Equal.cong(Bool, Nat, c => M.swap_decay_go(c, b), Nat.is_lt(b, 90n), False{}, eb_lt)
  +e_sub_a = Arith.add_sub_cancel_l(90n, e1)
  e_sub_b = Equal.trans(Nat, Nat.sub(b, 90n), Nat.add(Nat.sub(a, 90n), 30n), Nat.add(e1, 30n),
    nat_sub_add_ge(90n, a, 30n, ha_ge),
    Equal.cong(Nat, Nat, x => Nat.add(x, 30n), Nat.sub(a, 90n), e1, e_sub_a))
  +ta = Nat.div(1n+e1, 30n)
  e_tb = Equal.trans(Nat,
    Nat.div(1n+Nat.sub(b, 90n), 30n),
    Nat.div(Nat.add(1n+e1, 30n), 30n),
    1n+ta,
    Equal.cong(Nat, Nat, x => Nat.div(1n+x, 30n), Nat.sub(b, 90n), Nat.add(e1, 30n), e_sub_b),
    div_add_exact(1n+e1, 29n))
  e_lhs_body = Equal.trans(Nat,
    Nat.sub(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(b, 90n), 30n))),
    Nat.sub(100n, Nat.mul(10n, 1n+ta)),
    Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n),
    Equal.cong(Nat, Nat, t => Nat.sub(100n, Nat.mul(10n, t)), Nat.div(1n+Nat.sub(b, 90n), 30n), 1n+ta, e_tb),
    Equal.trans(Nat,
      Nat.sub(100n, Nat.mul(10n, 1n+ta)),
      Nat.sub(100n, Nat.add(Nat.mul(10n, ta), 10n)),
      Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n),
      Equal.cong(Nat, Nat, x => Nat.sub(100n, x), Nat.mul(10n, 1n+ta), Nat.add(Nat.mul(10n, ta), 10n),
        Equal.trans(Nat, Nat.mul(10n, 1n+ta), Nat.add(10n, Nat.mul(10n, ta)), Nat.add(Nat.mul(10n, ta), 10n),
          Arith.mul_succ_r(10n, ta), Arith.add_comm(10n, Nat.mul(10n, ta)))),
      nat_sub_add_r(Nat.mul(10n, ta), 100n, 10n)))
  e_rhs_body = Equal.cong(Nat, Nat, x => Nat.sub(Nat.sub(100n, Nat.mul(10n, Nat.div(1n+x, 30n))), 10n), Nat.sub(a, 90n), e1, e_sub_a)
  Equal.trans(Nat,
    M.swap_decay_pct(b),
    Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n),
    Nat.sub(M.swap_decay_pct(a), 10n),
    Equal.trans(Nat, M.swap_decay_pct(b), Nat.sub(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(b, 90n), 30n))), Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n), e_pct_b, e_lhs_body),
    Equal.sym(Nat, Nat.sub(M.swap_decay_pct(a), 10n), Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n),
      Equal.trans(Nat, Nat.sub(M.swap_decay_pct(a), 10n), Nat.sub(Nat.sub(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(a, 90n), 30n))), 10n), Nat.sub(Nat.sub(100n, Nat.mul(10n, ta)), 10n),
        Equal.cong(Nat, Nat, x => Nat.sub(x, 10n), M.swap_decay_pct(a), Nat.sub(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(a, 90n), 30n))), e_pct_a),
        e_rhs_body)))

def swap_decay_zero_pct(+e: Nat, +hge: {Nat.is_le(389n, e) == True{} : Bool}) -> {M.swap_decay_pct(e) == 0n : Nat}:
  h90_le = Arith.nat_le_trans(90n, 389n, e, {==}, hge)
  e_lt = Arith.nat_lt_false_of_le(e, 90n, h90_le)
  e_pct = Equal.cong(Bool, Nat, c => M.swap_decay_go(c, e), Nat.is_lt(e, 90n), False{}, e_lt)
  h_sub = nat_sub_mono_l(90n, 389n, e, hge)
  # 300 == 1 + (389 - 90) <= 1 + (e - 90), and 10 * 30 == 300
  h_ticks = div_ge_of_mul_le(10n, 1n+Nat.sub(e, 90n), 29n, h_sub)
  h_100 = Arith.nat_mul_le_compat_l(10n, 10n, Nat.div(1n+Nat.sub(e, 90n), 30n), h_ticks)
  Equal.trans(Nat, M.swap_decay_pct(e), M.swap_decay_go(False{}, e), 0n, e_pct,
    nat_sub_eq_zero_of_le(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(e, 90n), 30n)), h_100))

def swap_decay_le_100_go(b: Bool, +e: Nat) -> {Nat.is_le(M.swap_decay_go(b, e), 100n) == True{} : Bool}:
  match b:
    case True{}:
      {==}
    case False{}:
      nat_sub_le_self(100n, Nat.mul(10n, Nat.div(1n+Nat.sub(e, 90n), 30n)))

def Laws.swap_decay_spec(e_le118, e1, e2, e_ge389, amt, hle118, hle, hge389):
  p1 = swap_decay_100_go(Nat.is_lt(e_le118, 90n), e_le118, hle118, {==})
  p2 = swap_decay_mono_go(Nat.is_lt(e1, 90n), Nat.is_lt(e2, 90n), e1, e2, hle, {==}, {==})
  p3 = swap_decay_step30(e1)
  +p4 = swap_decay_zero_pct(e_ge389, hge389)
  p5 = Equal.trans(Nat,
    M.swap_apply_decay(amt, M.swap_decay_pct(e_ge389)),
    Nat.div(Nat.mul(amt, 0n), 100n),
    0n,
    Equal.cong(Nat, Nat, p => M.swap_apply_decay(amt, p), M.swap_decay_pct(e_ge389), 0n, p4),
    Equal.cong(Nat, Nat, x => Nat.div(x, 100n), Nat.mul(amt, 0n), 0n, Arith.mul_zero_r(amt)))
  +p6 = swap_decay_le_100_go(Nat.is_lt(e1, 90n), e1)
  p7 = nat_mul_div_le_self(amt, M.swap_decay_pct(e1), 99n, p6)
  (p1, (p2, (p3, (p4, (p5, (p6, p7))))))

# =============================================================================
# 2. BridgeContract Proofs (Laws 3-11)
# =============================================================================

# Law 3: bridge_wrap_unwrap_redeem_conservation

def wrap_fee_net_ok(
  owned: Bool, +amt: Nat, +fee_pct: Nat, +bp: Nat, +locked: Nat, +fees: Nat, +burned: Nat,
  hfee: {Nat.is_le(fee_pct, 1n+bp) == True{} : Bool}
) -> {Nat.is_le(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), amt) == True{} : Bool} &
     {Nat.add(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_net(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat}:
  match owned:
    case True{}:
      +fee = M.wrap_calc_fee(amt, fee_pct, 1n+bp)
      +h_le = nat_mul_div_le_self(amt, fee_pct, bp, hfee)
      (h_le, Arith.nat_le_add_sub(amt, fee, h_le))
    case False{}:
      +fee = M.wrap_calc_fee(amt, fee_pct, 1n+bp)
      +h_le = nat_mul_div_le_self(amt, fee_pct, bp, hfee)
      (h_le, Arith.nat_le_add_sub(amt, fee, h_le))

def unowned_redeem_vault_ok(
  +locked: Nat, +ap: Nat, +fee_pct: Nat, +bp: Nat, +tx_h: Nat, +log_i: Nat, +reg_h: Nat, +delay: Nat
) -> {M.bstate_locked(M.bres_state(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, 1n+ap, fee_pct, 1n+bp, M.WVault{locked, 0n, 0n})))}, tx_h, log_i, reg_h, 1n+ap, False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == locked : Nat} &
     {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, Nat.add(locked, 1n+ap), False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == False{} : Bool}:
  +e_keq = Arith.bool_and_intro(Nat.is_eq(tx_h, tx_h), Nat.is_eq(log_i, log_i), Arith.nat_eq_refl(tx_h), Arith.nat_eq_refl(log_i))
  +e_del = Arith.nat_le_refl(Nat.add(reg_h, delay))
  +locked1 = Nat.add(locked, 1n+ap)
  +rec1 = {M.URec{tx_h, log_i, reg_h, 1n+ap, False{}, False{}, False{}, 0n, 0n} : M.UnwrapRec}
  h_bal1 = Equal.trans(Bool,
    Nat.is_le(1n+ap, locked1),
    Nat.is_le(1n+ap, Nat.add(1n+ap, locked)),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(1n+ap, x), locked1, Nat.add(1n+ap, locked), Arith.add_comm(locked, 1n+ap)),
    Arith.nat_le_add_r(1n+ap, locked))
  e_f1 = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
    c => M.pick_maybe_unwrap(c, Some{rec1}, None{}),
    M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
  e_rd1 = Equal.trans(M.BridgeRes,
    M.bridge_redeem_found(M.unwrap_find([rec1], tx_h, log_i), [rec1], locked1, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}),
    M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, Nat.add(reg_h, delay)), [rec1], locked1, tx_h, log_i, 1n+ap, False{}, False{}),
    M.bridge_redeem_vault(True{}, [rec1], locked1, tx_h, log_i, 1n+ap, False{}),
    Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes, f => M.bridge_redeem_found(f, [rec1], locked1, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}),
      M.unwrap_find([rec1], tx_h, log_i), Some{rec1}, e_f1),
    Equal.trans(M.BridgeRes,
      M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, Nat.add(reg_h, delay)), [rec1], locked1, tx_h, log_i, 1n+ap, False{}, False{}),
      M.bridge_redeem_vault(Nat.is_le(1n+ap, locked1), [rec1], locked1, tx_h, log_i, 1n+ap, False{}),
      M.bridge_redeem_vault(True{}, [rec1], locked1, tx_h, log_i, 1n+ap, False{}),
      Equal.cong(Bool, M.BridgeRes, c => M.bridge_redeem_check_delay(c, [rec1], locked1, tx_h, log_i, 1n+ap, False{}, False{}),
        M.redeem_delay_ok(reg_h, delay, Nat.add(reg_h, delay)), True{}, e_del),
      Equal.cong(Bool, M.BridgeRes, c => M.bridge_redeem_vault(c, [rec1], locked1, tx_h, log_i, 1n+ap, False{}),
        Nat.is_le(1n+ap, locked1), True{}, h_bal1)))
  p1 = Equal.trans(Nat,
    M.bstate_locked(M.bres_state(M.bridge_redeem_found(M.unwrap_find([rec1], tx_h, log_i), [rec1], locked1, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}))),
    Nat.sub(locked1, 1n+ap),
    locked,
    Equal.cong(M.BridgeRes, Nat, r => M.bstate_locked(M.bres_state(r)),
      M.bridge_redeem_found(M.unwrap_find([rec1], tx_h, log_i), [rec1], locked1, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}),
      M.bridge_redeem_vault(True{}, [rec1], locked1, tx_h, log_i, 1n+ap, False{}), e_rd1),
    Arith.add_sub_cancel_r(locked, 1n+ap))
  # Over-vault redeem refused: locked < locked + (1+ap)
  +rec2 = {M.URec{tx_h, log_i, reg_h, locked1, False{}, False{}, False{}, 0n, 0n} : M.UnwrapRec}
  h_gt_pos = Equal.trans(Bool, Nat.is_gt(locked1, 0n), Nat.is_gt(1n+Nat.add(ap, locked), 0n), True{},
    Equal.cong(Nat, Bool, x => Nat.is_gt(x, 0n), locked1, 1n+Nat.add(ap, locked), Arith.add_comm(locked, 1n+ap)), {==})
  e_u2 = Equal.cong(Bool, M.BridgeRes,
    c => M.bridge_unwrap_check_amt(c, Nil{}, locked, tx_h, log_i, reg_h, locked1, False{}, 0n, 0n),
    Nat.is_gt(locked1, 0n), True{}, h_gt_pos)
  e_bs2 = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
    M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, locked1, False{}),
    M.BRes{M.BOk{}, 0n, M.BState{[rec2], locked}}, e_u2)
  e_f2 = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
    c => M.pick_maybe_unwrap(c, Some{rec2}, None{}),
    M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
  h_lt_over = Equal.trans(Bool,
    Nat.is_lt(locked, locked1),
    Nat.is_lt(locked, 1n+Nat.add(ap, locked)),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_lt(locked, x), locked1, 1n+Nat.add(ap, locked), Arith.add_comm(locked, 1n+ap)),
    Arith.nat_lt_add_r(locked, ap))
  e_bal_false = Arith.nat_le_false_of_lt(locked, locked1, h_lt_over)
  p2 = Equal.trans(Bool,
    M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, locked1, False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))),
    M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{[rec2], locked}, tx_h, log_i, Nat.add(reg_h, delay), delay))),
    False{},
    Equal.cong(M.BridgeState, Bool, s => M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, s, tx_h, log_i, Nat.add(reg_h, delay), delay))),
      M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, locked1, False{})), M.BState{[rec2], locked}, e_bs2),
    Equal.trans(Bool,
      M.bstatus_ok(M.bres_status(M.bridge_redeem_found(M.unwrap_find([rec2], tx_h, log_i), [rec2], locked, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}))),
      M.bstatus_ok(M.bres_status(M.bridge_redeem_vault(Nat.is_le(locked1, locked), [rec2], locked, tx_h, log_i, locked1, False{}))),
      False{},
      Equal.trans(Bool,
        M.bstatus_ok(M.bres_status(M.bridge_redeem_found(M.unwrap_find([rec2], tx_h, log_i), [rec2], locked, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}))),
        M.bstatus_ok(M.bres_status(M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, Nat.add(reg_h, delay)), [rec2], locked, tx_h, log_i, locked1, False{}, False{}))),
        M.bstatus_ok(M.bres_status(M.bridge_redeem_vault(Nat.is_le(locked1, locked), [rec2], locked, tx_h, log_i, locked1, False{}))),
        Equal.cong(Maybe<&2, M.UnwrapRec>, Bool, f => M.bstatus_ok(M.bres_status(M.bridge_redeem_found(f, [rec2], locked, tx_h, log_i, Nat.add(reg_h, delay), delay, 0n, 0n, True{}))),
          M.unwrap_find([rec2], tx_h, log_i), Some{rec2}, e_f2),
        Equal.cong(Bool, Bool, c => M.bstatus_ok(M.bres_status(M.bridge_redeem_check_delay(c, [rec2], locked, tx_h, log_i, locked1, False{}, False{}))),
          M.redeem_delay_ok(reg_h, delay, Nat.add(reg_h, delay)), True{}, e_del)),
      Equal.cong(Bool, Bool, c => M.bstatus_ok(M.bres_status(M.bridge_redeem_vault(c, [rec2], locked, tx_h, log_i, locked1, False{}))),
        Nat.is_le(locked1, locked), False{}, e_bal_false)))
  (p1, p2)

def bridge_wrap_unwrap_redeem_join(
  +owned: Bool, +amt: Nat, +ap: Nat, +fee_pct: Nat, +bp: Nat,
  +locked: Nat, +fees: Nat, +burned: Nat, +tx_h: Nat, +log_i: Nat, +reg_h: Nat, +delay: Nat,
  p12: {Nat.is_le(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), amt) == True{} : Bool} &
       {Nat.add(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_net(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat},
  p6: {Nat.add(M.wres_burn_delta(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_fee(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat},
  p1112: {M.bstate_locked(M.bres_state(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, 1n+ap, fee_pct, 1n+bp, M.WVault{locked, 0n, 0n})))}, tx_h, log_i, reg_h, 1n+ap, False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == locked : Nat} &
         {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, Nat.add(locked, 1n+ap), False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == False{} : Bool}
) -> {Nat.is_le(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), amt) == True{} : Bool} &
     {Nat.add(M.wres_fee(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_net(M.bridge_wrap(owned, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat} &
     {M.wvault_locked(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == locked : Nat} &
     {M.wvault_fees(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(fees, M.wres_fee(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
     {M.wvault_burned(M.wres_vault(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(burned, M.wres_burn_delta(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
     {Nat.add(M.wres_burn_delta(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})), M.wres_fee(M.bridge_wrap(True{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == amt : Nat} &
     {M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(locked, amt) : Nat} &
     {M.wvault_fees(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == Nat.add(fees, M.wres_fee(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) : Nat} &
     {M.wvault_burned(M.wres_vault(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned}))) == burned : Nat} &
     {M.wres_burn_delta(M.bridge_wrap(False{}, amt, fee_pct, 1n+bp, M.WVault{locked, fees, burned})) == 0n : Nat} &
     {M.bstate_locked(M.bres_state(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, M.wvault_locked(M.wres_vault(M.bridge_wrap(False{}, 1n+ap, fee_pct, 1n+bp, M.WVault{locked, 0n, 0n})))}, tx_h, log_i, reg_h, 1n+ap, False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == locked : Nat} &
     {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, Nat.add(locked, 1n+ap), False{})), tx_h, log_i, Nat.add(reg_h, delay), delay))) == False{} : Bool}:
  (p1, p2) = p12
  (p1, (p2, ({==}, ({==}, ({==}, (p6, ({==}, ({==}, ({==}, ({==}, p1112))))))))))

def Laws.bridge_wrap_unwrap_redeem_conservation(owned, amt, ap, fee_pct, bp, locked, fees, burned, tx_h, log_i, reg_h, delay, hfee):
  +fee = M.wrap_calc_fee(amt, fee_pct, 1n+bp)
  h_le = nat_mul_div_le_self(amt, fee_pct, bp, hfee)
  p6 = Equal.trans(Nat, Nat.add(Nat.sub(amt, fee), fee), Nat.add(fee, Nat.sub(amt, fee)), amt,
    Arith.add_comm(Nat.sub(amt, fee), fee), Arith.nat_le_add_sub(amt, fee, h_le))
  bridge_wrap_unwrap_redeem_join(owned, amt, ap, fee_pct, bp, locked, fees, burned, tx_h, log_i, reg_h, delay,
    wrap_fee_net_ok(owned, amt, fee_pct, bp, locked, fees, burned, hfee),
    p6,
    unowned_redeem_vault_ok(locked, ap, fee_pct, bp, tx_h, log_i, reg_h, delay))

# Law 4: unwrap_txhash_logindex_unique

def Laws.unwrap_txhash_logindex_unique(bs, tx_h, li1, li2, reg_h, ap, owned, hfresh1, hfresh2, hneq):
  match bs:
    case M.BState{+us, +locked}:
      +e_u1 = Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes,
        f => M.bridge_unwrap_check_dup(f, us, locked, tx_h, li1, reg_h, 1n+ap, owned, 0n, 0n),
        M.unwrap_find(us, tx_h, li1), None{}, hfresh1)
      p1 = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
        M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned),
        M.BRes{M.BOk{}, 0n, M.BState{M.URec{tx_h, li1, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n} <> us, locked}}, e_u1)
      +us1 = {M.URec{tx_h, li1, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n} <> us : List<&2, M.UnwrapRec>}
      +bs1_exact = {M.BState{us1, locked} : M.BridgeState}
      +e_bs1 = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
        M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned),
        M.BRes{M.BOk{}, 0n, bs1_exact}, e_u1)
      e_keq_same = Arith.bool_and_intro(Nat.is_eq(tx_h, tx_h), Nat.is_eq(li1, li1), Arith.nat_eq_refl(tx_h), Arith.nat_eq_refl(li1))
      e_find_dup = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
        c => M.pick_maybe_unwrap(c, Some{M.URec{tx_h, li1, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n}}, M.unwrap_find(us, tx_h, li1)),
        M.unwrap_key_eq(tx_h, li1, tx_h, li1), True{}, e_keq_same)
      p2 = Equal.trans(Bool,
        M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned)), tx_h, li1, reg_h, 1n+ap, owned))),
        M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, bs1_exact, tx_h, li1, reg_h, 1n+ap, owned))),
        False{},
        Equal.cong(M.BridgeState, Bool, s => M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, s, tx_h, li1, reg_h, 1n+ap, owned))),
          M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned)), bs1_exact, e_bs1),
        Equal.cong(Maybe<&2, M.UnwrapRec>, Bool, f => M.bstatus_ok(M.bres_status(M.bridge_unwrap_check_dup(f, us1, locked, tx_h, li1, reg_h, 1n+ap, owned, 0n, 0n))),
          M.unwrap_find(us1, tx_h, li1), Some{M.URec{tx_h, li1, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n}}, e_find_dup))
      e_keq_diff = Equal.trans(Bool,
        Bool.and(Nat.is_eq(tx_h, tx_h), Nat.is_eq(li1, li2)),
        Bool.and(Nat.is_eq(tx_h, tx_h), False{}),
        False{},
        Equal.cong(Bool, Bool, x => Bool.and(Nat.is_eq(tx_h, tx_h), x), Nat.is_eq(li1, li2), False{}, hneq),
        bool_and_false_r(Nat.is_eq(tx_h, tx_h)))
      e_find_diff = Equal.trans(Maybe<&2, M.UnwrapRec>,
        M.unwrap_find(us1, tx_h, li2),
        M.unwrap_find(us, tx_h, li2),
        None{},
        Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
          c => M.pick_maybe_unwrap(c, Some{M.URec{tx_h, li1, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n}}, M.unwrap_find(us, tx_h, li2)),
          M.unwrap_key_eq(tx_h, li1, tx_h, li2), False{}, e_keq_diff),
        hfresh2)
      p3 = Equal.trans(Bool,
        M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned)), tx_h, li2, reg_h, 1n+ap, owned))),
        M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, bs1_exact, tx_h, li2, reg_h, 1n+ap, owned))),
        True{},
        Equal.cong(M.BridgeState, Bool, s => M.bstatus_ok(M.bres_status(M.bridge_unwrap(True{}, s, tx_h, li2, reg_h, 1n+ap, owned))),
          M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, li1, reg_h, 1n+ap, owned)), bs1_exact, e_bs1),
        Equal.cong(Maybe<&2, M.UnwrapRec>, Bool, f => M.bstatus_ok(M.bres_status(M.bridge_unwrap_check_dup(f, us1, locked, tx_h, li2, reg_h, 1n+ap, owned, 0n, 0n))),
          M.unwrap_find(us1, tx_h, li2), None{}, e_find_diff))
      (p1, (p2, p3))

# Law 5: redeem_guard_and_once_only

def redeem_delay_unrevoked_ok(
  bs: M.BridgeState, +tx_h: Nat, +log_i: Nat, +reg_h: Nat, +ap: Nat, +owned: Bool,
  +delay: Nat, +h_early: Nat, +h_due: Nat,
  hfresh: {M.unwrap_find(M.bstate_unwraps(bs), tx_h, log_i) == None{} : Maybe<&2, M.UnwrapRec>},
  hearth: {Nat.is_lt(h_early, Nat.add(reg_h, delay)) == True{} : Bool},
  hdue: {Nat.is_le(Nat.add(reg_h, delay), h_due) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, bs, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i, h_early, delay))) == False{} : Bool} &
     {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, bs, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)), tx_h, log_i, h_due, delay))) == False{} : Bool}:
  match bs:
    case M.BState{+us, +locked}:
      +rec0 = {M.URec{tx_h, log_i, reg_h, 1n+ap, owned, False{}, False{}, 0n, 0n} : M.UnwrapRec}
      +us1 = {rec0 <> us : List<&2, M.UnwrapRec>}
      +bs1_exact = {M.BState{us1, locked} : M.BridgeState}
      e_u1 = Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes,
        f => M.bridge_unwrap_check_dup(f, us, locked, tx_h, log_i, reg_h, 1n+ap, owned, 0n, 0n),
        M.unwrap_find(us, tx_h, log_i), None{}, hfresh)
      +e_bs1 = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
        M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned),
        M.BRes{M.BOk{}, 0n, bs1_exact}, e_u1)
      +e_keq = Arith.bool_and_intro(Nat.is_eq(tx_h, tx_h), Nat.is_eq(log_i, log_i), Arith.nat_eq_refl(tx_h), Arith.nat_eq_refl(log_i))
      +e_find1 = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
        c => M.pick_maybe_unwrap(c, Some{rec0}, M.unwrap_find(us, tx_h, log_i)),
        M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
      e_del_false = Arith.nat_le_false_of_lt(h_early, Nat.add(reg_h, delay), hearth)
      p_early = Equal.trans(Bool,
        M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i, h_early, delay))),
        M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, bs1_exact, tx_h, log_i, h_early, delay))),
        False{},
        Equal.cong(M.BridgeState, Bool, s => M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, s, tx_h, log_i, h_early, delay))),
          M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), bs1_exact, e_bs1),
        Equal.trans(Bool,
          M.bstatus_ok(M.bres_status(M.bridge_redeem_found(M.unwrap_find(us1, tx_h, log_i), us1, locked, tx_h, log_i, h_early, delay, 0n, 0n, True{}))),
          M.bstatus_ok(M.bres_status(M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, h_early), us1, locked, tx_h, log_i, 1n+ap, owned, False{}))),
          False{},
          Equal.cong(Maybe<&2, M.UnwrapRec>, Bool, f => M.bstatus_ok(M.bres_status(M.bridge_redeem_found(f, us1, locked, tx_h, log_i, h_early, delay, 0n, 0n, True{}))),
            M.unwrap_find(us1, tx_h, log_i), Some{rec0}, e_find1),
          Equal.cong(Bool, Bool, c => M.bstatus_ok(M.bres_status(M.bridge_redeem_check_delay(c, us1, locked, tx_h, log_i, 1n+ap, owned, False{}))),
            M.redeem_delay_ok(reg_h, delay, h_early), False{}, e_del_false)))
      # Revoked case
      +rec_rev = {M.URec{tx_h, log_i, reg_h, 1n+ap, owned, False{}, True{}, 0n, 0n} : M.UnwrapRec}
      +us_rev = {rec_rev <> us : List<&2, M.UnwrapRec>}
      +bs_rev_exact = {M.BState{us_rev, locked} : M.BridgeState}
      e_set = Equal.cong(Bool, List<&2, M.UnwrapRec>,
        c => M.pick_unwrap_list(c, us_rev, rec0 <> M.unwrap_set_flags(us, tx_h, log_i, False{}, True{})),
        M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
      e_rev_st = Equal.trans(M.BridgeState,
        M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)),
        M.bres_state(M.bridge_revoke_unwrap(bs1_exact, tx_h, log_i)),
        bs_rev_exact,
        Equal.cong(M.BridgeState, M.BridgeState, s => M.bres_state(M.bridge_revoke_unwrap(s, tx_h, log_i)),
          M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), bs1_exact, e_bs1),
        Equal.trans(M.BridgeState,
          M.bres_state(M.bridge_revoke_step(M.unwrap_find(us1, tx_h, log_i), us1, locked, tx_h, log_i)),
          M.BState{M.unwrap_set_flags(us1, tx_h, log_i, False{}, True{}), locked},
          bs_rev_exact,
          Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeState, f => M.bres_state(M.bridge_revoke_step(f, us1, locked, tx_h, log_i)),
            M.unwrap_find(us1, tx_h, log_i), Some{rec0}, e_find1),
          Equal.cong(List<&2, M.UnwrapRec>, M.BridgeState, l => M.BState{l, locked},
            M.unwrap_set_flags(us1, tx_h, log_i, False{}, True{}), us_rev, e_set)))
      e_find_rev = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
        c => M.pick_maybe_unwrap(c, Some{rec_rev}, M.unwrap_find(us, tx_h, log_i)),
        M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
      p_rev = Equal.trans(Bool,
        M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)), tx_h, log_i, h_due, delay))),
        M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, bs_rev_exact, tx_h, log_i, h_due, delay))),
        False{},
        Equal.cong(M.BridgeState, Bool, s => M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, s, tx_h, log_i, h_due, delay))),
          M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, M.BState{us, locked}, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)), bs_rev_exact, e_rev_st),
        Equal.cong(Maybe<&2, M.UnwrapRec>, Bool, f => M.bstatus_ok(M.bres_status(M.bridge_redeem_found(f, us_rev, locked, tx_h, log_i, h_due, delay, 0n, 0n, True{}))),
          M.unwrap_find(us_rev, tx_h, log_i), Some{rec_rev}, e_find_rev))
      (p_early, p_rev)

def maybe_urec_set_flags(m: Maybe<&2, M.UnwrapRec>, nr: Bool, nv: Bool) -> Maybe<&2, M.UnwrapRec>:
  match m:
    case None{}:
      None{}
    case Some{M.URec{a, b, c, d, e, _, _, rz, ra}}:
      Some{M.URec{a, b, c, d, e, nr, nv, rz, ra}}

def maybe_urec_disc(m: Maybe<&2, M.UnwrapRec>) -> Type:
  match m:
    case None{}:
      Unit
    case Some{_}:
      Empty

def maybe_none_ne_some_urec(
  u: M.UnwrapRec, e: {None{} == Some{u} : Maybe<&2, M.UnwrapRec>}
) -> Empty:
  %e : maybe_urec_disc(_)
  Unit{}

def unwrap_find_set_flags_hit_step(
  eqk: Bool, +th: Nat, +li: Nat, +rh: Nat, +amt: Nat, +ow: Bool, red: Bool, rev: Bool, +rz: Nat, +ra: Nat,
  +rest: List<&2, M.UnwrapRec>, +tx_h: Nat, +log_i: Nat, +nr: Bool, +nv: Bool,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  heq: {M.unwrap_key_eq(th, li, tx_h, log_i) == eqk : Bool},
  hfound: {M.pick_maybe_unwrap(eqk, Some{M.URec{th, li, rh, amt, ow, red, rev, rz, ra}}, M.unwrap_find(rest, tx_h, log_i)) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  ih: ({M.unwrap_find(rest, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>}) ->
      {M.unwrap_find(M.unwrap_set_flags(rest, tx_h, log_i, nr, nv), tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>}
) -> {M.unwrap_find(M.pick_unwrap_list(eqk, M.URec{th, li, rh, amt, ow, nr, nv, rz, ra} <> rest, M.URec{th, li, rh, amt, ow, red, rev, rz, ra} <> M.unwrap_set_flags(rest, tx_h, log_i, nr, nv)), tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>}:
  match eqk:
    case True{}:
      %Equal.sym(Bool, M.unwrap_key_eq(th, li, tx_h, log_i), True{}, heq) : {M.pick_maybe_unwrap(_, Some{M.URec{th, li, rh, amt, ow, nr, nv, rz, ra}}, M.unwrap_find(rest, tx_h, log_i)) == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>}
      Equal.cong(Maybe<&2, M.UnwrapRec>, Maybe<&2, M.UnwrapRec>,
        m => maybe_urec_set_flags(m, nr, nv),
        Some{M.URec{th, li, rh, amt, ow, red, rev, rz, ra}}, Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}}, hfound)
    case False{}:
      %Equal.sym(Bool, M.unwrap_key_eq(th, li, tx_h, log_i), False{}, heq) : {M.pick_maybe_unwrap(_, Some{M.URec{th, li, rh, amt, ow, red, rev, rz, ra}}, M.unwrap_find(M.unwrap_set_flags(rest, tx_h, log_i, nr, nv), tx_h, log_i)) == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>}
      ih(hfound)

def unwrap_find_set_flags_exact(
  us: List<&2, M.UnwrapRec>, +tx_h: Nat, +log_i: Nat, +nr: Bool, +nv: Bool,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>}
) -> {M.unwrap_find(M.unwrap_set_flags(us, tx_h, log_i, nr, nv), tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>}:
  match us:
    case Nil{}:
      Arith.absurd({None{} == Some{M.URec{oth, oli, orh, oamt, oow, nr, nv, orz, ora}} : Maybe<&2, M.UnwrapRec>},
        maybe_none_ne_some_urec(M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}, hfound))
    case M.URec{+th, +li, +rh, +amt, +ow, red, rev, +rz, +ra} <> +rest:
      unwrap_find_set_flags_hit_step(M.unwrap_key_eq(th, li, tx_h, log_i), th, li, rh, amt, ow, red, rev, rz, ra, rest, tx_h, log_i, nr, nv,
        oth, oli, orh, oamt, oow, ored, orev, orz, ora, {==}, hfound,
        hf => unwrap_find_set_flags_exact(rest, tx_h, log_i, nr, nv, oth, oli, orh, oamt, oow, ored, orev, orz, ora, hf))

def redeem_once_after_set(
  +us: List<&2, M.UnwrapRec>, +new_locked: Nat, +tx_h: Nat, +log_i: Nat, +h2: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{M.unwrap_set_flags(us, tx_h, log_i, True{}, orev), new_locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.BState{M.unwrap_set_flags(us, tx_h, log_i, True{}, orev), new_locked}, tx_h, log_i, h2, d2)) == 0n : Nat}:
  +us1 = M.unwrap_set_flags(us, tx_h, log_i, True{}, orev)
  e_f = unwrap_find_set_flags_exact(us, tx_h, log_i, True{}, orev, oth, oli, orh, oamt, oow, ored, orev, orz, ora, hfound)
  +e_r2 = Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes,
    f => M.bridge_redeem_found(f, us1, new_locked, tx_h, log_i, h2, d2, 0n, 0n, True{}),
    M.unwrap_find(us1, tx_h, log_i), Some{M.URec{oth, oli, orh, oamt, oow, True{}, orev, orz, ora}}, e_f)
  p1 = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
    M.bridge_redeem(True{}, M.BState{us1, new_locked}, tx_h, log_i, h2, d2),
    M.BRes{M.BErrAlreadyRedeemed{}, 0n, M.BState{us1, new_locked}}, e_r2)
  p2 = Equal.cong(M.BridgeRes, Nat, M.bres_paid,
    M.bridge_redeem(True{}, M.BState{us1, new_locked}, tx_h, log_i, h2, d2),
    M.BRes{M.BErrAlreadyRedeemed{}, 0n, M.BState{us1, new_locked}}, e_r2)
  (p1, p2)

def redeem_once_vault(
  has_bal: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h2: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, False{}, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_vault(has_bal, us, locked, tx_h, log_i, oamt, orev))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_vault(has_bal, us, locked, tx_h, log_i, oamt, orev)), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_vault(has_bal, us, locked, tx_h, log_i, oamt, orev)), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match has_bal:
    case False{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case True{}:
      redeem_once_after_set(us, Nat.sub(locked, oamt), tx_h, log_i, h2, d2, oth, oli, orh, oamt, False{}, ored, orev, orz, ora, hfound)

def redeem_once_payout(
  owned: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h2: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, owned, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_payout(owned, us, locked, tx_h, log_i, oamt, orev))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_payout(owned, us, locked, tx_h, log_i, oamt, orev)), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_payout(owned, us, locked, tx_h, log_i, oamt, orev)), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match owned:
    case True{}:
      redeem_once_after_set(us, locked, tx_h, log_i, h2, d2, oth, oli, orh, oamt, True{}, ored, orev, orz, ora, hfound)
    case False{}:
      redeem_once_vault(Nat.is_le(oamt, locked), us, locked, tx_h, log_i, h2, d2, oth, oli, orh, oamt, ored, orev, orz, ora, hfound, hok)

def redeem_once_delay(
  delay_ok: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h2: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_check_delay(delay_ok, us, locked, tx_h, log_i, oamt, oow, orev))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_delay(delay_ok, us, locked, tx_h, log_i, oamt, oow, orev)), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_delay(delay_ok, us, locked, tx_h, log_i, oamt, oow, orev)), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match delay_ok:
    case False{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case True{}:
      redeem_once_payout(oow, us, locked, tx_h, log_i, h2, d2, oth, oli, orh, oamt, ored, orev, orz, ora, hfound, hok)

def redeem_once_pair(
  pair_ok: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h1: Nat, +h2: Nat, +d1: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_check_pair(pair_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, h1, d1))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_pair(pair_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, h1, d1)), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_pair(pair_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, h1, d1)), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match pair_ok:
    case False{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case True{}:
      redeem_once_delay(M.redeem_delay_ok(orh, d1, h1), us, locked, tx_h, log_i, h2, d2, oth, oli, orh, oamt, oow, ored, orev, orz, ora, hfound, hok)

def redeem_once_rev(
  unrev_ok: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h1: Nat, +h2: Nat, +d1: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +ored: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, ored, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_check_rev(unrev_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{}))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_rev(unrev_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_rev(unrev_ok, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match unrev_ok:
    case False{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case True{}:
      redeem_once_pair(M.bridge_redeem_pair_check(orz, ora, 0n, 0n, True{}), us, locked, tx_h, log_i, h1, h2, d1, d2, oth, oli, orh, oamt, oow, ored, orev, orz, ora, hfound, hok)

def redeem_once_red(
  red: Bool, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h1: Nat, +h2: Nat, +d1: Nat, +d2: Nat,
  +oth: Nat, +oli: Nat, +orh: Nat, +oamt: Nat, +oow: Bool, +orev: Bool, +orz: Nat, +ora: Nat,
  hfound: {M.unwrap_find(us, tx_h, log_i) == Some{M.URec{oth, oli, orh, oamt, oow, red, orev, orz, ora}} : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_check_red(red, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{}))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_red(red, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_check_red(red, us, locked, tx_h, log_i, orh, oamt, oow, orev, orz, ora, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match red:
    case True{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case False{}:
      redeem_once_rev(M.redeem_unrevoked_ok(orev), us, locked, tx_h, log_i, h1, h2, d1, d2, oth, oli, orh, oamt, oow, False{}, orev, orz, ora, hfound, hok)

def redeem_once_go(
  found: Maybe<&2, M.UnwrapRec>, +us: List<&2, M.UnwrapRec>, +locked: Nat, +tx_h: Nat, +log_i: Nat, +h1: Nat, +h2: Nat, +d1: Nat, +d2: Nat,
  ef: {M.unwrap_find(us, tx_h, log_i) == found : Maybe<&2, M.UnwrapRec>},
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem_found(found, us, locked, tx_h, log_i, h1, d1, 0n, 0n, True{}))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_found(found, us, locked, tx_h, log_i, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem_found(found, us, locked, tx_h, log_i, h1, d1, 0n, 0n, True{})), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match found:
    case None{}:
      Arith.absurd(
        {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2))) == False{} : Bool} &
        {M.bres_paid(M.bridge_redeem(True{}, M.BState{us, locked}, tx_h, log_i, h2, d2)) == 0n : Nat},
        Arith.bool_false_ne_true(hok))
    case Some{M.URec{+th, +li, +rh, +amt, +ow, +red, +rev, +rz, +ra}}:
      redeem_once_red(red, us, locked, tx_h, log_i, h1, h2, d1, d2, th, li, rh, amt, ow, rev, rz, ra, ef, hok)

def redeem_once_only_ok(
  bs: M.BridgeState, +tx_h: Nat, +log_i: Nat, +h1: Nat, +h2: Nat, +d1: Nat, +d2: Nat,
  hok: {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, bs, tx_h, log_i, h1, d1))) == True{} : Bool}
) -> {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2))) == False{} : Bool} &
     {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2)) == 0n : Nat}:
  match bs:
    case M.BState{+us, +locked}:
      redeem_once_go(M.unwrap_find(us, tx_h, log_i), us, locked, tx_h, log_i, h1, h2, d1, d2, {==}, hok)

def redeem_guard_join(
  -A: Type, -B: Type, -C: Type,
  p12: A & B, p34: C
) -> A & B & C:
  (p1, p2) = p12
  (p1, (p2, p34))

def Laws.redeem_guard_and_once_only(bs_fresh, bs_red, tx_h, log_i, reg_h, ap, owned, delay, h_early, h_due, h1, h2, d1, d2, hfresh, hearth, hdue, hok):
  redeem_guard_join(
    {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_unwrap(True{}, bs_fresh, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i, h_early, delay))) == False{} : Bool},
    {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_revoke_unwrap(M.bres_state(M.bridge_unwrap(True{}, bs_fresh, tx_h, log_i, reg_h, 1n+ap, owned)), tx_h, log_i)), tx_h, log_i, h_due, delay))) == False{} : Bool},
    {M.bstatus_ok(M.bres_status(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs_red, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2))) == False{} : Bool} &
    {M.bres_paid(M.bridge_redeem(True{}, M.bres_state(M.bridge_redeem(True{}, bs_red, tx_h, log_i, h1, d1)), tx_h, log_i, h2, d2)) == 0n : Nat},
    redeem_delay_unrevoked_ok(bs_fresh, tx_h, log_i, reg_h, ap, owned, delay, h_early, h_due, hfresh, hearth, hdue),
    redeem_once_only_ok(bs_red, tx_h, log_i, h1, h2, d1, d2, hok))

# Law 6: bridge_redeem_requires_pair_match_and_redeemable

def bridge_redeem_pair_rejected_res(
  +tx_h: Nat, +log_i: Nat, +reg_h: Nat, +ap: Nat, +delay: Nat, +locked: Nat,
  +req_zts: Nat, +req_addr: Nat, +pz: Nat, +pa: Nat, +pred: Bool,
  hcheck_false: {M.bridge_redeem_pair_check(req_zts, req_addr, pz, pa, pred) == False{} : Bool}
) -> {M.bridge_redeem_with_pair(True{}, M.bres_state(M.bridge_unwrap_pair(True{}, M.BState{Nil{}, locked}, tx_h, log_i, reg_h, 1n+ap, False{}, req_zts, req_addr)), tx_h, log_i, Nat.add(reg_h, delay), delay, pz, pa, pred)
      == M.BRes{M.BErrPairRejected{}, 0n, M.BState{[M.URec{tx_h, log_i, reg_h, 1n+ap, False{}, False{}, False{}, req_zts, req_addr}], locked}} : M.BridgeRes}:
  +rec = {M.URec{tx_h, log_i, reg_h, 1n+ap, False{}, False{}, False{}, req_zts, req_addr} : M.UnwrapRec}
  +e_keq = Arith.bool_and_intro(Nat.is_eq(tx_h, tx_h), Nat.is_eq(log_i, log_i), Arith.nat_eq_refl(tx_h), Arith.nat_eq_refl(log_i))
  e_find = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
    c => M.pick_maybe_unwrap(c, Some{rec}, None{}),
    M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
  Equal.trans(M.BridgeRes,
    M.bridge_redeem_found(M.unwrap_find([rec], tx_h, log_i), [rec], locked, tx_h, log_i, Nat.add(reg_h, delay), delay, pz, pa, pred),
    M.bridge_redeem_check_pair(M.bridge_redeem_pair_check(req_zts, req_addr, pz, pa, pred), [rec], locked, tx_h, log_i, reg_h, 1n+ap, False{}, False{}, Nat.add(reg_h, delay), delay),
    M.BRes{M.BErrPairRejected{}, 0n, M.BState{[rec], locked}},
    Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes,
      f => M.bridge_redeem_found(f, [rec], locked, tx_h, log_i, Nat.add(reg_h, delay), delay, pz, pa, pred),
      M.unwrap_find([rec], tx_h, log_i), Some{rec}, e_find),
    Equal.cong(Bool, M.BridgeRes,
      c => M.bridge_redeem_check_pair(c, [rec], locked, tx_h, log_i, reg_h, 1n+ap, False{}, False{}, Nat.add(reg_h, delay), delay),
      M.bridge_redeem_pair_check(req_zts, req_addr, pz, pa, pred), False{}, hcheck_false))

def Laws.bridge_redeem_requires_pair_match_and_redeemable(tx_h, log_i, reg_h, ap, delay, locked, req_zts, req_addr, pair_zts, pair_addr, redeemable, other_zts, other_addr, hz_neq, ha_neq, hvault):
  +rec = {M.URec{tx_h, log_i, reg_h, 1n+ap, False{}, False{}, False{}, req_zts, req_addr} : M.UnwrapRec}
  +bs_reg = {M.BState{[rec], locked} : M.BridgeState}
  +h_due = Nat.add(reg_h, delay)
  +e_keq = Arith.bool_and_intro(Nat.is_eq(tx_h, tx_h), Nat.is_eq(log_i, log_i), Arith.nat_eq_refl(tx_h), Arith.nat_eq_refl(log_i))
  +e_find = Equal.cong(Bool, Maybe<&2, M.UnwrapRec>,
    c => M.pick_maybe_unwrap(c, Some{rec}, None{}),
    M.unwrap_key_eq(tx_h, log_i, tx_h, log_i), True{}, e_keq)
  +ez = Arith.nat_eq_refl(req_zts)
  +ea = Arith.nat_eq_refl(req_addr)
  +e_match = Arith.bool_and_intro(Nat.is_eq(req_zts, req_zts), Nat.is_eq(req_addr, req_addr), ez, ea)
  +e_chk_ok = Arith.bool_and_intro(M.bridge_redeem_pair_match(req_zts, req_addr, req_zts, req_addr), True{}, e_match, {==})
  +e_del_ok = Arith.nat_le_refl(h_due)
  +e_rd_ok = Equal.trans(M.BridgeRes,
    M.bridge_redeem_found(M.unwrap_find([rec], tx_h, log_i), [rec], locked, tx_h, log_i, h_due, delay, req_zts, req_addr, True{}),
    M.bridge_redeem_check_pair(M.bridge_redeem_pair_check(req_zts, req_addr, req_zts, req_addr, True{}), [rec], locked, tx_h, log_i, reg_h, 1n+ap, False{}, False{}, h_due, delay),
    M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}),
    Equal.cong(Maybe<&2, M.UnwrapRec>, M.BridgeRes,
      f => M.bridge_redeem_found(f, [rec], locked, tx_h, log_i, h_due, delay, req_zts, req_addr, True{}),
      M.unwrap_find([rec], tx_h, log_i), Some{rec}, e_find),
    Equal.trans(M.BridgeRes,
      M.bridge_redeem_check_pair(M.bridge_redeem_pair_check(req_zts, req_addr, req_zts, req_addr, True{}), [rec], locked, tx_h, log_i, reg_h, 1n+ap, False{}, False{}, h_due, delay),
      M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, h_due), [rec], locked, tx_h, log_i, 1n+ap, False{}, False{}),
      M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}),
      Equal.cong(Bool, M.BridgeRes,
        c => M.bridge_redeem_check_pair(c, [rec], locked, tx_h, log_i, reg_h, 1n+ap, False{}, False{}, h_due, delay),
        M.bridge_redeem_pair_check(req_zts, req_addr, req_zts, req_addr, True{}), True{}, e_chk_ok),
      Equal.trans(M.BridgeRes,
        M.bridge_redeem_check_delay(M.redeem_delay_ok(reg_h, delay, h_due), [rec], locked, tx_h, log_i, 1n+ap, False{}, False{}),
        M.bridge_redeem_vault(Nat.is_le(1n+ap, locked), [rec], locked, tx_h, log_i, 1n+ap, False{}),
        M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}),
        Equal.cong(Bool, M.BridgeRes,
          c => M.bridge_redeem_check_delay(c, [rec], locked, tx_h, log_i, 1n+ap, False{}, False{}),
          M.redeem_delay_ok(reg_h, delay, h_due), True{}, e_del_ok),
        Equal.cong(Bool, M.BridgeRes,
          c => M.bridge_redeem_vault(c, [rec], locked, tx_h, log_i, 1n+ap, False{}),
          Nat.is_le(1n+ap, locked), True{}, hvault))))
  p_ok_st = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, True{}),
    M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}), e_rd_ok)
  p_ok_paid = Equal.cong(M.BridgeRes, Nat, M.bres_paid,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, True{}),
    M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}), e_rd_ok)
  p_ok_vault = Equal.cong(M.BridgeRes, Nat, r => M.bstate_locked(M.bres_state(r)),
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, True{}),
    M.bridge_redeem_vault(True{}, [rec], locked, tx_h, log_i, 1n+ap, False{}), e_rd_ok)
  # Address changed after unwrap:
  e_m_addr = Equal.trans(Bool,
    Bool.and(Nat.is_eq(req_zts, req_zts), Nat.is_eq(req_addr, other_addr)),
    Bool.and(Nat.is_eq(req_zts, req_zts), False{}),
    False{},
    Equal.cong(Bool, Bool, x => Bool.and(Nat.is_eq(req_zts, req_zts), x), Nat.is_eq(req_addr, other_addr), False{}, ha_neq),
    bool_and_false_r(Nat.is_eq(req_zts, req_zts)))
  e_chk_addr = Equal.cong(Bool, Bool, x => Bool.and(x, True{}), M.bridge_redeem_pair_match(req_zts, req_addr, req_zts, other_addr), False{}, e_m_addr)
  +e_r_addr = bridge_redeem_pair_rejected_res(tx_h, log_i, reg_h, ap, delay, locked, req_zts, req_addr, req_zts, other_addr, True{}, e_chk_addr)
  p_addr_st = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, other_addr, True{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_addr)
  p_addr_paid = Equal.cong(M.BridgeRes, Nat, M.bres_paid,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, other_addr, True{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_addr)
  p_addr_bs = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, other_addr, True{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_addr)
  # TokenStandard mismatch:
  e_m_zts = Equal.cong(Bool, Bool, x => Bool.and(x, Nat.is_eq(req_addr, req_addr)), Nat.is_eq(req_zts, other_zts), False{}, hz_neq)
  e_chk_zts = Equal.cong(Bool, Bool, x => Bool.and(x, True{}), M.bridge_redeem_pair_match(req_zts, req_addr, other_zts, req_addr), False{}, e_m_zts)
  +e_r_zts = bridge_redeem_pair_rejected_res(tx_h, log_i, reg_h, ap, delay, locked, req_zts, req_addr, other_zts, req_addr, True{}, e_chk_zts)
  p_zts_st = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, other_zts, req_addr, True{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_zts)
  p_zts_bs = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, other_zts, req_addr, True{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_zts)
  # Disabled redemption:
  e_chk_unred = bool_and_false_r(M.bridge_redeem_pair_match(req_zts, req_addr, req_zts, req_addr))
  +e_r_unred = bridge_redeem_pair_rejected_res(tx_h, log_i, reg_h, ap, delay, locked, req_zts, req_addr, req_zts, req_addr, False{}, e_chk_unred)
  p_unred_st = Equal.cong(M.BridgeRes, Bool, r => M.bstatus_ok(M.bres_status(r)),
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, False{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_unred)
  p_unred_paid = Equal.cong(M.BridgeRes, Nat, M.bres_paid,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, False{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_unred)
  p_unred_bs = Equal.cong(M.BridgeRes, M.BridgeState, M.bres_state,
    M.bridge_redeem_with_pair(True{}, bs_reg, tx_h, log_i, h_due, delay, req_zts, req_addr, False{}),
    M.BRes{M.BErrPairRejected{}, 0n, bs_reg}, e_r_unred)
  ({==}, (p_ok_st, (p_ok_paid, (p_ok_vault, (p_addr_st, (p_addr_paid, (p_addr_bs, (p_zts_st, (p_zts_bs, (p_unred_st, (p_unred_paid, p_unred_bs)))))))))))

# Law 7: halt_blocks_actions_including_unhalt_cooldown

def Laws.halt_blocks_actions_including_unhalt_cooldown(init, ng, ua, ud, h_cool, h_after, orch, bs, tx_h, log_i, amt, hcool, hafter, hng):
  +p1 = Equal.trans(Bool,
    Bool.and(init, Bool.and(Nat.is_le(5n, ng), False{})),
    Bool.and(init, False{}),
    False{},
    Equal.cong(Bool, Bool, x => Bool.and(init, x), Bool.and(Nat.is_le(5n, ng), False{}), False{}, bool_and_false_r(Nat.is_le(5n, ng))),
    bool_and_false_r(init))
  e_cool = Arith.nat_lt_false_of_le(Nat.add(ua, ud), h_cool, hcool)
  e_cool_and = Equal.cong(Bool, Bool, x => Bool.and(x, orch), Nat.is_lt(Nat.add(ua, ud), h_cool), False{}, e_cool)
  p2 = Equal.trans(Bool,
    M.bridge_can_perform_action(init, ng, False{}, ua, ud, h_cool, orch),
    Bool.and(init, Bool.and(Nat.is_le(5n, ng), False{})),
    False{},
    Equal.cong(Bool, Bool, x => Bool.and(init, Bool.and(Nat.is_le(5n, ng), x)), Bool.and(Nat.is_lt(Nat.add(ua, ud), h_cool), orch), False{}, e_cool_and),
    p1)
  p3 = Arith.bool_and_intro(Nat.is_le(5n, ng), Bool.and(Nat.is_lt(Nat.add(ua, ud), h_after), True{}), hng,
    Arith.bool_and_intro(Nat.is_lt(Nat.add(ua, ud), h_after), True{}, hafter, {==}))
  (p1, (p2, (p3, ({==}, {==}))))

# Law 8: bridge_can_perform_action_requires_min_guardians

def Laws.bridge_can_perform_action_requires_min_guardians(ng, ua, ud, fh, hlt):
  e_ng = Arith.nat_le_false_of_lt(ng, 5n, hlt)
  p1 = Equal.cong(Bool, Bool, x => Bool.and(x, Bool.and(M.unhalt_cooldown_passed(ua, ud, fh), True{})), Nat.is_le(5n, ng), False{}, e_ng)
  p3 = bool_and_false_r(M.unhalt_cooldown_passed(ua, ud, fh))
  (p1, ({==}, p3))

# Law 9: time_challenge_spec

def Laws.time_challenge_spec(hp, h2p, start_h, delay, h_not_due, h_due, fh, hnd, hd, hneq):
  +e_eq = Arith.nat_eq_refl(1n+hp)
  e_nd = Arith.nat_lt_false_of_le(Nat.add(start_h, delay), h_not_due, hnd)
  +e_r_nd = Equal.trans(M.TCRes,
    M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due),
    M.time_challenge_check_due(M.time_challenge_due(start_h, delay, h_not_due), 1n+hp, start_h),
    M.TCOk{M.TCNotDue{}, M.CState{1n+hp, start_h}},
    Equal.cong(Bool, M.TCRes, c => M.time_challenge_match(c, 1n+hp, start_h, 1n+hp, delay, h_not_due), Nat.is_eq(1n+hp, 1n+hp), True{}, e_eq),
    Equal.cong(Bool, M.TCRes, c => M.time_challenge_check_due(c, 1n+hp, start_h), M.time_challenge_due(start_h, delay, h_not_due), False{}, e_nd))
  e_st_nd = Equal.cong(M.TCRes, M.ChallengeState, M.tcres_state,
    M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due),
    M.TCOk{M.TCNotDue{}, M.CState{1n+hp, start_h}}, e_r_nd)
  p2 = Equal.cong(M.TCRes, M.TCStatus, M.tcres_status,
    M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due),
    M.TCOk{M.TCNotDue{}, M.CState{1n+hp, start_h}}, e_r_nd)
  e_r_exec_base = Equal.trans(M.TCRes,
    M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_due),
    M.time_challenge_check_due(M.time_challenge_due(start_h, delay, h_due), 1n+hp, start_h),
    M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}},
    Equal.cong(Bool, M.TCRes, c => M.time_challenge_match(c, 1n+hp, start_h, 1n+hp, delay, h_due), Nat.is_eq(1n+hp, 1n+hp), True{}, e_eq),
    Equal.cong(Bool, M.TCRes, c => M.time_challenge_check_due(c, 1n+hp, start_h), M.time_challenge_due(start_h, delay, h_due), True{}, hd))
  +e_r_exec = Equal.trans(M.TCRes,
    M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due),
    M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_due),
    M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}},
    Equal.cong(M.ChallengeState, M.TCRes, s => M.time_challenge_step(s, 1n+hp, delay, h_due),
      M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), M.CState{1n+hp, start_h}, e_st_nd),
    e_r_exec_base)
  p3 = Equal.cong(M.TCRes, M.TCStatus, M.tcres_status,
    M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due),
    M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}}, e_r_exec)
  +e_st_exec = Equal.cong(M.TCRes, M.ChallengeState, M.tcres_state,
    M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due),
    M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}}, e_r_exec)
  p4 = Equal.cong(M.ChallengeState, Nat, M.cstate_hash,
    M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due)),
    M.CState{0n, start_h}, e_st_exec)
  p5 = Equal.cong(M.ChallengeState, M.TCStatus, s => M.tcres_status(M.time_challenge_step(s, 1n+hp, delay, 1n+h_due)),
    M.tcres_state(M.time_challenge_step(M.tcres_state(M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+hp, delay, h_not_due)), 1n+hp, delay, h_due)),
    M.CState{0n, start_h}, e_st_exec)
  +e_r_chg = Equal.cong(Bool, M.TCRes,
    c => M.time_challenge_match(c, 1n+hp, start_h, 1n+h2p, delay, fh),
    Nat.is_eq(1n+hp, 1n+h2p), False{}, hneq)
  p6 = Equal.cong(M.TCRes, M.TCStatus, M.tcres_status, M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh), M.TCOk{M.TCStarted{}, M.CState{1n+h2p, fh}}, e_r_chg)
  p7 = Equal.cong(M.TCRes, Nat, r => M.cstate_hash(M.tcres_state(r)), M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh), M.TCOk{M.TCStarted{}, M.CState{1n+h2p, fh}}, e_r_chg)
  p8 = Equal.cong(M.TCRes, Nat, r => M.cstate_start(M.tcres_state(r)), M.time_challenge_step(M.CState{1n+hp, start_h}, 1n+h2p, delay, fh), M.TCOk{M.TCStarted{}, M.CState{1n+h2p, fh}}, e_r_chg)
  ({==}, (p2, (p3, (p4, (p5, (p6, (p7, p8)))))))

# Law 10: time_challenge_comparison_overflow_safe

def tc_not_due_safe_gt_go(
  c: Bool, +fh: Nat, +start_h: Nat, +delay: Nat,
  h_st_le_fh: {Nat.is_le(start_h, fh) == True{} : Bool},
  ec: {Nat.is_le(Nat.sub(fh, start_h), delay) == c : Bool}
) -> {c == Nat.is_le(fh, Nat.add(start_h, delay)) : Bool}:
  match c:
    case True{}:
      h_add = Arith.nat_add_le_compat_l(start_h, Nat.sub(fh, start_h), delay, ec)
      h_le = Equal.trans(Bool,
        Nat.is_le(fh, Nat.add(start_h, delay)),
        Nat.is_le(Nat.add(start_h, Nat.sub(fh, start_h)), Nat.add(start_h, delay)),
        True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.add(start_h, delay)), fh, Nat.add(start_h, Nat.sub(fh, start_h)),
          Equal.sym(Nat, Nat.add(start_h, Nat.sub(fh, start_h)), fh, Arith.nat_le_add_sub(fh, start_h, h_st_le_fh))),
        h_add)
      Equal.sym(Bool, Nat.is_le(fh, Nat.add(start_h, delay)), True{}, h_le)
    case False{}:
      h_dl_lt = Arith.nat_le_false_implies_lt(Nat.sub(fh, start_h), delay, ec)
      h_add_lt = Arith.nat_add_lt_compat_l(start_h, delay, Nat.sub(fh, start_h), h_dl_lt)
      h_lt = Equal.trans(Bool,
        Nat.is_lt(Nat.add(start_h, delay), fh),
        Nat.is_lt(Nat.add(start_h, delay), Nat.add(start_h, Nat.sub(fh, start_h))),
        True{},
        Equal.cong(Nat, Bool, x => Nat.is_lt(Nat.add(start_h, delay), x), fh, Nat.add(start_h, Nat.sub(fh, start_h)),
          Equal.sym(Nat, Nat.add(start_h, Nat.sub(fh, start_h)), fh, Arith.nat_le_add_sub(fh, start_h, h_st_le_fh))),
        h_add_lt)
      Equal.sym(Bool, Nat.is_le(fh, Nat.add(start_h, delay)), False{},
        Arith.nat_le_false_of_lt(Nat.add(start_h, delay), fh, h_lt))

def tc_not_due_safe_go(
  b: Bool, +fh: Nat, +start_h: Nat, +delay: Nat,
  eb: {Nat.is_le(fh, start_h) == b : Bool}
) -> {Bool.or(b, Nat.is_le(Nat.sub(fh, start_h), delay)) == Nat.is_le(fh, Nat.add(start_h, delay)) : Bool}:
  match b:
    case True{}:
      h_le = Arith.nat_le_trans(fh, start_h, Nat.add(start_h, delay), eb, Arith.nat_le_add_r(start_h, delay))
      Equal.sym(Bool, Nat.is_le(fh, Nat.add(start_h, delay)), True{}, h_le)
    case False{}:
      h_st_le_fh = Arith.nat_lt_implies_le(start_h, fh, Arith.nat_le_false_implies_lt(fh, start_h, eb))
      tc_not_due_safe_gt_go(Nat.is_le(Nat.sub(fh, start_h), delay), fh, start_h, delay, h_st_le_fh, {==})

def Laws.time_challenge_comparison_overflow_safe(mw, hp, fh, start_h, delay, h_due, fh_w, sh_w, dl_w, hsh_lt, hdl_lt, hwrap, hge, hdiff, hdue):
  p1 = tc_not_due_safe_go(Nat.is_le(fh, start_h), fh, start_h, delay, {==})
  +mod_w = {1n+mw : Nat}
  +sum_w = Nat.add(sh_w, dl_w)
  +r = Nat.sub(sum_w, mod_w)
  +e_decomp = Arith.nat_le_add_sub(sum_w, mod_w, hwrap)
  h_sum_lt = Arith.nat_add_lt_compat_l(sh_w, dl_w, mod_w, hdl_lt)
  h_mr_lt_ms = Equal.trans(Bool,
    Nat.is_lt(Nat.add(mod_w, r), Nat.add(mod_w, sh_w)),
    Nat.is_lt(sum_w, Nat.add(sh_w, mod_w)),
    True{},
    Equal.trans(Bool,
      Nat.is_lt(Nat.add(mod_w, r), Nat.add(mod_w, sh_w)),
      Nat.is_lt(sum_w, Nat.add(mod_w, sh_w)),
      Nat.is_lt(sum_w, Nat.add(sh_w, mod_w)),
      Equal.cong(Nat, Bool, x => Nat.is_lt(x, Nat.add(mod_w, sh_w)), Nat.add(mod_w, r), sum_w, e_decomp),
      Equal.cong(Nat, Bool, x => Nat.is_lt(sum_w, x), Nat.add(mod_w, sh_w), Nat.add(sh_w, mod_w), Arith.add_comm(mod_w, sh_w))),
    h_sum_lt)
  +h_r_lt_sh = nat_add_lt_cancel_l(mod_w, r, sh_w, h_mr_lt_ms)
  h_r_lt_mod = Arith.nat_lt_trans_le(r, sh_w, mod_w, h_r_lt_sh, Arith.nat_lt_implies_le(sh_w, mod_w, hsh_lt))
  e_mul1 = Arith.add_zero_r(mod_w)
  e_sum_to_mul = Equal.trans(Nat,
    sum_w,
    Nat.add(mod_w, r),
    Nat.add(Nat.mul(1n, mod_w), r),
    Equal.sym(Nat, Nat.add(mod_w, r), sum_w, e_decomp),
    Equal.cong(Nat, Nat, x => Nat.add(x, r), mod_w, Nat.mul(1n, mod_w), Equal.sym(Nat, Nat.mul(1n, mod_w), mod_w, e_mul1)))
  e_mod_eq = Equal.trans(Nat,
    Nat.mod(sum_w, mod_w),
    Nat.mod(Nat.add(Nat.mul(1n, mod_w), r), mod_w),
    r,
    Equal.cong(Nat, Nat, x => Nat.mod(x, mod_w), sum_w, Nat.add(Nat.mul(1n, mod_w), r), e_sum_to_mul),
    Arith.mod_add_mul(1n, r, mw, h_r_lt_mod))
  h_r_lt_fh = Arith.nat_lt_trans_le(r, sh_w, fh_w, h_r_lt_sh, hge)
  +p2 = Equal.trans(Bool,
    Nat.is_lt(Nat.mod(sum_w, mod_w), fh_w),
    Nat.is_lt(r, fh_w),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_lt(x, fh_w), Nat.mod(sum_w, mod_w), r, e_mod_eq),
    h_r_lt_fh)
  p3 = Arith.nat_le_false_of_lt(Nat.mod(sum_w, mod_w), fh_w, p2)
  e_not_due_w = Equal.trans(Bool,
    Bool.or(Nat.is_le(fh_w, sh_w), Nat.is_le(Nat.sub(fh_w, sh_w), dl_w)),
    Bool.or(Nat.is_le(fh_w, sh_w), True{}),
    True{},
    Equal.cong(Bool, Bool, x => Bool.or(Nat.is_le(fh_w, sh_w), x), Nat.is_le(Nat.sub(fh_w, sh_w), dl_w), True{}, hdiff),
    bool_or_true_r(Nat.is_le(fh_w, sh_w)))
  +e_hp_eq = Arith.nat_eq_refl(1n+hp)
  p4 = Equal.trans(M.TCRes,
    M.time_challenge_match_bounded(Nat.is_eq(1n+hp, 1n+hp), mod_w, 1n+hp, sh_w, 1n+hp, dl_w, fh_w),
    M.time_challenge_check_due(Bool.not(M.tc_not_due_guarded(mod_w, fh_w, sh_w, dl_w)), 1n+hp, sh_w),
    M.TCOk{M.TCNotDue{}, M.CState{1n+hp, sh_w}},
    Equal.cong(Bool, M.TCRes,
      c => M.time_challenge_match_bounded(c, mod_w, 1n+hp, sh_w, 1n+hp, dl_w, fh_w),
      Nat.is_eq(1n+hp, 1n+hp), True{}, e_hp_eq),
    Equal.cong(Bool, M.TCRes,
      b => M.time_challenge_check_due(Bool.not(b), 1n+hp, sh_w),
      M.tc_not_due_guarded(mod_w, fh_w, sh_w, dl_w), True{}, e_not_due_w))
  e_not_due_false = Equal.trans(Bool,
    M.tc_not_due_safe(h_due, start_h, delay),
    Nat.is_le(h_due, Nat.add(start_h, delay)),
    False{},
    tc_not_due_safe_go(Nat.is_le(h_due, start_h), h_due, start_h, delay, {==}),
    Arith.nat_le_false_of_lt(Nat.add(start_h, delay), h_due, hdue))
  p5 = Equal.trans(M.TCRes,
    M.time_challenge_match_bounded(Nat.is_eq(1n+hp, 1n+hp), mod_w, 1n+hp, start_h, 1n+hp, delay, h_due),
    M.time_challenge_check_due(Bool.not(M.tc_not_due_guarded(mod_w, h_due, start_h, delay)), 1n+hp, start_h),
    M.TCOk{M.TCExecuted{}, M.CState{0n, start_h}},
    Equal.cong(Bool, M.TCRes,
      c => M.time_challenge_match_bounded(c, mod_w, 1n+hp, start_h, 1n+hp, delay, h_due),
      Nat.is_eq(1n+hp, 1n+hp), True{}, e_hp_eq),
    Equal.cong(Bool, M.TCRes,
      b => M.time_challenge_check_due(Bool.not(b), 1n+hp, start_h),
      M.tc_not_due_guarded(mod_w, h_due, start_h, delay), False{}, e_not_due_false))
  (p1, (p2, (p3, (p4, p5))))

# Law 11: guardian_emergency_strict_majority

def div2_lt_iff_go(
  +n: Nat, +v: Nat, +b: Bool,
  eb: {Nat.is_lt(Nat.div(n, 2n), v) == b : Bool}
) -> {b == Nat.is_lt(n, Nat.mul(2n, v)) : Bool}:
  match b:
    case True{}:
      +q = Nat.div(n, 2n)
      +r = Nat.mod(n, 2n)
      e_eu = Arith.divmod_euclid(n, 1n)
      # q < v => 1+q <= v => 2*(1+q) <= 2*v, and n = q*2 + r < q*2 + 2 = 2*(1+q) <= 2*v
      h_1q_le_v = Equal.trans(Bool, Nat.is_le(1n+q, v), Nat.is_lt(q, v), True{},
        Equal.sym(Bool, Nat.is_lt(q, v), Nat.is_le(1n+q, v), Arith.nat_lt_to_succ_le(q, v)), eb)
      h_2_1q_le = Arith.nat_mul_le_compat_l(2n, 1n+q, v, h_1q_le_v)
      h_r_lt2 = Arith.divmod_rem_lt(n, 1n)
      h_1r_le2 = Equal.trans(Bool, Nat.is_le(1n+r, 2n), Nat.is_lt(r, 2n), True{},
        Equal.sym(Bool, Nat.is_lt(r, 2n), Nat.is_le(1n+r, 2n), Arith.nat_lt_to_succ_le(r, 2n)), h_r_lt2)
      h_1n_le = Arith.nat_add_le_compat_l(Nat.mul(q, 2n), 1n+r, 2n, h_1r_le2)
      e_q2_2 = Equal.trans(Nat, Nat.add(Nat.mul(q, 2n), 2n), Nat.add(2n, Nat.mul(2n, q)), Nat.mul(2n, 1n+q),
        Equal.trans(Nat, Nat.add(Nat.mul(q, 2n), 2n), Nat.add(2n, Nat.mul(q, 2n)), Nat.add(2n, Nat.mul(2n, q)),
          Arith.add_comm(Nat.mul(q, 2n), 2n), Equal.cong(Nat, Nat, x => Nat.add(2n, x), Nat.mul(q, 2n), Nat.mul(2n, q), Arith.mul_comm(q, 2n))),
        Equal.sym(Nat, Nat.mul(2n, 1n+q), Nat.add(2n, Nat.mul(2n, q)), Arith.mul_succ_r(2n, q)))
      h_n_lt_2q2 = Equal.trans(Bool,
        Nat.is_lt(n, Nat.mul(2n, 1n+q)),
        Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), Nat.add(Nat.mul(q, 2n), 2n)),
        True{},
        Equal.trans(Bool,
          Nat.is_lt(n, Nat.mul(2n, 1n+q)),
          Nat.is_le(1n+n, Nat.mul(2n, 1n+q)),
          Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), Nat.add(Nat.mul(q, 2n), 2n)),
          Arith.nat_lt_to_succ_le(n, Nat.mul(2n, 1n+q)),
          Equal.trans(Bool,
            Nat.is_le(1n+n, Nat.mul(2n, 1n+q)),
            Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), Nat.mul(2n, 1n+q)),
            Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), Nat.add(Nat.mul(q, 2n), 2n)),
            Equal.cong(Nat, Bool, x => Nat.is_le(1n+x, Nat.mul(2n, 1n+q)), n, Nat.add(Nat.mul(q, 2n), r), Equal.sym(Nat, Nat.add(Nat.mul(q, 2n), r), n, e_eu)),
            Equal.cong(Nat, Bool, x => Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), x), Nat.mul(2n, 1n+q), Nat.add(Nat.mul(q, 2n), 2n), Equal.sym(Nat, Nat.add(Nat.mul(q, 2n), 2n), Nat.mul(2n, 1n+q), e_q2_2)))),
        Equal.trans(Bool,
          Nat.is_le(1n+Nat.add(Nat.mul(q, 2n), r), Nat.add(Nat.mul(q, 2n), 2n)),
          Nat.is_le(Nat.add(Nat.mul(q, 2n), 1n+r), Nat.add(Nat.mul(q, 2n), 2n)),
          True{},
          Equal.cong(Nat, Bool, x => Nat.is_le(x, Nat.add(Nat.mul(q, 2n), 2n)), 1n+Nat.add(Nat.mul(q, 2n), r), Nat.add(Nat.mul(q, 2n), 1n+r),
            Equal.sym(Nat, Nat.add(Nat.mul(q, 2n), 1n+r), 1n+Nat.add(Nat.mul(q, 2n), r), Arith.add_succ_r(Nat.mul(q, 2n), r))),
          h_1n_le))
      h_n_lt_2v = Arith.nat_lt_trans_le(n, Nat.mul(2n, 1n+q), Nat.mul(2n, v), h_n_lt_2q2, h_2_1q_le)
      Equal.sym(Bool, Nat.is_lt(n, Nat.mul(2n, v)), True{}, h_n_lt_2v)
    case False{}:
      +q = Nat.div(n, 2n)
      +r = Nat.mod(n, 2n)
      e_eu = Arith.divmod_euclid(n, 1n)
      # v <= q => 2*v <= 2*q = q*2 <= q*2 + r = n => !(n < 2*v)
      h_v_le_q = Arith.nat_lt_false_implies_le(q, v, eb)
      h_2v_le_2q = Arith.nat_mul_le_compat_l(2n, v, q, h_v_le_q)
      h_2v_le_q2 = Equal.trans(Bool, Nat.is_le(Nat.mul(2n, v), Nat.mul(q, 2n)), Nat.is_le(Nat.mul(2n, v), Nat.mul(2n, q)), True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(2n, v), x), Nat.mul(q, 2n), Nat.mul(2n, q), Arith.mul_comm(q, 2n)), h_2v_le_2q)
      h_q2_le_n = Equal.trans(Bool, Nat.is_le(Nat.mul(q, 2n), n), Nat.is_le(Nat.mul(q, 2n), Nat.add(Nat.mul(q, 2n), r)), True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(Nat.mul(q, 2n), x), n, Nat.add(Nat.mul(q, 2n), r), Equal.sym(Nat, Nat.add(Nat.mul(q, 2n), r), n, e_eu)),
        Arith.nat_le_add_r(Nat.mul(q, 2n), r))
      h_2v_le_n = Arith.nat_le_trans(Nat.mul(2n, v), Nat.mul(q, 2n), n, h_2v_le_q2, h_q2_le_n)
      Equal.sym(Bool, Nat.is_lt(n, Nat.mul(2n, v)), False{}, Arith.nat_lt_false_of_le(n, Nat.mul(2n, v), h_2v_le_n))

def div2_lt_iff(+n: Nat, +v: Nat) -> {Nat.is_lt(Nat.div(n, 2n), v) == Nat.is_lt(n, Nat.mul(2n, v)) : Bool}:
  div2_lt_iff_go(n, v, Nat.is_lt(Nat.div(n, 2n), v), {==})

def disjoint_maj_go(
  b1: Bool, b2: Bool, +n: Nat, +v1: Nat, +v2: Nat,
  hsum: {Nat.is_le(Nat.add(v1, v2), n) == True{} : Bool},
  e1: {Nat.is_lt(n, Nat.mul(2n, v1)) == b1 : Bool},
  e2: {Nat.is_lt(n, Nat.mul(2n, v2)) == b2 : Bool}
) -> {Bool.and(b1, b2) == False{} : Bool}:
  match b1 b2:
    case False{} _:
      {==}
    case True{} False{}:
      {==}
    case True{} True{}:
      # 1+n <= 2*v1 and 1+n <= 2*v2 => 2+2*n <= 2*(v1+v2) <= 2*n, contradiction!
      h1 = Equal.trans(Bool, Nat.is_le(1n+n, Nat.mul(2n, v1)), Nat.is_lt(n, Nat.mul(2n, v1)), True{},
        Equal.sym(Bool, Nat.is_lt(n, Nat.mul(2n, v1)), Nat.is_le(1n+n, Nat.mul(2n, v1)), Arith.nat_lt_to_succ_le(n, Nat.mul(2n, v1))), e1)
      h2 = Equal.trans(Bool, Nat.is_le(1n+n, Nat.mul(2n, v2)), Nat.is_lt(n, Nat.mul(2n, v2)), True{},
        Equal.sym(Bool, Nat.is_lt(n, Nat.mul(2n, v2)), Nat.is_le(1n+n, Nat.mul(2n, v2)), Arith.nat_lt_to_succ_le(n, Nat.mul(2n, v2))), e2)
      h_add = Arith.nat_add_le_compat(1n+n, Nat.mul(2n, v1), 1n+n, Nat.mul(2n, v2), h1, h2)
      h_to_2n = Arith.nat_le_trans(Nat.add(1n+n, 1n+n), Nat.mul(2n, Nat.add(v1, v2)), Nat.mul(2n, n),
        Equal.trans(Bool, Nat.is_le(Nat.add(1n+n, 1n+n), Nat.mul(2n, Nat.add(v1, v2))), Nat.is_le(Nat.add(1n+n, 1n+n), Nat.add(Nat.mul(2n, v1), Nat.mul(2n, v2))), True{},
          Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(1n+n, 1n+n), x), Nat.mul(2n, Nat.add(v1, v2)), Nat.add(Nat.mul(2n, v1), Nat.mul(2n, v2)), Arith.mul_add_distr_l(2n, v1, v2)), h_add),
        Arith.nat_mul_le_compat_l(2n, Nat.add(v1, v2), n, hsum))
      # 2*n = n + (n + 0) = n + n < 1 + (n + n) <= 1 + (n + (1 + n)) = (1+n) + (1+n)
      e_2n = Equal.cong(Nat, Nat, x => Nat.add(n, x), Nat.add(n, 0n), n, Arith.add_zero_r(n))
      h_le_2n = Equal.trans(Bool, Nat.is_le(Nat.add(1n+n, 1n+n), Nat.add(n, n)), Nat.is_le(Nat.add(1n+n, 1n+n), Nat.mul(2n, n)), True{},
        Equal.cong(Nat, Bool, x => Nat.is_le(Nat.add(1n+n, 1n+n), x), Nat.add(n, n), Nat.mul(2n, n), Equal.sym(Nat, Nat.mul(2n, n), Nat.add(n, n), e_2n)), h_to_2n)
      h_succ_le = Arith.nat_le_trans(1n+Nat.add(n, n), Nat.add(1n+n, 1n+n), Nat.add(n, n),
        Equal.trans(Bool, Nat.is_le(1n+Nat.add(n, n), 1n+Nat.add(n, 1n+n)), Nat.is_le(Nat.add(n, n), Nat.add(n, 1n+n)), True{}, {==},
          Arith.nat_add_le_compat_l(n, n, 1n+n, Arith.nat_lt_implies_le(n, 1n+n, Arith.nat_lt_succ_self(n)))),
        h_le_2n)
      h_lt_self = Equal.trans(Bool, Nat.is_lt(Nat.add(n, n), Nat.add(n, n)), Nat.is_le(1n+Nat.add(n, n), Nat.add(n, n)), True{},
        Arith.nat_lt_to_succ_le(Nat.add(n, n), Nat.add(n, n)), h_succ_le)
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(Equal.trans(Bool, False{}, Nat.is_lt(Nat.add(n, n), Nat.add(n, n)), True{},
        Equal.sym(Bool, Nat.is_lt(Nat.add(n, n), Nat.add(n, n)), False{}, Arith.nat_lt_irrefl(Nat.add(n, n))), h_lt_self)))

def Laws.guardian_emergency_strict_majority(n, v1, v2, k, hn, hsum):
  +p1 = Equal.trans(Bool,
    M.guardian_majority_reached(v1, n),
    M.guardian_votes_exceed_half(v1, n),
    Nat.is_lt(n, Nat.mul(2n, v1)),
    Equal.cong(Bool, Bool, c => Bool.and(c, M.guardian_votes_exceed_half(v1, n)), Nat.is_le(5n, n), True{}, hn),
    div2_lt_iff(n, v1))
  p1_v2 = Equal.trans(Bool,
    M.guardian_majority_reached(v2, n),
    M.guardian_votes_exceed_half(v2, n),
    Nat.is_lt(n, Nat.mul(2n, v2)),
    Equal.cong(Bool, Bool, c => Bool.and(c, M.guardian_votes_exceed_half(v2, n)), Nat.is_le(5n, n), True{}, hn),
    div2_lt_iff(n, v2))
  e_tie = Equal.trans(Bool,
    M.guardian_votes_exceed_half(k, Nat.mul(2n, k)),
    Nat.is_lt(Nat.mul(2n, k), Nat.mul(2n, k)),
    False{},
    div2_lt_iff(Nat.mul(2n, k), k),
    Arith.nat_lt_irrefl(Nat.mul(2n, k)))
  p2 = Equal.trans(Bool,
    M.guardian_majority_reached(k, Nat.mul(2n, k)),
    Bool.and(Nat.is_le(5n, Nat.mul(2n, k)), False{}),
    False{},
    Equal.cong(Bool, Bool, x => Bool.and(Nat.is_le(5n, Nat.mul(2n, k)), x), M.guardian_votes_exceed_half(k, Nat.mul(2n, k)), False{}, e_tie),
    bool_and_false_r(Nat.is_le(5n, Nat.mul(2n, k))))
  p3 = Equal.trans(Bool,
    Bool.and(M.guardian_majority_reached(v1, n), M.guardian_majority_reached(v2, n)),
    Bool.and(Nat.is_lt(n, Nat.mul(2n, v1)), Nat.is_lt(n, Nat.mul(2n, v2))),
    False{},
    Equal.trans(Bool,
      Bool.and(M.guardian_majority_reached(v1, n), M.guardian_majority_reached(v2, n)),
      Bool.and(Nat.is_lt(n, Nat.mul(2n, v1)), M.guardian_majority_reached(v2, n)),
      Bool.and(Nat.is_lt(n, Nat.mul(2n, v1)), Nat.is_lt(n, Nat.mul(2n, v2))),
      Equal.cong(Bool, Bool, x => Bool.and(x, M.guardian_majority_reached(v2, n)), M.guardian_majority_reached(v1, n), Nat.is_lt(n, Nat.mul(2n, v1)), p1),
      Equal.cong(Bool, Bool, x => Bool.and(Nat.is_lt(n, Nat.mul(2n, v1)), x), M.guardian_majority_reached(v2, n), Nat.is_lt(n, Nat.mul(2n, v2)), p1_v2)),
    disjoint_maj_go(Nat.is_lt(n, Nat.mul(2n, v1)), Nat.is_lt(n, Nat.mul(2n, v2)), n, v1, v2, hsum, {==}, {==}))
  (p1, (p2, p3))

# =============================================================================
# 3. LiquidityContract Proofs (Laws 12-16)
# =============================================================================

# Law 12: liquidity_tuple_10000_bps_exact_post_dp

def Laws.liquidity_tuple_10000_bps_exact_post_dp(zh, zt, qh, qt, bp, mc, hbp_lt, hvalid):
  +h_z = Arith.bool_and_elim_l(M.tuple_validate_post_dp(zh <> zt, 1n+bp, 1n+mc), M.tuple_validate_post_dp(qh <> qt, 1n+bp, 1n+mc), hvalid)
  p_all = Arith.bool_and_elim_l(M.all_le(zh <> zt, 1n+bp), Nat.is_eq(M.sum_list(zh <> zt), 1n+bp), h_z)
  p_sum_eq = Arith.nat_eq_to_equal(M.sum_list(zh <> zt), 1n+bp,
    Arith.bool_and_elim_r(M.all_le(zh <> zt, 1n+bp), Nat.is_eq(M.sum_list(zh <> zt), 1n+bp), h_z))
  # Post-DP rejects [ (1+bp) + (1+mc) ] because (1+bp) + (1+mc) > (1+bp)
  h_lt_wrap = Equal.trans(Bool,
    Nat.is_lt(1n+bp, Nat.add(1n+bp, 1n+mc)),
    Nat.is_lt(1n+bp, 1n+Nat.add(mc, 1n+bp)),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_lt(1n+bp, x), Nat.add(1n+bp, 1n+mc), 1n+Nat.add(mc, 1n+bp),
      Arith.add_comm(1n+bp, 1n+mc)),
    Arith.nat_lt_add_r(1n+bp, mc))
  e_le_false = Arith.nat_le_false_of_lt(1n+bp, Nat.add(1n+bp, 1n+mc), h_lt_wrap)
  p_post_rej = Equal.cong(Bool, Bool,
    c => Bool.and(Bool.and(Bool.and(c, True{}), Nat.is_eq(Nat.add(Nat.add(1n+bp, 1n+mc), 0n), 1n+bp)), M.tuple_validate_post_dp([1n+bp], 1n+bp, 1n+mc)),
    Nat.is_le(Nat.add(1n+bp, 1n+mc), 1n+bp), False{}, e_le_false)
  # Pre-DP accepts [ (1+bp) + (1+mc) ] because ((1+bp)+(1+mc)+0) % (1+mc) == (1+bp)
  e_wrap_sum = Equal.trans(Nat,
    Nat.add(Nat.add(1n+bp, 1n+mc), 0n),
    Nat.add(1n+bp, 1n+mc),
    Nat.add(Nat.mul(1n, 1n+mc), 1n+bp),
    Arith.add_zero_r(Nat.add(1n+bp, 1n+mc)),
    Equal.trans(Nat, Nat.add(1n+bp, 1n+mc), Nat.add(1n+mc, 1n+bp), Nat.add(Nat.mul(1n, 1n+mc), 1n+bp),
      Arith.add_comm(1n+bp, 1n+mc),
      Equal.cong(Nat, Nat, x => Nat.add(x, 1n+bp), 1n+mc, Nat.add(1n+mc, 0n), Equal.sym(Nat, Nat.add(1n+mc, 0n), 1n+mc, Arith.add_zero_r(1n+mc)))))
  e_mod_wrap = Equal.trans(Nat,
    Nat.mod(Nat.add(Nat.add(1n+bp, 1n+mc), 0n), 1n+mc),
    Nat.mod(Nat.add(Nat.mul(1n, 1n+mc), 1n+bp), 1n+mc),
    1n+bp,
    Equal.cong(Nat, Nat, x => Nat.mod(x, 1n+mc), Nat.add(Nat.add(1n+bp, 1n+mc), 0n), Nat.add(Nat.mul(1n, 1n+mc), 1n+bp), e_wrap_sum),
    Arith.mod_add_mul(1n, 1n+bp, mc, hbp_lt))
  e_mod_q = Equal.trans(Nat,
    Nat.mod(Nat.add(1n+bp, 0n), 1n+mc),
    Nat.mod(1n+bp, 1n+mc),
    1n+bp,
    Equal.cong(Nat, Nat, x => Nat.mod(x, 1n+mc), Nat.add(1n+bp, 0n), 1n+bp, Arith.add_zero_r(1n+bp)),
    Arith.mod_small(1n+bp, mc, hbp_lt))
  h_pre_z = Equal.trans(Bool,
    Nat.is_eq(Nat.mod(Nat.add(Nat.add(1n+bp, 1n+mc), 0n), 1n+mc), 1n+bp),
    Nat.is_eq(1n+bp, 1n+bp),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_eq(x, 1n+bp), Nat.mod(Nat.add(Nat.add(1n+bp, 1n+mc), 0n), 1n+mc), 1n+bp, e_mod_wrap),
    Arith.nat_eq_refl(1n+bp))
  h_pre_q = Equal.trans(Bool,
    Nat.is_eq(Nat.mod(Nat.add(1n+bp, 0n), 1n+mc), 1n+bp),
    Nat.is_eq(1n+bp, 1n+bp),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_eq(x, 1n+bp), Nat.mod(Nat.add(1n+bp, 0n), 1n+mc), 1n+bp, e_mod_q),
    Arith.nat_eq_refl(1n+bp))
  p_pre_acc = Arith.bool_and_intro(
    Nat.is_eq(Nat.mod(Nat.add(Nat.add(1n+bp, 1n+mc), 0n), 1n+mc), 1n+bp),
    Nat.is_eq(Nat.mod(Nat.add(1n+bp, 0n), 1n+mc), 1n+bp), h_pre_z, h_pre_q)
  ({==}, (p_sum_eq, (p_all, (p_post_rej, p_pre_acc))))

# Law 13: liquidity_stake_linear_weight_1x_to_12x

def Laws.liquidity_stake_linear_weight_1x_to_12x(amt1, amt2, m1, m2, m_ok, over, ha, hm, hm_lo, hm_hi):
  p_step = Equal.trans(Nat,
    Nat.mul(amt1, 1n+m1),
    Nat.add(amt1, Nat.mul(amt1, m1)),
    Nat.add(Nat.mul(amt1, m1), amt1),
    Arith.mul_succ_r(amt1, m1),
    Arith.add_comm(amt1, Nat.mul(amt1, m1)))
  p_mono = Arith.nat_le_trans(Nat.mul(amt1, m1), Nat.mul(amt2, m1), Nat.mul(amt2, m2),
    Arith.nat_mul_le_compat_r(amt1, amt2, m1, ha),
    Arith.nat_mul_le_compat_l(amt2, m1, m2, hm))
  p_valid = Arith.bool_and_intro(Nat.is_le(1n, m_ok), Nat.is_le(m_ok, 12n), hm_lo, hm_hi)
  ({==}, (p_step, (p_mono, (p_valid, ({==}, {==})))))

# Law 14: liquidity_reward_distribution_conserves_pool (reuses Arith.share_distribution_conserves_pool)

def sum_list_eq_arith(xs: List<&2, Nat>) -> {M.sum_list(xs) == Arith.nat_list_sum(xs) : Nat}:
  match xs:
    case Nil{}:
      {==}
    case x <> rest:
      Equal.cong(Nat, Nat, s => Nat.add(x, s), M.sum_list(rest), Arith.nat_list_sum(rest), sum_list_eq_arith(rest))

def liq_dist_pos_eq_arith(
  +pool: Nat, +tp: Nat, ws: List<&2, Nat>
) -> {M.liq_distribute_go(pool, 1n+tp, ws) == Arith.pro_rata_shares_pos(ws, pool, 1n+tp) : List<&2, Nat>}:
  match ws:
    case Nil{}:
      {==}
    case w <> rest:
      Equal.cong(List<&2, Nat>, List<&2, Nat>, xs => Nat.div(Nat.mul(pool, w), 1n+tp) <> xs,
        M.liq_distribute_go(pool, 1n+tp, rest), Arith.pro_rata_shares_pos(rest, pool, 1n+tp),
        liq_dist_pos_eq_arith(pool, tp, rest))

def liq_dist_zero_sum(pool: Nat, ws: List<&2, Nat>) -> {M.sum_list(M.liq_distribute_go(pool, 0n, ws)) == 0n : Nat}:
  match ws:
    case Nil{}:
      {==}
    case _ <> rest:
      liq_dist_zero_sum(pool, rest)

def liq_dist_sum_eq_arith(
  +tot: Nat, +pool: Nat, +ws: List<&2, Nat>
) -> {M.sum_list(M.liq_distribute_go(pool, tot, ws)) == Arith.nat_list_sum(Arith.pro_rata_shares(pool, ws, tot)) : Nat}:
  match tot:
    case 0n:
      liq_dist_zero_sum(pool, ws)
    case 1n+tp:
      Equal.trans(Nat,
        M.sum_list(M.liq_distribute_go(pool, 1n+tp, ws)),
        M.sum_list(Arith.pro_rata_shares_pos(ws, pool, 1n+tp)),
        Arith.nat_list_sum(Arith.pro_rata_shares_pos(ws, pool, 1n+tp)),
        Equal.cong(List<&2, Nat>, Nat, M.sum_list, M.liq_distribute_go(pool, 1n+tp, ws), Arith.pro_rata_shares_pos(ws, pool, 1n+tp),
          liq_dist_pos_eq_arith(pool, tp, ws)),
        sum_list_eq_arith(Arith.pro_rata_shares_pos(ws, pool, 1n+tp)))

def Laws.liquidity_reward_distribution_conserves_pool(pool, ws):
  +tot = M.sum_list(ws)
  h_sum_le = Equal.trans(Bool,
    Nat.is_le(Arith.nat_list_sum(ws), tot),
    Nat.is_le(tot, tot),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(x, tot), Arith.nat_list_sum(ws), tot,
      Equal.sym(Nat, tot, Arith.nat_list_sum(ws), sum_list_eq_arith(ws))),
    Arith.nat_le_refl(tot))
  h_arith = Arith.share_distribution_conserves_pool(pool, ws, tot, h_sum_le)
  +h_le = Equal.trans(Bool,
    Nat.is_le(M.sum_list(M.liq_distribute(pool, ws)), pool),
    Nat.is_le(Arith.nat_list_sum(Arith.pro_rata_shares(pool, ws, tot)), pool),
    True{},
    Equal.cong(Nat, Bool, x => Nat.is_le(x, pool),
      M.sum_list(M.liq_distribute(pool, ws)),
      Arith.nat_list_sum(Arith.pro_rata_shares(pool, ws, tot)),
      liq_dist_sum_eq_arith(tot, pool, ws)),
    h_arith)
  (h_le, Arith.nat_le_add_sub(pool, M.sum_list(M.liq_distribute(pool, ws)), h_le))

# Law 15: legacy_liquidity_11th_epoch_skip_preserved

def legacy_small_ok(
  small: Nat, last_ep: Nat,
  hsm: {Nat.is_le(small, 10n) == True{} : Bool}
) -> {M.lures_paid(M.legacy_liq_update(small, last_ep)) == small : Nat} &
     {M.lures_skipped(M.legacy_liq_update(small, last_ep)) == 0n : Nat}:
  match small:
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
    case 10n:
      ({==}, {==})
    case 11n+sp:
      Arith.absurd(
        {M.lures_paid(M.legacy_liq_update(11n+sp, last_ep)) == 11n+sp : Nat} &
        {M.lures_skipped(M.legacy_liq_update(11n+sp, last_ep)) == 0n : Nat},
        Arith.bool_false_ne_true(hsm))

def Laws.legacy_liquidity_11th_epoch_skip_preserved(last_ep, k, small, hsm):
  e_le = Arith.add_comm(11n, last_ep)
  (e_le, ({==}, ({==}, ({==}, legacy_small_ok(small, last_ep, hsm)))))

# Law 16: post_spork_liquidity_update_caps_at_1_epoch

def Laws.post_spork_liquidity_update_caps_at_1_epoch(due, is_halted, last_ep, pool, ws):
  match due is_halted:
    case 0n _:
      ({==}, ({==}, (Equal.sym(Nat, Nat.add(last_ep, 0n), last_ep, Arith.add_zero_r(last_ep)), ({==}, {==}))))
    case 1n+_ True{}:
      ({==}, ({==}, (Equal.sym(Nat, Nat.add(last_ep, 1n), 1n+last_ep, Equal.trans(Nat, Nat.add(last_ep, 1n), 1n+Nat.add(last_ep, 0n), 1n+last_ep,
        Arith.add_succ_r(last_ep, 0n), Equal.cong(Nat, Nat, x => 1n+x, Nat.add(last_ep, 0n), last_ep, Arith.add_zero_r(last_ep)))), ({==}, {==}))))
    case 1n+_ False{}:
      ({==}, ({==}, (Equal.sym(Nat, Nat.add(last_ep, 1n), 1n+last_ep, Equal.trans(Nat, Nat.add(last_ep, 1n), 1n+Nat.add(last_ep, 0n), 1n+last_ep,
        Arith.add_succ_r(last_ep, 0n), Equal.cong(Nat, Nat, x => 1n+x, Nat.add(last_ep, 0n), last_ep, Arith.add_zero_r(last_ep)))), ({==}, {==}))))
