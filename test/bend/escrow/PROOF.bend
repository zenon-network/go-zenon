import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 18 Phase 5A laws in test/bend/escrow/LAWS.bend.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators, Discriminators & Nat/Bool Lemmas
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

def sym_t(-a: Bool, e: {a == True{} : Bool}) -> {True{} == a : Bool}:
  Equal.sym(Bool, a, True{}, e)

def sym_f(-a: Bool, e: {a == False{} : Bool}) -> {False{} == a : Bool}:
  Equal.sym(Bool, a, False{}, e)

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

def pair_elim(-A: Type, -B: Type, -R: Type, p: A & B, k: A -> B -> R) -> R:
  match p:
    case (a, b):
      k(a, b)

law bool_and_false_l:
  for a: Bool
  for b: Bool
  for h: {a == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_l(a, b, h):
  %sym_f(a, h) : {Bool.and(_, b) == False{} : Bool}
  {==}

law bool_and_false_r:
  for a: Bool
  for b: Bool
  for h: {b == False{} : Bool}
  {Bool.and(a, b) == False{} : Bool}

def bool_and_false_r(a, b, h):
  match a:
    case True{}:
      h
    case False{}:
      {==}

law bool_or_true_l:
  for a: Bool
  for b: Bool
  for h: {a == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_l(a, b, h):
  %sym_t(a, h) : {Bool.or(_, b) == True{} : Bool}
  {==}

law bool_or_true_r:
  for a: Bool
  for b: Bool
  for h: {b == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_r(a, b, h):
  match a:
    case True{}:
      {==}
    case False{}:
      h

law bool_or_false:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  for hb: {b == False{} : Bool}
  {Bool.or(a, b) == False{} : Bool}

def bool_or_false(a, b, ha, hb):
  %sym_f(a, ha) : {Bool.or(_, b) == False{} : Bool}
  hb

law bool_not_true:
  for a: Bool
  for h: {a == False{} : Bool}
  {Bool.not(a) == True{} : Bool}

def bool_not_true(a, h):
  %sym_f(a, h) : {Bool.not(_) == True{} : Bool}
  {==}

law bool_not_false:
  for a: Bool
  for h: {a == True{} : Bool}
  {Bool.not(a) == False{} : Bool}

def bool_not_false(a, h):
  %sym_t(a, h) : {Bool.not(_) == False{} : Bool}
  {==}

law bool_not_eq_true_inv:
  for a: Bool
  for h: {Bool.not(a) == True{} : Bool}
  {a == False{} : Bool}

def bool_not_eq_true_inv(a, h):
  match a:
    case True{}:
      Arith.absurd({True{} == False{} : Bool}, Arith.bool_false_ne_true(h))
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
    case 0n 1n+bp:
      {==}
    case 1n+ap 0n:
      {==}
    case 1n+ap 1n+bp:
      nat_eq_sym(ap, bp)

law add_comm_mid:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  {Nat.add(a, Nat.add(b, c)) == Nat.add(b, Nat.add(a, c)) : Nat}

def add_comm_mid(a, b, c):
  e1 = Equal.sym(Nat, Nat.add(Nat.add(a, b), c), Nat.add(a, Nat.add(b, c)), Arith.add_assoc(a, b, c))
  e2 = cong(Nat, Nat, Nat.add(a, b), Nat.add(b, a), x => Nat.add(x, c), Arith.add_comm(a, b))
  e3 = Arith.add_assoc(b, a, c)
  Equal.trans(Nat, Nat.add(a, Nat.add(b, c)), Nat.add(Nat.add(b, a), c), Nat.add(b, Nat.add(a, c)),
    Equal.trans(Nat, Nat.add(a, Nat.add(b, c)), Nat.add(Nat.add(a, b), c), Nat.add(Nat.add(b, a), c), e1, e2), e3)

law nat_sub_eq_of_add:
  for +a: Nat
  for +b: Nat
  for +c: Nat
  for e: {Nat.add(a, b) == c : Nat}
  {Nat.sub(c, a) == b : Nat}

def nat_sub_eq_of_add(a, b, c, e):
  Equal.trans(Nat, Nat.sub(c, a), Nat.sub(Nat.add(a, b), a), b,
    cong(Nat, Nat, c, Nat.add(a, b), x => Nat.sub(x, a), Equal.sym(Nat, Nat.add(a, b), c, e)),
    Arith.add_sub_cancel_l(a, b))

# Discriminators for EscrowRes and Maybe types
def esc_res_disc(r: M.EscrowRes) -> Type:
  match r:
    case M.EscOk{_, _, _}:
      Unit
    case M.EscErr{_, _}:
      Empty

law esc_ok_ne_err:
  for -rcp: Nat
  for -pay: Nat
  for -s1: M.EscrowState
  for -err: M.EscrowErr
  for -s2: M.EscrowState
  for e: {M.EscOk{rcp, pay, s1} == M.EscErr{err, s2} : M.EscrowRes}
  Empty

def esc_ok_ne_err(rcp, pay, s1, err, s2, e):
  %e : esc_res_disc(_)
  Unit{}

law esc_err_ne_ok:
  for -err: M.EscrowErr
  for -s1: M.EscrowState
  for -rcp: Nat
  for -pay: Nat
  for -s2: M.EscrowState
  for e: {M.EscErr{err, s1} == M.EscOk{rcp, pay, s2} : M.EscrowRes}
  Empty

def esc_err_ne_ok(err, s1, rcp, pay, s2, e):
  esc_ok_ne_err(rcp, pay, s2, err, s1, Equal.sym(M.EscrowRes, M.EscErr{err, s1}, M.EscOk{rcp, pay, s2}, e))

def maybe_htlc_disc(m: Maybe<&2, M.HtlcEntry>) -> Type:
  match m:
    case None{}:
      Unit
    case Some{_}:
      Empty

law none_ne_some_htlc:
  for -x: M.HtlcEntry
  for e: {None{} == Some{x} : Maybe<&2, M.HtlcEntry>}
  Empty

def none_ne_some_htlc(x, e):
  %e : maybe_htlc_disc(_)
  Unit{}

def htlc_amt_proj(m: Maybe<&2, M.HtlcEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.HtlcRec{_, _, _, amt, _, _, _, _}}:
      amt

def maybe_ptlc_disc(m: Maybe<&2, M.PtlcEntry>) -> Type:
  match m:
    case None{}:
      Unit
    case Some{_}:
      Empty

law none_ne_some_ptlc:
  for -x: M.PtlcEntry
  for e: {None{} == Some{x} : Maybe<&2, M.PtlcEntry>}
  Empty

def none_ne_some_ptlc(x, e):
  %e : maybe_ptlc_disc(_)
  Unit{}

def ptlc_amt_proj(m: Maybe<&2, M.PtlcEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.PtlcRec{_, _, amt, _, _, _, _, _, _, _}}:
      amt

def maybe_stake_disc(m: Maybe<&2, M.StakeEntry>) -> Type:
  match m:
    case None{}:
      Unit
    case Some{_}:
      Empty

law none_ne_some_stake:
  for -x: M.StakeEntry
  for e: {None{} == Some{x} : Maybe<&2, M.StakeEntry>}
  Empty

def none_ne_some_stake(x, e):
  %e : maybe_stake_disc(_)
  Unit{}

def stake_amt_proj(m: Maybe<&2, M.StakeEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.StkRec{_, _, amt, _, _, _, _}}:
      amt

def stake_owner_proj(m: Maybe<&2, M.StakeEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.StkRec{_, ow, _, _, _, _, _}}:
      ow

def stake_revoke_proj(new_rvt: Nat, m: Maybe<&2, M.StakeEntry>) -> Maybe<&2, M.StakeEntry>:
  match m:
    case None{}:
      None{}
    case Some{M.StkRec{eid, ow, _, wa, stt, _, exp}}:
      Some{M.StkRec{eid, ow, 0n, wa, stt, new_rvt, exp}}

def maybe_fusion_disc(m: Maybe<&2, M.FusionEntry>) -> Type:
  match m:
    case None{}:
      Unit
    case Some{_}:
      Empty

law none_ne_some_fusion:
  for -x: M.FusionEntry
  for e: {None{} == Some{x} : Maybe<&2, M.FusionEntry>}
  Empty

def none_ne_some_fusion(x, e):
  %e : maybe_fusion_disc(_)
  Unit{}

def fusion_amt_proj(m: Maybe<&2, M.FusionEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.FusRec{_, _, amt, _, _}}:
      amt

def fusion_owner_proj(m: Maybe<&2, M.FusionEntry>) -> Nat:
  match m:
    case None{}:
      0n
    case Some{M.FusRec{_, ow, _, _, _}}:
      ow

# =============================================================================
# Section 1: Collection Conservation, Deletion & Lookup Lemmas
# =============================================================================

# --- 1A. HTLC Collection Lemmas ---

law htlcs_not_has_find_none_step:
  for hit: Bool
  for e: M.HtlcEntry
  for rest: List<&2, M.HtlcEntry>
  for +id: Nat
  for hnh: {M.pick_bool(hit, True{}, M.htlcs_has(rest, id)) == False{} : Bool}
  for ih: ({M.htlcs_has(rest, id) == False{} : Bool} -> {M.htlcs_find(rest, id) == None{} : Maybe<&2, M.HtlcEntry>})
  {M.pick_maybe_htlc(hit, e, M.htlcs_find(rest, id)) == None{} : Maybe<&2, M.HtlcEntry>}

def htlcs_not_has_find_none_step(hit, e, rest, id, hnh, ih):
  match hit:
    case True{}:
      Arith.absurd({Some{e} == None{} : Maybe<&2, M.HtlcEntry>}, Arith.bool_true_ne_false(hnh))
    case False{}:
      ih(hnh)

law htlcs_not_has_find_none:
  for xs: List<&2, M.HtlcEntry>
  for +id: Nat
  for hnh: {M.htlcs_has(xs, id) == False{} : Bool}
  {M.htlcs_find(xs, id) == None{} : Maybe<&2, M.HtlcEntry>}

def htlcs_not_has_find_none(xs, id, hnh):
  match xs:
    case Nil{}:
      {==}
    case M.HtlcRec{+eid, mk, tk, amt, exp, ht, kms, hl} <> +rest:
      htlcs_not_has_find_none_step(Nat.is_eq(eid, id), M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, rest, id, hnh,
        h => htlcs_not_has_find_none(rest, id, h))

law htlcs_find_del_sum_step:
  for hit: Bool
  for +eid: Nat
  for +mk: Nat
  for +tk: Nat
  for +amt: Nat
  for +exp: Nat
  for +ht: Nat
  for +kms: Nat
  for +hl: Nat
  for +rest: List<&2, M.HtlcEntry>
  for +id: Nat
  for +f_id: Nat
  for +f_mk: Nat
  for +f_tk: Nat
  for +f_amt: Nat
  for +f_exp: Nat
  for +f_ht: Nat
  for +f_kms: Nat
  for +f_hl: Nat
  for hfind: {M.pick_maybe_htlc(hit, M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, M.htlcs_find(rest, id)) ==
              Some{M.HtlcRec{f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl}} : Maybe<&2, M.HtlcEntry>}
  for ih: ({M.htlcs_find(rest, id) == Some{M.HtlcRec{f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl}} : Maybe<&2, M.HtlcEntry>} ->
           {Nat.add(f_amt, M.sum_htlcs(M.htlcs_delete(rest, id))) == M.sum_htlcs(rest) : Nat})
  {Nat.add(f_amt, M.sum_htlcs(M.htlcs_del_step(hit, M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, rest, M.htlcs_delete(rest, id))))
   == Nat.add(amt, M.sum_htlcs(rest)) : Nat}

def htlcs_find_del_sum_step(hit, eid, mk, tk, amt, exp, ht, kms, hl, rest, id, f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl, hfind, ih):
  match hit:
    case True{}:
      e_amt = cong(Maybe<&2, M.HtlcEntry>, Nat,
        Some{M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}},
        Some{M.HtlcRec{f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl}},
        htlc_amt_proj, hfind)
      cong(Nat, Nat, f_amt, amt, x => Nat.add(x, M.sum_htlcs(rest)), Equal.sym(Nat, amt, f_amt, e_amt))
    case False{}:
      Equal.trans(Nat,
        Nat.add(f_amt, Nat.add(amt, M.sum_htlcs(M.htlcs_delete(rest, id)))),
        Nat.add(amt, Nat.add(f_amt, M.sum_htlcs(M.htlcs_delete(rest, id)))),
        Nat.add(amt, M.sum_htlcs(rest)),
        add_comm_mid(f_amt, amt, M.sum_htlcs(M.htlcs_delete(rest, id))),
        cong(Nat, Nat, Nat.add(f_amt, M.sum_htlcs(M.htlcs_delete(rest, id))), M.sum_htlcs(rest),
          x => Nat.add(amt, x), ih(hfind)))

law htlcs_find_del_sum:
  for xs: List<&2, M.HtlcEntry>
  for +id: Nat
  for +f_id: Nat
  for +f_mk: Nat
  for +f_tk: Nat
  for +f_amt: Nat
  for +f_exp: Nat
  for +f_ht: Nat
  for +f_kms: Nat
  for +f_hl: Nat
  for hfind: {M.htlcs_find(xs, id) == Some{M.HtlcRec{f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl}} : Maybe<&2, M.HtlcEntry>}
  {Nat.add(f_amt, M.sum_htlcs(M.htlcs_delete(xs, id))) == M.sum_htlcs(xs) : Nat}

def htlcs_find_del_sum(xs, id, f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({Nat.add(f_amt, 0n) == 0n : Nat},
        none_ne_some_htlc(M.HtlcRec{f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl}, hfind))
    case M.HtlcRec{+eid, +mk, +tk, +amt, +exp, +ht, +kms, +hl} <> +rest:
      htlcs_find_del_sum_step(Nat.is_eq(eid, id), eid, mk, tk, amt, exp, ht, kms, hl, rest, id,
        f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl, hfind,
        h => htlcs_find_del_sum(rest, id, f_id, f_mk, f_tk, f_amt, f_exp, f_ht, f_kms, f_hl, h))

law htlcs_find_after_del_step:
  for hit: Bool
  for +eid: Nat
  for +mk: Nat
  for +tk: Nat
  for +amt: Nat
  for +exp: Nat
  for +ht: Nat
  for +kms: Nat
  for +hl: Nat
  for +rest: List<&2, M.HtlcEntry>
  for +id: Nat
  for hhit: {Nat.is_eq(eid, id) == hit : Bool}
  for hnh_eid: {M.htlcs_has(rest, eid) == False{} : Bool}
  for hnd_rest: {M.htlcs_no_dup(rest) == True{} : Bool}
  for ih: ({M.htlcs_no_dup(rest) == True{} : Bool} -> {M.htlcs_find(M.htlcs_delete(rest, id), id) == None{} : Maybe<&2, M.HtlcEntry>})
  {M.htlcs_find(M.htlcs_del_step(hit, M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, rest, M.htlcs_delete(rest, id)), id) == None{} : Maybe<&2, M.HtlcEntry>}

def htlcs_find_after_del_step(hit, eid, mk, tk, amt, exp, ht, kms, hl, rest, id, hhit, hnh_eid, hnd_rest, ih):
  match hit:
    case True{}:
      e_id = Arith.nat_eq_to_equal(eid, id, hhit)
      hnh_id = Equal.trans(Bool, M.htlcs_has(rest, id), M.htlcs_has(rest, eid), False{},
        cong(Nat, Bool, id, eid, x => M.htlcs_has(rest, x), Equal.sym(Nat, eid, id, e_id)), hnh_eid)
      htlcs_not_has_find_none(rest, id, hnh_id)
    case False{}:
      %sym_f(Nat.is_eq(eid, id), hhit) :
        {M.pick_maybe_htlc(_, M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, M.htlcs_find(M.htlcs_delete(rest, id), id)) == None{} : Maybe<&2, M.HtlcEntry>}
      ih(hnd_rest)

law htlcs_find_after_del:
  for xs: List<&2, M.HtlcEntry>
  for +id: Nat
  for hnd: {M.htlcs_no_dup(xs) == True{} : Bool}
  {M.htlcs_find(M.htlcs_delete(xs, id), id) == None{} : Maybe<&2, M.HtlcEntry>}

def htlcs_find_after_del(xs, id, hnd):
  match xs:
    case Nil{}:
      {==}
    case M.HtlcRec{+eid, +mk, +tk, +amt, +exp, +ht, +kms, +hl} <> +rest:
      and_k(Bool.not(M.htlcs_has(rest, eid)), M.htlcs_no_dup(rest),
        {M.htlcs_find(M.htlcs_delete(M.HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl} <> rest, id), id) == None{} : Maybe<&2, M.HtlcEntry>},
        hnd)(h1 => h2 =>
          htlcs_find_after_del_step(Nat.is_eq(eid, id), eid, mk, tk, amt, exp, ht, kms, hl, rest, id, {==},
            bool_not_eq_true_inv(M.htlcs_has(rest, eid), h1), h2,
            hn => htlcs_find_after_del(rest, id, hn)))

# --- 1B. Proxy Collection Lemmas ---

law proxies_set_get_same_step:
  for hit: Bool
  for +ea: Nat
  for +old_al: Bool
  for +allow: Bool
  for +rest: List<&2, M.ProxyRec>
  for +addr: Nat
  for hhit: {Nat.is_eq(ea, addr) == hit : Bool}
  for ih: {M.proxies_allowed(M.proxies_set(rest, addr, allow), addr) == allow : Bool}
  {M.proxies_allowed(M.proxies_set_step(hit, ea, old_al, allow, rest, M.proxies_set(rest, addr, allow)), addr) == allow : Bool}

def proxies_set_get_same_step(hit, ea, old_al, allow, rest, addr, hhit, ih):
  match hit:
    case True{}:
      %sym_t(Nat.is_eq(ea, addr), hhit) : {M.pick_bool(_, allow, M.proxies_allowed(rest, addr)) == allow : Bool}
      {==}
    case False{}:
      %sym_f(Nat.is_eq(ea, addr), hhit) : {M.pick_bool(_, old_al, M.proxies_allowed(M.proxies_set(rest, addr, allow), addr)) == allow : Bool}
      ih

law proxies_set_get_same:
  for xs: List<&2, M.ProxyRec>
  for +addr: Nat
  for +allow: Bool
  {M.proxies_allowed(M.proxies_set(xs, addr, allow), addr) == allow : Bool}

def proxies_set_get_same(xs, addr, allow):
  match xs:
    case Nil{}:
      %sym_t(Nat.is_eq(addr, addr), Arith.nat_eq_refl(addr)) : {M.pick_bool(_, allow, M.htlc_proxy_default()) == allow : Bool}
      {==}
    case M.PxyRec{+ea, +old_al} <> +rest:
      proxies_set_get_same_step(Nat.is_eq(ea, addr), ea, old_al, allow, rest, addr, {==}, proxies_set_get_same(rest, addr, allow))

# --- 1C. PTLC Collection Lemmas ---

law ptlcs_not_has_find_none_step:
  for hit: Bool
  for e: M.PtlcEntry
  for rest: List<&2, M.PtlcEntry>
  for +id: Nat
  for hnh: {M.pick_bool(hit, True{}, M.ptlcs_has(rest, id)) == False{} : Bool}
  for ih: ({M.ptlcs_has(rest, id) == False{} : Bool} -> {M.ptlcs_find(rest, id) == None{} : Maybe<&2, M.PtlcEntry>})
  {M.pick_maybe_ptlc(hit, e, M.ptlcs_find(rest, id)) == None{} : Maybe<&2, M.PtlcEntry>}

def ptlcs_not_has_find_none_step(hit, e, rest, id, hnh, ih):
  match hit:
    case True{}:
      Arith.absurd({Some{e} == None{} : Maybe<&2, M.PtlcEntry>}, Arith.bool_true_ne_false(hnh))
    case False{}:
      ih(hnh)

law ptlcs_not_has_find_none:
  for xs: List<&2, M.PtlcEntry>
  for +id: Nat
  for hnh: {M.ptlcs_has(xs, id) == False{} : Bool}
  {M.ptlcs_find(xs, id) == None{} : Maybe<&2, M.PtlcEntry>}

def ptlcs_not_has_find_none(xs, id, hnh):
  match xs:
    case Nil{}:
      {==}
    case M.PtlcRec{+eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl} <> +rest:
      ptlcs_not_has_find_none_step(Nat.is_eq(eid, id), M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, rest, id, hnh,
        h => ptlcs_not_has_find_none(rest, id, h))

law ptlcs_find_del_sum_step:
  for hit: Bool
  for +eid: Nat
  for +mk: Nat
  for +amt: Nat
  for +exp: Nat
  for +pt: Nat
  for +pl: Nat
  for +dst: Nat
  for +hrl: Bool
  for +rpt: Nat
  for +rpl: Nat
  for +rest: List<&2, M.PtlcEntry>
  for +id: Nat
  for +f_id: Nat
  for +f_mk: Nat
  for +f_amt: Nat
  for +f_exp: Nat
  for +f_pt: Nat
  for +f_pl: Nat
  for +f_dst: Nat
  for +f_hrl: Bool
  for +f_rpt: Nat
  for +f_rpl: Nat
  for hfind: {M.pick_maybe_ptlc(hit, M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, M.ptlcs_find(rest, id)) ==
              Some{M.PtlcRec{f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl}} : Maybe<&2, M.PtlcEntry>}
  for ih: ({M.ptlcs_find(rest, id) == Some{M.PtlcRec{f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl}} : Maybe<&2, M.PtlcEntry>} ->
           {Nat.add(f_amt, M.sum_ptlcs(M.ptlcs_delete(rest, id))) == M.sum_ptlcs(rest) : Nat})
  {Nat.add(f_amt, M.sum_ptlcs(M.ptlcs_del_step(hit, M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, rest, M.ptlcs_delete(rest, id))))
   == Nat.add(amt, M.sum_ptlcs(rest)) : Nat}

def ptlcs_find_del_sum_step(hit, eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl, rest, id, f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl, hfind, ih):
  match hit:
    case True{}:
      e_amt = cong(Maybe<&2, M.PtlcEntry>, Nat,
        Some{M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}},
        Some{M.PtlcRec{f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl}},
        ptlc_amt_proj, hfind)
      cong(Nat, Nat, f_amt, amt, x => Nat.add(x, M.sum_ptlcs(rest)), Equal.sym(Nat, amt, f_amt, e_amt))
    case False{}:
      Equal.trans(Nat,
        Nat.add(f_amt, Nat.add(amt, M.sum_ptlcs(M.ptlcs_delete(rest, id)))),
        Nat.add(amt, Nat.add(f_amt, M.sum_ptlcs(M.ptlcs_delete(rest, id)))),
        Nat.add(amt, M.sum_ptlcs(rest)),
        add_comm_mid(f_amt, amt, M.sum_ptlcs(M.ptlcs_delete(rest, id))),
        cong(Nat, Nat, Nat.add(f_amt, M.sum_ptlcs(M.ptlcs_delete(rest, id))), M.sum_ptlcs(rest),
          x => Nat.add(amt, x), ih(hfind)))

law ptlcs_find_del_sum:
  for xs: List<&2, M.PtlcEntry>
  for +id: Nat
  for +f_id: Nat
  for +f_mk: Nat
  for +f_amt: Nat
  for +f_exp: Nat
  for +f_pt: Nat
  for +f_pl: Nat
  for +f_dst: Nat
  for +f_hrl: Bool
  for +f_rpt: Nat
  for +f_rpl: Nat
  for hfind: {M.ptlcs_find(xs, id) == Some{M.PtlcRec{f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl}} : Maybe<&2, M.PtlcEntry>}
  {Nat.add(f_amt, M.sum_ptlcs(M.ptlcs_delete(xs, id))) == M.sum_ptlcs(xs) : Nat}

def ptlcs_find_del_sum(xs, id, f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({Nat.add(f_amt, 0n) == 0n : Nat},
        none_ne_some_ptlc(M.PtlcRec{f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl}, hfind))
    case M.PtlcRec{+eid, +mk, +amt, +exp, +pt, +pl, +dst, +hrl, +rpt, +rpl} <> +rest:
      ptlcs_find_del_sum_step(Nat.is_eq(eid, id), eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl, rest, id,
        f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl, hfind,
        h => ptlcs_find_del_sum(rest, id, f_id, f_mk, f_amt, f_exp, f_pt, f_pl, f_dst, f_hrl, f_rpt, f_rpl, h))

law ptlcs_find_after_del_step:
  for hit: Bool
  for +eid: Nat
  for +mk: Nat
  for +amt: Nat
  for +exp: Nat
  for +pt: Nat
  for +pl: Nat
  for +dst: Nat
  for +hrl: Bool
  for +rpt: Nat
  for +rpl: Nat
  for +rest: List<&2, M.PtlcEntry>
  for +id: Nat
  for hhit: {Nat.is_eq(eid, id) == hit : Bool}
  for hnh_eid: {M.ptlcs_has(rest, eid) == False{} : Bool}
  for hnd_rest: {M.ptlcs_no_dup(rest) == True{} : Bool}
  for ih: ({M.ptlcs_no_dup(rest) == True{} : Bool} -> {M.ptlcs_find(M.ptlcs_delete(rest, id), id) == None{} : Maybe<&2, M.PtlcEntry>})
  {M.ptlcs_find(M.ptlcs_del_step(hit, M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, rest, M.ptlcs_delete(rest, id)), id) == None{} : Maybe<&2, M.PtlcEntry>}

def ptlcs_find_after_del_step(hit, eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl, rest, id, hhit, hnh_eid, hnd_rest, ih):
  match hit:
    case True{}:
      e_id = Arith.nat_eq_to_equal(eid, id, hhit)
      hnh_id = Equal.trans(Bool, M.ptlcs_has(rest, id), M.ptlcs_has(rest, eid), False{},
        cong(Nat, Bool, id, eid, x => M.ptlcs_has(rest, x), Equal.sym(Nat, eid, id, e_id)), hnh_eid)
      ptlcs_not_has_find_none(rest, id, hnh_id)
    case False{}:
      %sym_f(Nat.is_eq(eid, id), hhit) :
        {M.pick_maybe_ptlc(_, M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, M.ptlcs_find(M.ptlcs_delete(rest, id), id)) == None{} : Maybe<&2, M.PtlcEntry>}
      ih(hnd_rest)

law ptlcs_find_after_del:
  for xs: List<&2, M.PtlcEntry>
  for +id: Nat
  for hnd: {M.ptlcs_no_dup(xs) == True{} : Bool}
  {M.ptlcs_find(M.ptlcs_delete(xs, id), id) == None{} : Maybe<&2, M.PtlcEntry>}

def ptlcs_find_after_del(xs, id, hnd):
  match xs:
    case Nil{}:
      {==}
    case M.PtlcRec{+eid, +mk, +amt, +exp, +pt, +pl, +dst, +hrl, +rpt, +rpl} <> +rest:
      and_k(Bool.not(M.ptlcs_has(rest, eid)), M.ptlcs_no_dup(rest),
        {M.ptlcs_find(M.ptlcs_delete(M.PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl} <> rest, id), id) == None{} : Maybe<&2, M.PtlcEntry>},
        hnd)(h1 => h2 =>
          ptlcs_find_after_del_step(Nat.is_eq(eid, id), eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl, rest, id, {==},
            bool_not_eq_true_inv(M.ptlcs_has(rest, eid), h1), h2,
            hn => ptlcs_find_after_del(rest, id, hn)))

# --- 1D. Stake Collection Lemmas ---

law stakes_not_has_find_none_go:
  for hit_id: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +wa: Nat
  for +stt: Nat
  for +rvt: Nat
  for +exp: Nat
  for +rest: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for hhit: {Nat.is_eq(eid, id) == hit_id : Bool}
  for hnh: {M.pick_bool(hit_id, True{}, M.stakes_has_id(rest, id)) == False{} : Bool}
  for ih: ({M.stakes_has_id(rest, id) == False{} : Bool} -> {M.stakes_find(rest, owner, id) == None{} : Maybe<&2, M.StakeEntry>})
  {M.pick_maybe_stake(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, owner, id)) == None{} : Maybe<&2, M.StakeEntry>}

def stakes_not_has_find_none_go(hit_id, eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, hhit, hnh, ih):
  match hit_id:
    case True{}:
      Arith.absurd(
        {M.pick_maybe_stake(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, owner, id)) == None{} : Maybe<&2, M.StakeEntry>},
        Arith.bool_true_ne_false(hnh))
    case False{}:
      hf = bool_and_false_r(Nat.is_eq(ow, owner), Nat.is_eq(eid, id), hhit)
      %sym_f(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_stake(_, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, owner, id)) == None{} : Maybe<&2, M.StakeEntry>}
      ih(hnh)

law stakes_not_has_find_none:
  for xs: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for hnh: {M.stakes_has_id(xs, id) == False{} : Bool}
  {M.stakes_find(xs, owner, id) == None{} : Maybe<&2, M.StakeEntry>}

def stakes_not_has_find_none(xs, owner, id, hnh):
  match xs:
    case Nil{}:
      {==}
    case M.StkRec{+eid, +ow, +amt, +wa, +stt, +rvt, +exp} <> +rest:
      stakes_not_has_find_none_go(Nat.is_eq(eid, id), eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, {==}, hnh,
        h => stakes_not_has_find_none(rest, owner, id, h))

law stakes_find_other_owner_step:
  for hit_id: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +wa: Nat
  for +stt: Nat
  for +rvt: Nat
  for +exp: Nat
  for +rest: List<&2, M.StakeEntry>
  for +id: Nat
  for +maker: Nat
  for +sender: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hhit: {Nat.is_eq(eid, id) == hit_id : Bool}
  for hne: {Nat.is_eq(sender, maker) == False{} : Bool}
  for hnh_eid: {M.stakes_has_id(rest, eid) == False{} : Bool}
  for hnd_rest: {M.stakes_no_dup(rest) == True{} : Bool}
  for hfind: {M.pick_maybe_stake(hit_id, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find_by_id(rest, id)) ==
              Some{M.StkRec{id, maker, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  for ih: ({M.stakes_no_dup(rest) == True{} : Bool} ->
           {M.stakes_find_by_id(rest, id) == Some{M.StkRec{id, maker, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>} ->
           {M.stakes_find(rest, sender, id) == None{} : Maybe<&2, M.StakeEntry>})
  {M.pick_maybe_stake(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, sender, id)) == None{} : Maybe<&2, M.StakeEntry>}

def stakes_find_other_owner_step(hit_id, eid, ow, amt, wa, stt, rvt, exp, rest, id, maker, sender, f_amt, f_wa, f_stt, f_rvt, f_exp, hhit, hne, hnh_eid, hnd_rest, hfind, ih):
  match hit_id:
    case True{}:
      e_ow_mk = cong(Maybe<&2, M.StakeEntry>, Nat,
        Some{M.StkRec{eid, ow, amt, wa, stt, rvt, exp}},
        Some{M.StkRec{id, maker, f_amt, f_wa, f_stt, f_rvt, f_exp}},
        stake_owner_proj, hfind)
      h_ow_ne = Equal.trans(Bool, Nat.is_eq(ow, sender), Nat.is_eq(sender, maker), False{},
        Equal.trans(Bool, Nat.is_eq(ow, sender), Nat.is_eq(maker, sender), Nat.is_eq(sender, maker),
          cong(Nat, Bool, ow, maker, x => Nat.is_eq(x, sender), e_ow_mk), nat_eq_sym(maker, sender)),
        hne)
      hf = bool_and_false_l(Nat.is_eq(ow, sender), Nat.is_eq(eid, id), h_ow_ne)
      %sym_f(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_stake(_, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, sender, id)) == None{} : Maybe<&2, M.StakeEntry>}
      e_id = Arith.nat_eq_to_equal(eid, id, hhit)
      hnh_id = Equal.trans(Bool, M.stakes_has_id(rest, id), M.stakes_has_id(rest, eid), False{},
        cong(Nat, Bool, id, eid, x => M.stakes_has_id(rest, x), Equal.sym(Nat, eid, id, e_id)), hnh_eid)
      stakes_not_has_find_none(rest, sender, id, hnh_id)
    case False{}:
      hf = bool_and_false_r(Nat.is_eq(ow, sender), Nat.is_eq(eid, id), hhit)
      %sym_f(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_stake(_, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, sender, id)) == None{} : Maybe<&2, M.StakeEntry>}
      ih(hnd_rest, hfind)

law stakes_find_other_owner_none:
  for xs: List<&2, M.StakeEntry>
  for +id: Nat
  for +maker: Nat
  for +sender: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hne: {Nat.is_eq(sender, maker) == False{} : Bool}
  for hnd: {M.stakes_no_dup(xs) == True{} : Bool}
  for hfind: {M.stakes_find_by_id(xs, id) == Some{M.StkRec{id, maker, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  {M.stakes_find(xs, sender, id) == None{} : Maybe<&2, M.StakeEntry>}

def stakes_find_other_owner_none(xs, id, maker, sender, f_amt, f_wa, f_stt, f_rvt, f_exp, hne, hnd, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({None{} == None{} : Maybe<&2, M.StakeEntry>},
        none_ne_some_stake(M.StkRec{id, maker, f_amt, f_wa, f_stt, f_rvt, f_exp}, hfind))
    case M.StkRec{+eid, +ow, +amt, +wa, +stt, +rvt, +exp} <> +rest:
      dup_k(Bool, Nat.is_eq(sender, maker), False{},
        {M.stakes_find(M.StkRec{eid, ow, amt, wa, stt, rvt, exp} <> rest, sender, id) == None{} : Maybe<&2, M.StakeEntry>},
        hne)(hn1 => hn2 =>
          and_k(Bool.not(M.stakes_has_id(rest, eid)), M.stakes_no_dup(rest),
            {M.stakes_find(M.StkRec{eid, ow, amt, wa, stt, rvt, exp} <> rest, sender, id) == None{} : Maybe<&2, M.StakeEntry>},
            hnd)(h1 => h2 =>
              stakes_find_other_owner_step(Nat.is_eq(eid, id), eid, ow, amt, wa, stt, rvt, exp, rest, id, maker, sender,
                f_amt, f_wa, f_stt, f_rvt, f_exp, {==}, hn1,
                bool_not_eq_true_inv(M.stakes_has_id(rest, eid), h1), h2, hfind,
                hndr => hfr => stakes_find_other_owner_none(rest, id, maker, sender, f_amt, f_wa, f_stt, f_rvt, f_exp, hn2, hndr, hfr))))

law stakes_find_revoke_sum_step:
  for hit: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +wa: Nat
  for +stt: Nat
  for +rvt: Nat
  for +exp: Nat
  for +rest: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for +now: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hfind: {M.pick_maybe_stake(hit, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, owner, id)) ==
              Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  for ih: ({M.stakes_find(rest, owner, id) == Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>} ->
           {Nat.add(f_amt, M.sum_stakes(M.stakes_revoke(rest, owner, id, now))) == M.sum_stakes(rest) : Nat})
  {Nat.add(f_amt, M.sum_stakes(M.stakes_revoke_step(hit, eid, ow, amt, wa, stt, rvt, exp, now, rest, M.stakes_revoke(rest, owner, id, now))))
   == Nat.add(amt, M.sum_stakes(rest)) : Nat}

def stakes_find_revoke_sum_step(hit, eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, hfind, ih):
  match hit:
    case True{}:
      e_amt = cong(Maybe<&2, M.StakeEntry>, Nat,
        Some{M.StkRec{eid, ow, amt, wa, stt, rvt, exp}},
        Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}},
        stake_amt_proj, hfind)
      cong(Nat, Nat, f_amt, amt, x => Nat.add(x, M.sum_stakes(rest)), Equal.sym(Nat, amt, f_amt, e_amt))
    case False{}:
      Equal.trans(Nat,
        Nat.add(f_amt, Nat.add(amt, M.sum_stakes(M.stakes_revoke(rest, owner, id, now)))),
        Nat.add(amt, Nat.add(f_amt, M.sum_stakes(M.stakes_revoke(rest, owner, id, now)))),
        Nat.add(amt, M.sum_stakes(rest)),
        add_comm_mid(f_amt, amt, M.sum_stakes(M.stakes_revoke(rest, owner, id, now))),
        cong(Nat, Nat, Nat.add(f_amt, M.sum_stakes(M.stakes_revoke(rest, owner, id, now))), M.sum_stakes(rest),
          x => Nat.add(amt, x), ih(hfind)))

law stakes_find_revoke_sum:
  for xs: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for +now: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hfind: {M.stakes_find(xs, owner, id) == Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  {Nat.add(f_amt, M.sum_stakes(M.stakes_revoke(xs, owner, id, now))) == M.sum_stakes(xs) : Nat}

def stakes_find_revoke_sum(xs, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({Nat.add(f_amt, 0n) == 0n : Nat},
        none_ne_some_stake(M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}, hfind))
    case M.StkRec{+eid, +ow, +amt, +wa, +stt, +rvt, +exp} <> +rest:
      stakes_find_revoke_sum_step(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, now,
        f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, hfind,
        h => stakes_find_revoke_sum(rest, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, h))

law stakes_find_after_revoke_step:
  for hit: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +wa: Nat
  for +stt: Nat
  for +rvt: Nat
  for +exp: Nat
  for +rest: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for +now: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hhit: {Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)) == hit : Bool}
  for hfind: {M.pick_maybe_stake(hit, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(rest, owner, id)) ==
              Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  for ih: ({M.stakes_find(rest, owner, id) == Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>} ->
           {M.stakes_find(M.stakes_revoke(rest, owner, id, now), owner, id) == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>})
  {M.stakes_find(M.stakes_revoke_step(hit, eid, ow, amt, wa, stt, rvt, exp, now, rest, M.stakes_revoke(rest, owner, id, now)), owner, id)
   == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>}

def stakes_find_after_revoke_step(hit, eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, hhit, hfind, ih):
  match hit:
    case True{}:
      %sym_t(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), hhit) :
        {M.pick_maybe_stake(_, M.StkRec{eid, ow, 0n, wa, stt, now, exp}, M.stakes_find(rest, owner, id))
         == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>}
      cong(Maybe<&2, M.StakeEntry>, Maybe<&2, M.StakeEntry>,
        Some{M.StkRec{eid, ow, amt, wa, stt, rvt, exp}},
        Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}},
        m => stake_revoke_proj(now, m), hfind)
    case False{}:
      %sym_f(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), hhit) :
        {M.pick_maybe_stake(_, M.StkRec{eid, ow, amt, wa, stt, rvt, exp}, M.stakes_find(M.stakes_revoke(rest, owner, id, now), owner, id))
         == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>}
      ih(hfind)

law stakes_find_after_revoke:
  for xs: List<&2, M.StakeEntry>
  for +owner: Nat
  for +id: Nat
  for +now: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_wa: Nat
  for +f_stt: Nat
  for +f_rvt: Nat
  for +f_exp: Nat
  for hfind: {M.stakes_find(xs, owner, id) == Some{M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}} : Maybe<&2, M.StakeEntry>}
  {M.stakes_find(M.stakes_revoke(xs, owner, id, now), owner, id) == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>}

def stakes_find_after_revoke(xs, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({None{} == Some{M.StkRec{f_id, f_ow, 0n, f_wa, f_stt, now, f_exp}} : Maybe<&2, M.StakeEntry>},
        none_ne_some_stake(M.StkRec{f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp}, hfind))
    case M.StkRec{+eid, +ow, +amt, +wa, +stt, +rvt, +exp} <> +rest:
      stakes_find_after_revoke_step(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), eid, ow, amt, wa, stt, rvt, exp, rest, owner, id, now,
        f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, {==}, hfind,
        h => stakes_find_after_revoke(rest, owner, id, now, f_id, f_ow, f_amt, f_wa, f_stt, f_rvt, f_exp, h))

# --- 1E. Plasma Fusion Collection Lemmas ---

law fusions_not_has_find_none_go:
  for hit_id: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +eh: Nat
  for +ben: Nat
  for +rest: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for hhit: {Nat.is_eq(eid, id) == hit_id : Bool}
  for hnh: {M.pick_bool(hit_id, True{}, M.fusions_has_id(rest, id)) == False{} : Bool}
  for ih: ({M.fusions_has_id(rest, id) == False{} : Bool} -> {M.fusions_find(rest, owner, id) == None{} : Maybe<&2, M.FusionEntry>})
  {M.pick_maybe_fusion(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, owner, id)) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_not_has_find_none_go(hit_id, eid, ow, amt, eh, ben, rest, owner, id, hhit, hnh, ih):
  match hit_id:
    case True{}:
      Arith.absurd(
        {M.pick_maybe_fusion(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, owner, id)) == None{} : Maybe<&2, M.FusionEntry>},
        Arith.bool_true_ne_false(hnh))
    case False{}:
      hf = bool_and_false_r(Nat.is_eq(ow, owner), Nat.is_eq(eid, id), hhit)
      %sym_f(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_fusion(_, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, owner, id)) == None{} : Maybe<&2, M.FusionEntry>}
      ih(hnh)

law fusions_not_has_find_none:
  for xs: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for hnh: {M.fusions_has_id(xs, id) == False{} : Bool}
  {M.fusions_find(xs, owner, id) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_not_has_find_none(xs, owner, id, hnh):
  match xs:
    case Nil{}:
      {==}
    case M.FusRec{+eid, +ow, +amt, +eh, +ben} <> +rest:
      fusions_not_has_find_none_go(Nat.is_eq(eid, id), eid, ow, amt, eh, ben, rest, owner, id, {==}, hnh,
        h => fusions_not_has_find_none(rest, owner, id, h))

law fusions_find_other_owner_step:
  for hit_id: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +eh: Nat
  for +ben: Nat
  for +rest: List<&2, M.FusionEntry>
  for +id: Nat
  for +maker: Nat
  for +sender: Nat
  for +f_amt: Nat
  for +f_eh: Nat
  for +f_ben: Nat
  for hhit: {Nat.is_eq(eid, id) == hit_id : Bool}
  for hne: {Nat.is_eq(sender, maker) == False{} : Bool}
  for hnh_eid: {M.fusions_has_id(rest, eid) == False{} : Bool}
  for hnd_rest: {M.fusions_no_dup(rest) == True{} : Bool}
  for hfind: {M.pick_maybe_fusion(hit_id, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find_by_id(rest, id)) ==
              Some{M.FusRec{id, maker, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>}
  for ih: ({M.fusions_no_dup(rest) == True{} : Bool} ->
           {M.fusions_find_by_id(rest, id) == Some{M.FusRec{id, maker, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>} ->
           {M.fusions_find(rest, sender, id) == None{} : Maybe<&2, M.FusionEntry>})
  {M.pick_maybe_fusion(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, sender, id)) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_find_other_owner_step(hit_id, eid, ow, amt, eh, ben, rest, id, maker, sender, f_amt, f_eh, f_ben, hhit, hne, hnh_eid, hnd_rest, hfind, ih):
  match hit_id:
    case True{}:
      e_ow_mk = cong(Maybe<&2, M.FusionEntry>, Nat,
        Some{M.FusRec{eid, ow, amt, eh, ben}},
        Some{M.FusRec{id, maker, f_amt, f_eh, f_ben}},
        fusion_owner_proj, hfind)
      h_ow_ne = Equal.trans(Bool, Nat.is_eq(ow, sender), Nat.is_eq(sender, maker), False{},
        Equal.trans(Bool, Nat.is_eq(ow, sender), Nat.is_eq(maker, sender), Nat.is_eq(sender, maker),
          cong(Nat, Bool, ow, maker, x => Nat.is_eq(x, sender), e_ow_mk), nat_eq_sym(maker, sender)),
        hne)
      hf = bool_and_false_l(Nat.is_eq(ow, sender), Nat.is_eq(eid, id), h_ow_ne)
      %sym_f(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_fusion(_, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, sender, id)) == None{} : Maybe<&2, M.FusionEntry>}
      e_id = Arith.nat_eq_to_equal(eid, id, hhit)
      hnh_id = Equal.trans(Bool, M.fusions_has_id(rest, id), M.fusions_has_id(rest, eid), False{},
        cong(Nat, Bool, id, eid, x => M.fusions_has_id(rest, x), Equal.sym(Nat, eid, id, e_id)), hnh_eid)
      fusions_not_has_find_none(rest, sender, id, hnh_id)
    case False{}:
      hf = bool_and_false_r(Nat.is_eq(ow, sender), Nat.is_eq(eid, id), hhit)
      %sym_f(Bool.and(Nat.is_eq(ow, sender), Nat.is_eq(eid, id)), hf) :
        {M.pick_maybe_fusion(_, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, sender, id)) == None{} : Maybe<&2, M.FusionEntry>}
      ih(hnd_rest, hfind)

law fusions_find_other_owner_none:
  for xs: List<&2, M.FusionEntry>
  for +id: Nat
  for +maker: Nat
  for +sender: Nat
  for +f_amt: Nat
  for +f_eh: Nat
  for +f_ben: Nat
  for hne: {Nat.is_eq(sender, maker) == False{} : Bool}
  for hnd: {M.fusions_no_dup(xs) == True{} : Bool}
  for hfind: {M.fusions_find_by_id(xs, id) == Some{M.FusRec{id, maker, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>}
  {M.fusions_find(xs, sender, id) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_find_other_owner_none(xs, id, maker, sender, f_amt, f_eh, f_ben, hne, hnd, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({None{} == None{} : Maybe<&2, M.FusionEntry>},
        none_ne_some_fusion(M.FusRec{id, maker, f_amt, f_eh, f_ben}, hfind))
    case M.FusRec{+eid, +ow, +amt, +eh, +ben} <> +rest:
      dup_k(Bool, Nat.is_eq(sender, maker), False{},
        {M.fusions_find(M.FusRec{eid, ow, amt, eh, ben} <> rest, sender, id) == None{} : Maybe<&2, M.FusionEntry>},
        hne)(hn1 => hn2 =>
          and_k(Bool.not(M.fusions_has_id(rest, eid)), M.fusions_no_dup(rest),
            {M.fusions_find(M.FusRec{eid, ow, amt, eh, ben} <> rest, sender, id) == None{} : Maybe<&2, M.FusionEntry>},
            hnd)(h1 => h2 =>
              fusions_find_other_owner_step(Nat.is_eq(eid, id), eid, ow, amt, eh, ben, rest, id, maker, sender,
                f_amt, f_eh, f_ben, {==}, hn1,
                bool_not_eq_true_inv(M.fusions_has_id(rest, eid), h1), h2, hfind,
                hndr => hfr => fusions_find_other_owner_none(rest, id, maker, sender, f_amt, f_eh, f_ben, hn2, hndr, hfr))))

law fusions_find_del_sum_step:
  for hit: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +eh: Nat
  for +ben: Nat
  for +rest: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_eh: Nat
  for +f_ben: Nat
  for hfind: {M.pick_maybe_fusion(hit, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(rest, owner, id)) ==
              Some{M.FusRec{f_id, f_ow, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>}
  for ih: ({M.fusions_find(rest, owner, id) == Some{M.FusRec{f_id, f_ow, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>} ->
           {Nat.add(f_amt, M.sum_fusions(M.fusions_delete(rest, owner, id))) == M.sum_fusions(rest) : Nat})
  {Nat.add(f_amt, M.sum_fusions(M.fusions_del_step(hit, M.FusRec{eid, ow, amt, eh, ben}, rest, M.fusions_delete(rest, owner, id))))
   == Nat.add(amt, M.sum_fusions(rest)) : Nat}

def fusions_find_del_sum_step(hit, eid, ow, amt, eh, ben, rest, owner, id, f_id, f_ow, f_amt, f_eh, f_ben, hfind, ih):
  match hit:
    case True{}:
      e_amt = cong(Maybe<&2, M.FusionEntry>, Nat,
        Some{M.FusRec{eid, ow, amt, eh, ben}},
        Some{M.FusRec{f_id, f_ow, f_amt, f_eh, f_ben}},
        fusion_amt_proj, hfind)
      cong(Nat, Nat, f_amt, amt, x => Nat.add(x, M.sum_fusions(rest)), Equal.sym(Nat, amt, f_amt, e_amt))
    case False{}:
      Equal.trans(Nat,
        Nat.add(f_amt, Nat.add(amt, M.sum_fusions(M.fusions_delete(rest, owner, id)))),
        Nat.add(amt, Nat.add(f_amt, M.sum_fusions(M.fusions_delete(rest, owner, id)))),
        Nat.add(amt, M.sum_fusions(rest)),
        add_comm_mid(f_amt, amt, M.sum_fusions(M.fusions_delete(rest, owner, id))),
        cong(Nat, Nat, Nat.add(f_amt, M.sum_fusions(M.fusions_delete(rest, owner, id))), M.sum_fusions(rest),
          x => Nat.add(amt, x), ih(hfind)))

law fusions_find_del_sum:
  for xs: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for +f_id: Nat
  for +f_ow: Nat
  for +f_amt: Nat
  for +f_eh: Nat
  for +f_ben: Nat
  for hfind: {M.fusions_find(xs, owner, id) == Some{M.FusRec{f_id, f_ow, f_amt, f_eh, f_ben}} : Maybe<&2, M.FusionEntry>}
  {Nat.add(f_amt, M.sum_fusions(M.fusions_delete(xs, owner, id))) == M.sum_fusions(xs) : Nat}

def fusions_find_del_sum(xs, owner, id, f_id, f_ow, f_amt, f_eh, f_ben, hfind):
  match xs:
    case Nil{}:
      Arith.absurd({Nat.add(f_amt, 0n) == 0n : Nat},
        none_ne_some_fusion(M.FusRec{f_id, f_ow, f_amt, f_eh, f_ben}, hfind))
    case M.FusRec{+eid, +ow, +amt, +eh, +ben} <> +rest:
      fusions_find_del_sum_step(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), eid, ow, amt, eh, ben, rest, owner, id,
        f_id, f_ow, f_amt, f_eh, f_ben, hfind,
        h => fusions_find_del_sum(rest, owner, id, f_id, f_ow, f_amt, f_eh, f_ben, h))

law fusions_find_after_del_step:
  for hit: Bool
  for +eid: Nat
  for +ow: Nat
  for +amt: Nat
  for +eh: Nat
  for +ben: Nat
  for +rest: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for hhit: {Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)) == hit : Bool}
  for hnh_eid: {M.fusions_has_id(rest, eid) == False{} : Bool}
  for hnd_rest: {M.fusions_no_dup(rest) == True{} : Bool}
  for ih: ({M.fusions_no_dup(rest) == True{} : Bool} -> {M.fusions_find(M.fusions_delete(rest, owner, id), owner, id) == None{} : Maybe<&2, M.FusionEntry>})
  {M.fusions_find(M.fusions_del_step(hit, M.FusRec{eid, ow, amt, eh, ben}, rest, M.fusions_delete(rest, owner, id)), owner, id) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_find_after_del_step(hit, eid, ow, amt, eh, ben, rest, owner, id, hhit, hnh_eid, hnd_rest, ih):
  match hit:
    case True{}:
      e_id = Arith.nat_eq_to_equal(eid, id, Arith.bool_and_elim_r(Nat.is_eq(ow, owner), Nat.is_eq(eid, id), hhit))
      hnh_id = Equal.trans(Bool, M.fusions_has_id(rest, id), M.fusions_has_id(rest, eid), False{},
        cong(Nat, Bool, id, eid, x => M.fusions_has_id(rest, x), Equal.sym(Nat, eid, id, e_id)), hnh_eid)
      fusions_not_has_find_none(rest, owner, id, hnh_id)
    case False{}:
      %sym_f(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), hhit) :
        {M.pick_maybe_fusion(_, M.FusRec{eid, ow, amt, eh, ben}, M.fusions_find(M.fusions_delete(rest, owner, id), owner, id)) == None{} : Maybe<&2, M.FusionEntry>}
      ih(hnd_rest)

law fusions_find_after_del:
  for xs: List<&2, M.FusionEntry>
  for +owner: Nat
  for +id: Nat
  for hnd: {M.fusions_no_dup(xs) == True{} : Bool}
  {M.fusions_find(M.fusions_delete(xs, owner, id), owner, id) == None{} : Maybe<&2, M.FusionEntry>}

def fusions_find_after_del(xs, owner, id, hnd):
  match xs:
    case Nil{}:
      {==}
    case M.FusRec{+eid, +ow, +amt, +eh, +ben} <> +rest:
      and_k(Bool.not(M.fusions_has_id(rest, eid)), M.fusions_no_dup(rest),
        {M.fusions_find(M.fusions_delete(M.FusRec{eid, ow, amt, eh, ben} <> rest, owner, id), owner, id) == None{} : Maybe<&2, M.FusionEntry>},
        hnd)(h1 => h2 =>
          fusions_find_after_del_step(Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id)), eid, ow, amt, eh, ben, rest, owner, id, {==},
            bool_not_eq_true_inv(M.fusions_has_id(rest, eid), h1), h2,
            hn => fusions_find_after_del(rest, owner, id, hn)))

# =============================================================================
# Section 2: Group 1 Proofs — Global Vault Conservation, Windows, VM Rollback
# =============================================================================

# Shared VM wrapper conservation lemma
law vm_wrap_ok_conserves:
  for desc_ok: Bool
  for +orig: M.EscrowState
  for +sent_amt: Nat
  for +rcp: Nat
  for +pay: Nat
  for +next_st: M.EscrowState
  for hcons: {Nat.add(M.total_locked_entries(next_st), pay) == Nat.add(M.total_locked_entries(orig), sent_amt) : Nat}
  for hvm: ({M.vaults_match_entries(orig) == True{} : Bool} -> {M.vaults_match_entries(next_st) == True{} : Bool})
  {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, sent_amt, rcp, pay, next_st))),
           Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, sent_amt, rcp, pay, next_st)),
                   M.vm_refund(M.vm_wrap_desc(desc_ok, orig, sent_amt, rcp, pay, next_st))))
   == Nat.add(M.total_locked_entries(orig), sent_amt) : Nat}
  & ({M.vaults_match_entries(orig) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, sent_amt, rcp, pay, next_st))) == True{} : Bool})

def vm_wrap_ok_conserves(desc_ok, orig, sent_amt, rcp, pay, next_st, hcons, hvm):
  match desc_ok:
    case True{}:
      e = Equal.trans(Nat,
        Nat.add(M.total_locked_entries(next_st), Nat.add(pay, 0n)),
        Nat.add(M.total_locked_entries(next_st), pay),
        Nat.add(M.total_locked_entries(orig), sent_amt),
        cong(Nat, Nat, Nat.add(pay, 0n), pay, x => Nat.add(M.total_locked_entries(next_st), x), Arith.add_zero_r(pay)),
        hcons)
      (e, hvm)
    case False{}:
      ({==}, h => h)

law vm_wrap_err_conserves:
  for +err: M.EscrowErr
  for +s_err: M.EscrowState
  for +orig: M.EscrowState
  for +sent_amt: Nat
  for desc_ok: Bool
  {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.EscErr{err, s_err}, orig, sent_amt, desc_ok))),
           Nat.add(M.vm_payout(M.vm_wrap_res(M.EscErr{err, s_err}, orig, sent_amt, desc_ok)),
                   M.vm_refund(M.vm_wrap_res(M.EscErr{err, s_err}, orig, sent_amt, desc_ok))))
   == Nat.add(M.total_locked_entries(orig), sent_amt) : Nat}
  & ({M.vaults_match_entries(orig) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.EscErr{err, s_err}, orig, sent_amt, desc_ok))) == True{} : Bool})

def vm_wrap_err_conserves(err, s_err, orig, sent_amt, desc_ok):
  ({==}, h => h)

# Arithmetic helper: (a + b) + (c + d) re-associations for 4-slot total_locked_entries
law add_slot0_out:
  for +amt: Nat
  for +h1: Nat
  for +h0: Nat
  for +p: Nat
  for +s: Nat
  for +f: Nat
  for e: {Nat.add(amt, h1) == h0 : Nat}
  {Nat.add(Nat.add(h1, Nat.add(p, Nat.add(s, f))), amt) == Nat.add(Nat.add(h0, Nat.add(p, Nat.add(s, f))), 0n) : Nat}

def add_slot0_out(amt, h1, h0, p, s, f, e):
  +rest = Nat.add(p, Nat.add(s, f))
  e1 = Arith.add_comm(Nat.add(h1, rest), amt)
  e2 = Equal.sym(Nat, Nat.add(Nat.add(amt, h1), rest), Nat.add(amt, Nat.add(h1, rest)), Arith.add_assoc(amt, h1, rest))
  e3 = cong(Nat, Nat, Nat.add(amt, h1), h0, x => Nat.add(x, rest), e)
  e4 = Equal.sym(Nat, Nat.add(Nat.add(h0, rest), 0n), Nat.add(h0, rest), Arith.add_zero_r(Nat.add(h0, rest)))
  Equal.trans(Nat, Nat.add(Nat.add(h1, rest), amt), Nat.add(h0, rest), Nat.add(Nat.add(h0, rest), 0n),
    Equal.trans(Nat, Nat.add(Nat.add(h1, rest), amt), Nat.add(Nat.add(amt, h1), rest), Nat.add(h0, rest),
      Equal.trans(Nat, Nat.add(Nat.add(h1, rest), amt), Nat.add(amt, Nat.add(h1, rest)), Nat.add(Nat.add(amt, h1), rest), e1, e2), e3), e4)

law add_slot1_out:
  for +amt: Nat
  for +h: Nat
  for +p1: Nat
  for +p0: Nat
  for +s: Nat
  for +f: Nat
  for e: {Nat.add(amt, p1) == p0 : Nat}
  {Nat.add(Nat.add(h, Nat.add(p1, Nat.add(s, f))), amt) == Nat.add(Nat.add(h, Nat.add(p0, Nat.add(s, f))), 0n) : Nat}

def add_slot1_out(amt, h, p1, p0, s, f, e):
  +sf = Nat.add(s, f)
  e1 = Arith.add_comm(Nat.add(h, Nat.add(p1, sf)), amt)
  e2 = add_comm_mid(amt, h, Nat.add(p1, sf))
  e3 = cong(Nat, Nat, Nat.add(amt, Nat.add(p1, sf)), Nat.add(p0, sf), x => Nat.add(h, x),
    Equal.trans(Nat, Nat.add(amt, Nat.add(p1, sf)), Nat.add(Nat.add(amt, p1), sf), Nat.add(p0, sf),
      Equal.sym(Nat, Nat.add(Nat.add(amt, p1), sf), Nat.add(amt, Nat.add(p1, sf)), Arith.add_assoc(amt, p1, sf)),
      cong(Nat, Nat, Nat.add(amt, p1), p0, x => Nat.add(x, sf), e)))
  e4 = Equal.sym(Nat, Nat.add(Nat.add(h, Nat.add(p0, sf)), 0n), Nat.add(h, Nat.add(p0, sf)), Arith.add_zero_r(Nat.add(h, Nat.add(p0, sf))))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p1, sf)), amt), Nat.add(h, Nat.add(p0, sf)), Nat.add(Nat.add(h, Nat.add(p0, sf)), 0n),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p1, sf)), amt), Nat.add(h, Nat.add(amt, Nat.add(p1, sf))), Nat.add(h, Nat.add(p0, sf)),
      Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p1, sf)), amt), Nat.add(amt, Nat.add(h, Nat.add(p1, sf))), Nat.add(h, Nat.add(amt, Nat.add(p1, sf))), e1, e2), e3), e4)

law add_slot2_out:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s1: Nat
  for +s0: Nat
  for +f: Nat
  for e: {Nat.add(amt, s1) == s0 : Nat}
  {Nat.add(Nat.add(h, Nat.add(p, Nat.add(s1, f))), amt) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s0, f))), 0n) : Nat}

def add_slot2_out(amt, h, p, s1, s0, f, e):
  e1 = Arith.add_comm(Nat.add(h, Nat.add(p, Nat.add(s1, f))), amt)
  e2 = add_comm_mid(amt, h, Nat.add(p, Nat.add(s1, f)))
  e3 = cong(Nat, Nat, Nat.add(amt, Nat.add(p, Nat.add(s1, f))), Nat.add(p, Nat.add(s0, f)), x => Nat.add(h, x),
    Equal.trans(Nat, Nat.add(amt, Nat.add(p, Nat.add(s1, f))), Nat.add(p, Nat.add(amt, Nat.add(s1, f))), Nat.add(p, Nat.add(s0, f)),
      add_comm_mid(amt, p, Nat.add(s1, f)),
      cong(Nat, Nat, Nat.add(amt, Nat.add(s1, f)), Nat.add(s0, f), x => Nat.add(p, x),
        Equal.trans(Nat, Nat.add(amt, Nat.add(s1, f)), Nat.add(Nat.add(amt, s1), f), Nat.add(s0, f),
          Equal.sym(Nat, Nat.add(Nat.add(amt, s1), f), Nat.add(amt, Nat.add(s1, f)), Arith.add_assoc(amt, s1, f)),
          cong(Nat, Nat, Nat.add(amt, s1), s0, x => Nat.add(x, f), e)))))
  e4 = Equal.sym(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s0, f))), 0n), Nat.add(h, Nat.add(p, Nat.add(s0, f))), Arith.add_zero_r(Nat.add(h, Nat.add(p, Nat.add(s0, f)))))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s1, f))), amt), Nat.add(h, Nat.add(p, Nat.add(s0, f))), Nat.add(Nat.add(h, Nat.add(p, Nat.add(s0, f))), 0n),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s1, f))), amt), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s1, f)))), Nat.add(h, Nat.add(p, Nat.add(s0, f))),
      Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s1, f))), amt), Nat.add(amt, Nat.add(h, Nat.add(p, Nat.add(s1, f)))), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s1, f)))), e1, e2), e3), e4)

law add_slot3_out:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s: Nat
  for +f1: Nat
  for +f0: Nat
  for e: {Nat.add(amt, f1) == f0 : Nat}
  {Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f1))), amt) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f0))), 0n) : Nat}

def add_slot3_out(amt, h, p, s, f1, f0, e):
  e1 = Arith.add_comm(Nat.add(h, Nat.add(p, Nat.add(s, f1))), amt)
  e2 = add_comm_mid(amt, h, Nat.add(p, Nat.add(s, f1)))
  e3 = cong(Nat, Nat, Nat.add(amt, Nat.add(p, Nat.add(s, f1))), Nat.add(p, Nat.add(s, f0)), x => Nat.add(h, x),
    Equal.trans(Nat, Nat.add(amt, Nat.add(p, Nat.add(s, f1))), Nat.add(p, Nat.add(amt, Nat.add(s, f1))), Nat.add(p, Nat.add(s, f0)),
      add_comm_mid(amt, p, Nat.add(s, f1)),
      cong(Nat, Nat, Nat.add(amt, Nat.add(s, f1)), Nat.add(s, f0), x => Nat.add(p, x),
        Equal.trans(Nat, Nat.add(amt, Nat.add(s, f1)), Nat.add(s, Nat.add(amt, f1)), Nat.add(s, f0),
          add_comm_mid(amt, s, f1),
          cong(Nat, Nat, Nat.add(amt, f1), f0, x => Nat.add(s, x), e)))))
  e4 = Equal.sym(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f0))), 0n), Nat.add(h, Nat.add(p, Nat.add(s, f0))), Arith.add_zero_r(Nat.add(h, Nat.add(p, Nat.add(s, f0)))))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f1))), amt), Nat.add(h, Nat.add(p, Nat.add(s, f0))), Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f0))), 0n),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f1))), amt), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f1)))), Nat.add(h, Nat.add(p, Nat.add(s, f0))),
      Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f1))), amt), Nat.add(amt, Nat.add(h, Nat.add(p, Nat.add(s, f1)))), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f1)))), e1, e2), e3), e4)

law add_slot0_in:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s: Nat
  for +f: Nat
  {Nat.add(Nat.add(Nat.add(amt, h), Nat.add(p, Nat.add(s, f))), 0n) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt) : Nat}

def add_slot0_in(amt, h, p, s, f):
  +rest = Nat.add(p, Nat.add(s, f))
  Equal.trans(Nat, Nat.add(Nat.add(Nat.add(amt, h), rest), 0n), Nat.add(amt, Nat.add(h, rest)), Nat.add(Nat.add(h, rest), amt),
    Equal.trans(Nat, Nat.add(Nat.add(Nat.add(amt, h), rest), 0n), Nat.add(Nat.add(amt, h), rest), Nat.add(amt, Nat.add(h, rest)),
      Arith.add_zero_r(Nat.add(Nat.add(amt, h), rest)), Arith.add_assoc(amt, h, rest)),
    Arith.add_comm(amt, Nat.add(h, rest)))

law add_slot1_in:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s: Nat
  for +f: Nat
  {Nat.add(Nat.add(h, Nat.add(Nat.add(amt, p), Nat.add(s, f))), 0n) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt) : Nat}

def add_slot1_in(amt, h, p, s, f):
  +sf = Nat.add(s, f)
  e0 = Arith.add_zero_r(Nat.add(h, Nat.add(Nat.add(amt, p), sf)))
  e1 = cong(Nat, Nat, Nat.add(Nat.add(amt, p), sf), Nat.add(amt, Nat.add(p, sf)), x => Nat.add(h, x), Arith.add_assoc(amt, p, sf))
  e2 = add_comm_mid(h, amt, Nat.add(p, sf))
  e3 = Arith.add_comm(amt, Nat.add(h, Nat.add(p, sf)))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(Nat.add(amt, p), sf)), 0n), Nat.add(amt, Nat.add(h, Nat.add(p, sf))), Nat.add(Nat.add(h, Nat.add(p, sf)), amt),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(Nat.add(amt, p), sf)), 0n), Nat.add(h, Nat.add(amt, Nat.add(p, sf))), Nat.add(amt, Nat.add(h, Nat.add(p, sf))),
      Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(Nat.add(amt, p), sf)), 0n), Nat.add(h, Nat.add(Nat.add(amt, p), sf)), Nat.add(h, Nat.add(amt, Nat.add(p, sf))), e0, e1), e2), e3)

law add_slot2_in:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s: Nat
  for +f: Nat
  {Nat.add(Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))), 0n) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt) : Nat}

def add_slot2_in(amt, h, p, s, f):
  e0 = Arith.add_zero_r(Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))))
  e1 = cong(Nat, Nat, Nat.add(p, Nat.add(Nat.add(amt, s), f)), Nat.add(amt, Nat.add(p, Nat.add(s, f))), x => Nat.add(h, x),
    Equal.trans(Nat, Nat.add(p, Nat.add(Nat.add(amt, s), f)), Nat.add(p, Nat.add(amt, Nat.add(s, f))), Nat.add(amt, Nat.add(p, Nat.add(s, f))),
      cong(Nat, Nat, Nat.add(Nat.add(amt, s), f), Nat.add(amt, Nat.add(s, f)), x => Nat.add(p, x), Arith.add_assoc(amt, s, f)),
      add_comm_mid(p, amt, Nat.add(s, f))))
  e2 = add_comm_mid(h, amt, Nat.add(p, Nat.add(s, f)))
  e3 = Arith.add_comm(amt, Nat.add(h, Nat.add(p, Nat.add(s, f))))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))), 0n), Nat.add(amt, Nat.add(h, Nat.add(p, Nat.add(s, f)))), Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))), 0n), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f)))), Nat.add(amt, Nat.add(h, Nat.add(p, Nat.add(s, f)))),
      Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))), 0n), Nat.add(h, Nat.add(p, Nat.add(Nat.add(amt, s), f))), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f)))), e0, e1), e2), e3)

law add_slot3_in:
  for +amt: Nat
  for +h: Nat
  for +p: Nat
  for +s: Nat
  for +f: Nat
  {Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, Nat.add(amt, f)))), 0n) == Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt) : Nat}

def add_slot3_in(amt, h, p, s, f):
  e0 = Arith.add_zero_r(Nat.add(h, Nat.add(p, Nat.add(s, Nat.add(amt, f)))))
  e1 = cong(Nat, Nat, Nat.add(p, Nat.add(s, Nat.add(amt, f))), Nat.add(amt, Nat.add(p, Nat.add(s, f))), x => Nat.add(h, x),
    Equal.trans(Nat, Nat.add(p, Nat.add(s, Nat.add(amt, f))), Nat.add(p, Nat.add(amt, Nat.add(s, f))), Nat.add(amt, Nat.add(p, Nat.add(s, f))),
      cong(Nat, Nat, Nat.add(s, Nat.add(amt, f)), Nat.add(amt, Nat.add(s, f)), x => Nat.add(p, x), add_comm_mid(s, amt, f)),
      add_comm_mid(p, amt, Nat.add(s, f))))
  e2 = add_comm_mid(h, amt, Nat.add(p, Nat.add(s, f)))
  e3 = Arith.add_comm(amt, Nat.add(h, Nat.add(p, Nat.add(s, f))))
  Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, Nat.add(amt, f)))), 0n), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f)))), Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt),
    Equal.trans(Nat, Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, Nat.add(amt, f)))), 0n), Nat.add(h, Nat.add(p, Nat.add(s, Nat.add(amt, f)))), Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f)))), e0, e1),
    Equal.trans(Nat, Nat.add(h, Nat.add(amt, Nat.add(p, Nat.add(s, f)))), Nat.add(amt, Nat.add(h, Nat.add(p, Nat.add(s, f)))), Nat.add(Nat.add(h, Nat.add(p, Nat.add(s, f))), amt), e2, e3))

# Helper for vaults_match_entries update on add/sub in one slot
law vault_eq_add:
  for +v: Nat
  for +s: Nat
  for +amt: Nat
  for hv: {Nat.is_eq(v, s) == True{} : Bool}
  {Nat.is_eq(Nat.add(v, amt), Nat.add(amt, s)) == True{} : Bool}

def vault_eq_add(v, s, amt, hv):
  e_vs = Arith.nat_eq_to_equal(v, s, hv)
  Equal.trans(Bool, Nat.is_eq(Nat.add(v, amt), Nat.add(amt, s)), Nat.is_eq(Nat.add(amt, s), Nat.add(amt, s)), True{},
    cong(Nat, Bool, Nat.add(v, amt), Nat.add(amt, s), x => Nat.is_eq(x, Nat.add(amt, s)),
      Equal.trans(Nat, Nat.add(v, amt), Nat.add(s, amt), Nat.add(amt, s),
        cong(Nat, Nat, v, s, x => Nat.add(x, amt), e_vs), Arith.add_comm(s, amt))),
    Arith.nat_eq_refl(Nat.add(amt, s)))

law vault_eq_sub:
  for +v: Nat
  for +s0: Nat
  for +s1: Nat
  for +amt: Nat
  for hv: {Nat.is_eq(v, s0) == True{} : Bool}
  for hsum: {Nat.add(amt, s1) == s0 : Nat}
  {Nat.is_eq(Nat.sub(v, amt), s1) == True{} : Bool}

def vault_eq_sub(v, s0, s1, amt, hv, hsum):
  e_vs = Arith.nat_eq_to_equal(v, s0, hv)
  e_sub = nat_sub_eq_of_add(amt, s1, v, Equal.trans(Nat, Nat.add(amt, s1), s0, v, hsum, Equal.sym(Nat, v, s0, e_vs)))
  Equal.trans(Bool, Nat.is_eq(Nat.sub(v, amt), s1), Nat.is_eq(s1, s1), True{},
    cong(Nat, Bool, Nat.sub(v, amt), s1, x => Nat.is_eq(x, s1), e_sub),
    Arith.nat_eq_refl(s1))

# Per-operation vault conservation helpers (all 11 EscrowStep constructors)

def cons_htlc_create_5(fresh: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step5(fresh, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_create_step5(fresh, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_create_step5(fresh, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step5(fresh, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))) == True{} : Bool})):
  match fresh st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrNotUnique{}, s, s, amt, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +e = {M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl} : M.HtlcEntry}
      +nxt = {M.EState{Nat.add(hv, amt), e <> hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      vm_wrap_ok_conserves(desc_ok, orig, amt, 0n, 0n, nxt,
        add_slot0_in(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs)),
        hvm =>
          and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
            {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
              Arith.bool_and_intro(Nat.is_eq(Nat.add(hv, amt), Nat.add(amt, M.sum_htlcs(hs))),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                vault_eq_add(hv, M.sum_htlcs(hs), amt, h1), h234)))

def cons_htlc_create_4(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step4(b, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_create_step4(b, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_create_step4(b, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step4(b, st, id, mk, tk, amt, exp, ht, kms, hl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidExpirationTime{}, st, st, amt, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_htlc_create_5(Bool.not(M.htlcs_has(hs, id)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, mk, tk, amt, exp, ht, kms, hl, desc_ok)

def cons_htlc_create_3(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step3(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_create_step3(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_create_step3(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step3(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidTokenOrAmount{}, st, st, amt, desc_ok)
    case True{}:
      cons_htlc_create_4(Nat.is_lt(now, exp), st, id, mk, tk, amt, exp, ht, kms, hl, desc_ok)

def cons_htlc_create_2(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step2(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_create_step2(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_create_step2(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step2(b, st, id, mk, tk, amt, now, exp, ht, kms, hl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidHashDigest{}, st, st, amt, desc_ok)
    case True{}:
      cons_htlc_create_3(Nat.is_gt(amt, 0n), st, id, mk, tk, amt, now, exp, ht, kms, hl, desc_ok)

def cons_htlc_create_1(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +llen: Nat, +kms: Nat, +hl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step1(b, st, id, mk, tk, amt, now, exp, ht, llen, kms, hl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_create_step1(b, st, id, mk, tk, amt, now, exp, ht, llen, kms, hl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_create_step1(b, st, id, mk, tk, amt, now, exp, ht, llen, kms, hl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_create_step1(b, st, id, mk, tk, amt, now, exp, ht, llen, kms, hl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidHashType{}, st, st, amt, desc_ok)
    case True{}:
      cons_htlc_create_2(Nat.is_eq(llen, 32n), st, id, mk, tk, amt, now, exp, ht, kms, hl, desc_ok)

# HTLC Unlock conservation (uses htlcs_find_del_sum at leaf!)
def cons_htlc_unlock_5(
  b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step5(b, st, snd, id, tk, amt), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step5(b, st, snd, id, tk, amt), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step5(b, st, snd, id, tk, amt), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step5(b, st, snd, id, tk, amt), st, 0n, desc_ok))) == True{} : Bool})):
  match b st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrInvalidPreimage{}, s, s, 0n, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +nxt = {M.EState{Nat.sub(hv, amt), M.htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      e_sum = htlcs_find_del_sum(hs, id, fid, mk, tk, amt, exp, ht, kms, hl, hfind)
      dup_k(Nat, Nat.add(amt, M.sum_htlcs(M.htlcs_delete(hs, id))), M.sum_htlcs(hs),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, M.htlc_unlock_recipient(snd, tk), amt, nxt))),
                 Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, 0n, M.htlc_unlock_recipient(snd, tk), amt, nxt)),
                         M.vm_refund(M.vm_wrap_desc(desc_ok, orig, 0n, M.htlc_unlock_recipient(snd, tk), amt, nxt))))
         == Nat.add(M.total_locked_entries(orig), 0n) : Nat}
        & ({M.vaults_match_entries(orig) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, M.htlc_unlock_recipient(snd, tk), amt, nxt))) == True{} : Bool}),
        e_sum)(es1 => es2 =>
          vm_wrap_ok_conserves(desc_ok, orig, 0n, M.htlc_unlock_recipient(snd, tk), amt, nxt,
            add_slot0_out(amt, M.sum_htlcs(M.htlcs_delete(hs, id)), M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs), es1),
            hvm =>
              and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
                  Arith.bool_and_intro(Nat.is_eq(Nat.sub(hv, amt), M.sum_htlcs(M.htlcs_delete(hs, id))),
                    Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                    vault_eq_sub(hv, M.sum_htlcs(hs), M.sum_htlcs(M.htlcs_delete(hs, id)), amt, h1, es2), h234))))

def cons_htlc_unlock_4(
  b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +ph: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step4(b, st, snd, id, tk, amt, ph, hl), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step4(b, st, snd, id, tk, amt, ph, hl), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step4(b, st, snd, id, tk, amt, ph, hl), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step4(b, st, snd, id, tk, amt, ph, hl), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPreimage{}, st, st, 0n, desc_ok)
    case True{}:
      cons_htlc_unlock_5(M.htlc_hash_matches(ph, hl), st, snd, id, fid, mk, tk, amt, exp, ht, kms, hl, hfind, desc_ok)

def cons_htlc_unlock_3(
  b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step3(b, st, snd, id, tk, amt, kms, hl, plen, ph), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step3(b, st, snd, id, tk, amt, kms, hl, plen, ph), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step3(b, st, snd, id, tk, amt, kms, hl, plen, ph), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step3(b, st, snd, id, tk, amt, kms, hl, plen, ph), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrExpired{}, st, st, 0n, desc_ok)
    case True{}:
      cons_htlc_unlock_4(Nat.is_le(plen, kms), st, snd, id, fid, mk, tk, amt, exp, ht, kms, hl, ph, hfind, desc_ok)

def cons_htlc_unlock_2(
  b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +now: Nat, +plen: Nat, +ph: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step2(b, st, snd, id, tk, amt, exp, kms, hl, now, plen, ph), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step2(b, st, snd, id, tk, amt, exp, kms, hl, now, plen, ph), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step2(b, st, snd, id, tk, amt, exp, kms, hl, now, plen, ph), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step2(b, st, snd, id, tk, amt, exp, kms, hl, now, plen, ph), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrPermissionDenied{}, st, st, 0n, desc_ok)
    case True{}:
      cons_htlc_unlock_3(M.htlc_unlock_window(now, exp), st, snd, id, fid, mk, tk, amt, exp, ht, kms, hl, plen, ph, hfind, desc_ok)

def cons_htlc_unlock_1(
  found: Maybe<&2, M.HtlcEntry>, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +plen: Nat, +ph: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == found : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step1(found, st, snd, id, now, plen, ph), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step1(found, st, snd, id, now, plen, ph), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step1(found, st, snd, id, now, plen, ph), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step1(found, st, snd, id, now, plen, ph), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.HtlcRec{+fid, +mk, +tk, +amt, +exp, +ht, +kms, +hl}}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_htlc_unlock_2(Bool.or(M.proxies_allowed(pxy, tk), Nat.is_eq(snd, tk)),
            M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, fid, mk, tk, amt, exp, ht, kms, hl, now, plen, ph, hfind, desc_ok)

def cons_htlc_unlock_0(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +plen: Nat, +ph: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step0(b, st, snd, id, now, plen, ph), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_unlock_step0(b, st, snd, id, now, plen, ph), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_unlock_step0(b, st, snd, id, now, plen, ph), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_unlock_step0(b, st, snd, id, now, plen, ph), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPreimage{}, st, st, 0n, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_htlc_unlock_1(M.htlcs_find(hs, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, plen, ph, {==}, desc_ok)

# HTLC Reclaim conservation
def cons_htlc_reclaim_2(
  due: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step2(due, st, id, mk, amt), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_reclaim_step2(due, st, id, mk, amt), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_reclaim_step2(due, st, id, mk, amt), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step2(due, st, id, mk, amt), st, 0n, desc_ok))) == True{} : Bool})):
  match due st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrReclaimNotDue{}, s, s, 0n, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +nxt = {M.EState{Nat.sub(hv, amt), M.htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      e_sum = htlcs_find_del_sum(hs, id, fid, mk, tk, amt, exp, ht, kms, hl, hfind)
      dup_k(Nat, Nat.add(amt, M.sum_htlcs(M.htlcs_delete(hs, id))), M.sum_htlcs(hs),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, mk, amt, nxt))),
                 Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, 0n, mk, amt, nxt)),
                         M.vm_refund(M.vm_wrap_desc(desc_ok, orig, 0n, mk, amt, nxt))))
         == Nat.add(M.total_locked_entries(orig), 0n) : Nat}
        & ({M.vaults_match_entries(orig) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, mk, amt, nxt))) == True{} : Bool}),
        e_sum)(es1 => es2 =>
          vm_wrap_ok_conserves(desc_ok, orig, 0n, mk, amt, nxt,
            add_slot0_out(amt, M.sum_htlcs(M.htlcs_delete(hs, id)), M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs), es1),
            hvm =>
              and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
                  Arith.bool_and_intro(Nat.is_eq(Nat.sub(hv, amt), M.sum_htlcs(M.htlcs_delete(hs, id))),
                    Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                    vault_eq_sub(hv, M.sum_htlcs(hs), M.sum_htlcs(M.htlcs_delete(hs, id)), amt, h1, es2), h234))))

def cons_htlc_reclaim_1(
  b: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +now: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{fid, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step1(b, st, id, mk, amt, exp, now), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_reclaim_step1(b, st, id, mk, amt, exp, now), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_reclaim_step1(b, st, id, mk, amt, exp, now), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step1(b, st, id, mk, amt, exp, now), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrPermissionDenied{}, st, st, 0n, desc_ok)
    case True{}:
      cons_htlc_reclaim_2(M.htlc_reclaim_window(now, exp), st, id, fid, mk, tk, amt, exp, ht, kms, hl, hfind, desc_ok)

def cons_htlc_reclaim_0(
  found: Maybe<&2, M.HtlcEntry>, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == found : Maybe<&2, M.HtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step0(found, st, snd, id, now), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.htlc_reclaim_step0(found, st, snd, id, now), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.htlc_reclaim_step0(found, st, snd, id, now), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.htlc_reclaim_step0(found, st, snd, id, now), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.HtlcRec{+fid, +mk, +tk, +amt, +exp, +ht, +kms, +hl}}:
      cons_htlc_reclaim_1(M.htlc_reclaim_maker_ok(snd, mk), st, id, fid, mk, tk, amt, exp, ht, kms, hl, now, hfind, desc_ok)

# PTLC Create conservation
def cons_ptlc_create_7(fresh: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step7(fresh, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step7(fresh, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step7(fresh, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step7(fresh, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match fresh st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrNotUnique{}, s, s, amt, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +e = {M.PtlcRec{id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl} : M.PtlcEntry}
      +nxt = {M.EState{hv, hs, pxy, Nat.add(pv, amt), e <> ps, sv, ss, plv, fs, bs} : M.EscrowState}
      vm_wrap_ok_conserves(desc_ok, orig, amt, 0n, 0n, nxt,
        add_slot1_in(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs)),
        hvm =>
          and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
            {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
              and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                  Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                    Bool.and(Nat.is_eq(Nat.add(pv, amt), Nat.add(amt, M.sum_ptlcs(ps))), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                    h1, Arith.bool_and_intro(Nat.is_eq(Nat.add(pv, amt), Nat.add(amt, M.sum_ptlcs(ps))),
                      Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                      vault_eq_add(pv, M.sum_ptlcs(ps), amt, h2), h34)))))

def cons_ptlc_create_6(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step6(b, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step6(b, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step6(b, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step6(b, st, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidExpirationTime{}, st, st, amt, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_ptlc_create_7(Bool.not(M.ptlcs_has(ps, id)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl, desc_ok)

def cons_ptlc_create_5b(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +rpt: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5b(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step5b(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step5b(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5b(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPointLock{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_6(Nat.is_lt(now, exp), st, id, mk, amt, exp, pt, pl, dst, True{}, rpt, rpl, desc_ok)

def cons_ptlc_create_5a(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5a(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step5a(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step5a(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5a(b, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPointType{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_5b(Nat.is_eq(rlen, 32n), st, id, mk, amt, now, exp, pt, pl, dst, rpt, rpl, desc_ok)

def cons_ptlc_create_5(hrl: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5(hrl, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step5(hrl, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step5(hrl, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step5(hrl, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match hrl:
    case False{}:
      cons_ptlc_create_6(Nat.is_lt(now, exp), st, id, mk, amt, exp, pt, pl, dst, False{}, 0n, 0n, desc_ok)
    case True{}:
      cons_ptlc_create_5a(M.ptlc_reclaim_point_type_ok(rpt), st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl, desc_ok)

def cons_ptlc_create_4(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +hrl: Bool, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step4(b, st, id, mk, amt, now, exp, pt, pl, dst, hrl, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step4(b, st, id, mk, amt, now, exp, pt, pl, dst, hrl, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step4(b, st, id, mk, amt, now, exp, pt, pl, dst, hrl, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step4(b, st, id, mk, amt, now, exp, pt, pl, dst, hrl, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidDestination{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_5(hrl, st, id, mk, amt, now, exp, pt, pl, dst, rpt, rlen, rpl, desc_ok)

def cons_ptlc_create_3(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +du: Bool, +hrl: Bool, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step3(b, st, id, mk, amt, now, exp, pt, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step3(b, st, id, mk, amt, now, exp, pt, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step3(b, st, id, mk, amt, now, exp, pt, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step3(b, st, id, mk, amt, now, exp, pt, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPointLock{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_4(M.ptlc_create_dest_ok(pt, dst, du), st, id, mk, amt, now, exp, pt, pl, dst, hrl, rpt, rlen, rpl, desc_ok)

def cons_ptlc_create_2(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +llen: Nat, +pl: Nat, +dst: Nat, +du: Bool, +hrl: Bool, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step2(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step2(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step2(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step2(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPointType{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_3(M.ptlc_lock_len_ok(pt, llen), st, id, mk, amt, now, exp, pt, pl, dst, du, hrl, rpt, rlen, rpl, desc_ok)

def cons_ptlc_create_1(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +llen: Nat, +pl: Nat, +dst: Nat, +du: Bool, +hrl: Bool, +rpt: Nat, +rlen: Nat, +rpl: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step1(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_create_step1(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_create_step1(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_create_step1(b, st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidTokenOrAmount{}, st, st, amt, desc_ok)
    case True{}:
      cons_ptlc_create_2(M.ptlc_point_type_ok(pt), st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl, desc_ok)

# PTLC Unlock & Reclaim shared leaf conservation (deletes found PTLC entry)
def cons_ptlc_del_leaf(
  ok: Bool, +err_f: M.EscrowErr, +st: M.EscrowState, +id: Nat, +rcp: Nat,
  +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_witness_res(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_witness_res(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_witness_res(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_witness_res(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))) == True{} : Bool})):
  match ok st:
    case False{} s:
      vm_wrap_err_conserves(err_f, s, s, 0n, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +nxt = {M.EState{hv, hs, pxy, Nat.sub(pv, amt), M.ptlcs_delete(ps, id), sv, ss, plv, fs, bs} : M.EscrowState}
      e_sum = ptlcs_find_del_sum(ps, id, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, hfind)
      dup_k(Nat, Nat.add(amt, M.sum_ptlcs(M.ptlcs_delete(ps, id))), M.sum_ptlcs(ps),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, rcp, amt, nxt))),
                 Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, 0n, rcp, amt, nxt)),
                         M.vm_refund(M.vm_wrap_desc(desc_ok, orig, 0n, rcp, amt, nxt))))
         == Nat.add(M.total_locked_entries(orig), 0n) : Nat}
        & ({M.vaults_match_entries(orig) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, rcp, amt, nxt))) == True{} : Bool}),
        e_sum)(es1 => es2 =>
          vm_wrap_ok_conserves(desc_ok, orig, 0n, rcp, amt, nxt,
            add_slot1_out(amt, M.sum_htlcs(hs), M.sum_ptlcs(M.ptlcs_delete(ps, id)), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs), es1),
            hvm =>
              and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
                  and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                    Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                    {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                      Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                        Bool.and(Nat.is_eq(Nat.sub(pv, amt), M.sum_ptlcs(M.ptlcs_delete(ps, id))), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                        h1, Arith.bool_and_intro(Nat.is_eq(Nat.sub(pv, amt), M.sum_ptlcs(M.ptlcs_delete(ps, id))),
                          Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                          vault_eq_sub(pv, M.sum_ptlcs(ps), M.sum_ptlcs(M.ptlcs_delete(ps, id)), amt, h2, es2), h34))))))

def cons_ptlc_unlock_5(
  +pt: Nat, +st: M.EscrowState, +id: Nat, +edst: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +slen: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step5(pt, st, id, edst, amt, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step5(pt, st, id, edst, amt, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step5(pt, st, id, edst, amt, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step5(pt, st, id, edst, amt, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match pt:
    case 2n:
      cons_ptlc_del_leaf(Bool.and(Nat.is_eq(slen, 32n), wok), M.ptlc_scalar_err(), st, id, edst, fid, mk, amt, exp, 2n, pl, ed, hrl, rpt, rpl, hfind, desc_ok)
    case 0n:
      cons_ptlc_del_leaf(Bool.and(Nat.is_eq(slen, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, fid, mk, amt, exp, 0n, pl, ed, hrl, rpt, rpl, hfind, desc_ok)
    case 1n:
      cons_ptlc_del_leaf(Bool.and(Nat.is_eq(slen, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, fid, mk, amt, exp, 1n, pl, ed, hrl, rpt, rpl, hfind, desc_ok)
    case 3n+ptp:
      cons_ptlc_del_leaf(Bool.and(Nat.is_eq(slen, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, fid, mk, amt, exp, 3n+ptp, pl, ed, hrl, rpt, rpl, hfind, desc_ok)

def cons_ptlc_unlock_4(
  b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +slen: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step4(b, st, id, edst, amt, pt, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step4(b, st, id, edst, amt, pt, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step4(b, st, id, edst, amt, pt, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step4(b, st, id, edst, amt, pt, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrExpired{}, st, st, 0n, desc_ok)
    case True{}:
      cons_ptlc_unlock_5(pt, st, id, edst, fid, mk, amt, exp, pl, ed, hrl, rpt, rpl, slen, wok, hfind, desc_ok)

def cons_ptlc_unlock_3(
  b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +now: Nat, +slen: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step3(b, st, id, edst, amt, exp, pt, now, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step3(b, st, id, edst, amt, exp, pt, now, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step3(b, st, id, edst, amt, exp, pt, now, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step3(b, st, id, edst, amt, exp, pt, now, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrPermissionDenied{}, st, st, 0n, desc_ok)
    case True{}:
      cons_ptlc_unlock_4(M.ptlc_unlock_window(now, exp), st, id, edst, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, slen, wok, hfind, desc_ok)

def cons_ptlc_unlock_2(
  found: Maybe<&2, M.PtlcEntry>, +st: M.EscrowState, +id: Nat, +edst: Nat, +now: Nat, +slen: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == found : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step2(found, st, id, edst, now, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step2(found, st, id, edst, now, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step2(found, st, id, edst, now, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step2(found, st, id, edst, now, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.PtlcRec{+fid, +mk, +amt, +exp, +pt, +pl, +ed, +hrl, +rpt, +rpl}}:
      cons_ptlc_unlock_3(Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(edst, ed)), st, id, edst, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, now, slen, wok, hfind, desc_ok)

def cons_ptlc_unlock_1(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +now: Nat, +slen: Nat, +wok: Bool, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step1(b, st, id, edst, now, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step1(b, st, id, edst, now, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step1(b, st, id, edst, now, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step1(b, st, id, edst, now, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidDestination{}, st, st, 0n, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_ptlc_unlock_2(M.ptlcs_find(ps, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, edst, now, slen, wok, {==}, desc_ok)

def cons_ptlc_unlock_0(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +du: Bool, +now: Nat, +slen: Nat, +wok: Bool, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step0(b, st, id, edst, du, now, slen, wok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_unlock_step0(b, st, id, edst, du, now, slen, wok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_unlock_step0(b, st, id, edst, du, now, slen, wok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_unlock_step0(b, st, id, edst, du, now, slen, wok), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidPointSignature{}, st, st, 0n, desc_ok)
    case True{}:
      cons_ptlc_unlock_1(M.is_payable_dest(du, edst), st, id, edst, now, slen, wok, desc_ok)

# PTLC Reclaim conservation (uses same deletion algebra)
def cons_ptlc_reclaim_fin(
  ok: Bool, +err_f: M.EscrowErr, +st: M.EscrowState, +id: Nat, +rcp: Nat,
  +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_finish(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_finish(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_finish(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_finish(ok, err_f, st, id, rcp, amt), st, 0n, desc_ok))) == True{} : Bool})):
  match ok st:
    case False{} s:
      cons_ptlc_del_leaf(False{}, err_f, s, id, rcp, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, hfind, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      cons_ptlc_del_leaf(True{}, err_f, M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, rcp, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, hfind, desc_ok)

def cons_ptlc_reclaim_3(
  due: Bool, ws: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +slen: Nat, +sok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step3(due, ws, st, id, mk, amt, slen, sok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_step3(due, ws, st, id, mk, amt, slen, sok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_step3(due, ws, st, id, mk, amt, slen, sok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step3(due, ws, st, id, mk, amt, slen, sok), st, 0n, desc_ok))) == True{} : Bool})):
  match due:
    case False{}:
      vm_wrap_err_conserves(M.EErrReclaimNotDue{}, st, st, 0n, desc_ok)
    case True{}:
      match ws:
        case False{}:
          cons_ptlc_reclaim_fin(True{}, M.EErrReclaimSignatureRequired{}, st, id, mk, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, hfind, desc_ok)
        case True{}:
          cons_ptlc_reclaim_fin(Bool.and(Nat.is_eq(slen, 64n), sok), M.EErrInvalidPointSignature{}, st, id, mk, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, hfind, desc_ok)

def cons_ptlc_reclaim_2_nolock(
  no_lock_ok: Bool, due: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step2_nolock(no_lock_ok, due, st, id, mk, amt), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_step2_nolock(no_lock_ok, due, st, id, mk, amt), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_step2_nolock(no_lock_ok, due, st, id, mk, amt), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step2_nolock(no_lock_ok, due, st, id, mk, amt), st, 0n, desc_ok))) == True{} : Bool})):
  match no_lock_ok:
    case False{}:
      vm_wrap_err_conserves(M.EErrReclaimSignatureRequired{}, st, st, 0n, desc_ok)
    case True{}:
      cons_ptlc_reclaim_3(due, False{}, st, id, fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl, 0n, False{}, hfind, desc_ok)

def cons_ptlc_reclaim_2(
  ws: Bool, hrl: Bool, due: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +rpt: Nat, +rpl: Nat, +slen: Nat, +sok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step2(ws, hrl, due, st, id, mk, amt, slen, sok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_step2(ws, hrl, due, st, id, mk, amt, slen, sok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_step2(ws, hrl, due, st, id, mk, amt, slen, sok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step2(ws, hrl, due, st, id, mk, amt, slen, sok), st, 0n, desc_ok))) == True{} : Bool})):
  match ws hrl:
    case False{} False{}:
      cons_ptlc_reclaim_2_nolock(M.ptlc_reclaim_must_have_no_lock(False{}), due, st, id, fid, mk, amt, exp, pt, pl, ed, False{}, rpt, rpl, hfind, desc_ok)
    case False{} True{}:
      cons_ptlc_reclaim_2_nolock(M.ptlc_reclaim_must_have_no_lock(True{}), due, st, id, fid, mk, amt, exp, pt, pl, ed, True{}, rpt, rpl, hfind, desc_ok)
    case True{} False{}:
      vm_wrap_err_conserves(M.EErrNoReclaimLock{}, st, st, 0n, desc_ok)
    case True{} True{}:
      cons_ptlc_reclaim_3(due, True{}, st, id, fid, mk, amt, exp, pt, pl, ed, True{}, rpt, rpl, slen, sok, hfind, desc_ok)

def cons_ptlc_reclaim_1(
  b: Bool, ws: Bool, hrl: Bool, +st: M.EscrowState, +id: Nat, +fid: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +rpt: Nat, +rpl: Nat, +now: Nat, +slen: Nat, +sok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{fid, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step1(b, ws, hrl, st, id, mk, amt, exp, now, slen, sok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_step1(b, ws, hrl, st, id, mk, amt, exp, now, slen, sok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_step1(b, ws, hrl, st, id, mk, amt, exp, now, slen, sok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step1(b, ws, hrl, st, id, mk, amt, exp, now, slen, sok), st, 0n, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrPermissionDenied{}, st, st, 0n, desc_ok)
    case True{}:
      cons_ptlc_reclaim_2(ws, hrl, M.ptlc_reclaim_window(now, exp), st, id, fid, mk, amt, exp, pt, pl, ed, rpt, rpl, slen, sok, hfind, desc_ok)

def cons_ptlc_reclaim_0(
  found: Maybe<&2, M.PtlcEntry>, ws: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +slen: Nat, +sok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == found : Maybe<&2, M.PtlcEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step0(found, ws, st, snd, id, now, slen, sok), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.ptlc_reclaim_step0(found, ws, st, snd, id, now, slen, sok), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.ptlc_reclaim_step0(found, ws, st, snd, id, now, slen, sok), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.ptlc_reclaim_step0(found, ws, st, snd, id, now, slen, sok), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.PtlcRec{+fid, +mk, +amt, +exp, +pt, +pl, +ed, +hrl, +rpt, +rpl}}:
      cons_ptlc_reclaim_1(Nat.is_eq(snd, mk), ws, hrl, st, id, fid, mk, amt, exp, pt, pl, ed, rpt, rpl, now, slen, sok, hfind, desc_ok)

# Stake Create & Cancel conservation
def cons_stake_create_3(fresh: Bool, +st: M.EscrowState, +id: Nat, +ow: Nat, +amt: Nat, +mo: Nat, +us: Nat, +now: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step3(fresh, st, id, ow, amt, mo, us, now), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_create_step3(fresh, st, id, ow, amt, mo, us, now), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_create_step3(fresh, st, id, ow, amt, mo, us, now), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step3(fresh, st, id, ow, amt, mo, us, now), st, amt, desc_ok))) == True{} : Bool})):
  match fresh st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrNotUnique{}, s, s, amt, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +e = {M.StkRec{id, ow, amt, M.stake_weight(mo, amt), now, 0n, Nat.add(now, Nat.mul(mo, us))} : M.StakeEntry}
      +nxt = {M.EState{hv, hs, pxy, pv, ps, Nat.add(sv, amt), e <> ss, plv, fs, bs} : M.EscrowState}
      vm_wrap_ok_conserves(desc_ok, orig, amt, 0n, 0n, nxt,
        add_slot2_in(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs)),
        hvm =>
          and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
            {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
              and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                  and_k(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)),
                    {M.vaults_match_entries(nxt) == True{} : Bool}, h34)(h3 => h4 =>
                      Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                        Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(Nat.add(sv, amt), Nat.add(amt, M.sum_stakes(ss))), Nat.is_eq(plv, M.sum_fusions(fs)))),
                        h1, Arith.bool_and_intro(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                          Bool.and(Nat.is_eq(Nat.add(sv, amt), Nat.add(amt, M.sum_stakes(ss))), Nat.is_eq(plv, M.sum_fusions(fs))),
                          h2, Arith.bool_and_intro(Nat.is_eq(Nat.add(sv, amt), Nat.add(amt, M.sum_stakes(ss))), Nat.is_eq(plv, M.sum_fusions(fs)),
                            vault_eq_add(sv, M.sum_stakes(ss), amt, h3), h4)))))))

def cons_stake_create_2(b: Bool, +st: M.EscrowState, +id: Nat, +ow: Nat, +amt: Nat, +mo: Nat, +us: Nat, +now: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step2(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_create_step2(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_create_step2(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step2(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidStakingPeriod{}, st, st, amt, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_stake_create_3(Bool.not(M.stakes_has_id(ss, id)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, ow, amt, mo, us, now, desc_ok)

def cons_stake_create_1(b: Bool, +st: M.EscrowState, +id: Nat, +ow: Nat, +amt: Nat, +mo: Nat, +us: Nat, +now: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step1(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_create_step1(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_create_step1(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_create_step1(b, st, id, ow, amt, mo, us, now), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidTokenOrAmount{}, st, st, amt, desc_ok)
    case True{}:
      cons_stake_create_2(M.stake_period_ok(mo), st, id, ow, amt, mo, us, now, desc_ok)

def cons_stake_cancel_2(
  due: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +fow: Nat, +amt: Nat, +wa: Nat, +stt: Nat, +rvt: Nat, +exp: Nat, +now: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), snd, id) == Some{M.StkRec{fid, fow, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step2(due, st, snd, id, amt, now), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_cancel_step2(due, st, snd, id, amt, now), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_cancel_step2(due, st, snd, id, amt, now), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step2(due, st, snd, id, amt, now), st, 0n, desc_ok))) == True{} : Bool})):
  match due st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrRevokeNotDue{}, s, s, 0n, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +nxt = {M.EState{hv, hs, pxy, pv, ps, Nat.sub(sv, amt), M.stakes_revoke(ss, snd, id, now), plv, fs, bs} : M.EscrowState}
      e_sum = stakes_find_revoke_sum(ss, snd, id, now, fid, fow, amt, wa, stt, rvt, exp, hfind)
      dup_k(Nat, Nat.add(amt, M.sum_stakes(M.stakes_revoke(ss, snd, id, now))), M.sum_stakes(ss),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))),
                 Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt)),
                         M.vm_refund(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))))
         == Nat.add(M.total_locked_entries(orig), 0n) : Nat}
        & ({M.vaults_match_entries(orig) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))) == True{} : Bool}),
        e_sum)(es1 => es2 =>
          vm_wrap_ok_conserves(desc_ok, orig, 0n, snd, amt, nxt,
            add_slot2_out(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(M.stakes_revoke(ss, snd, id, now)), M.sum_stakes(ss), M.sum_fusions(fs), es1),
            hvm =>
              and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
                  and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                    Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                    {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                      and_k(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)),
                        {M.vaults_match_entries(nxt) == True{} : Bool}, h34)(h3 => h4 =>
                          Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(Nat.sub(sv, amt), M.sum_stakes(M.stakes_revoke(ss, snd, id, now))), Nat.is_eq(plv, M.sum_fusions(fs)))),
                            h1, Arith.bool_and_intro(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                              Bool.and(Nat.is_eq(Nat.sub(sv, amt), M.sum_stakes(M.stakes_revoke(ss, snd, id, now))), Nat.is_eq(plv, M.sum_fusions(fs))),
                              h2, Arith.bool_and_intro(Nat.is_eq(Nat.sub(sv, amt), M.sum_stakes(M.stakes_revoke(ss, snd, id, now))), Nat.is_eq(plv, M.sum_fusions(fs)),
                                vault_eq_sub(sv, M.sum_stakes(ss), M.sum_stakes(M.stakes_revoke(ss, snd, id, now)), amt, h3, es2), h4))))))))

def cons_stake_cancel_1(
  rej: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +fow: Nat, +amt: Nat, +wa: Nat, +stt: Nat, +rvt: Nat, +exp: Nat, +now: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), snd, id) == Some{M.StkRec{fid, fow, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step1(rej, st, snd, id, amt, exp, now), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_cancel_step1(rej, st, snd, id, amt, exp, now), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_cancel_step1(rej, st, snd, id, amt, exp, now), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step1(rej, st, snd, id, amt, exp, now), st, 0n, desc_ok))) == True{} : Bool})):
  match rej:
    case True{}:
      vm_wrap_err_conserves(M.EErrStakeAlreadyRevoked{}, st, st, 0n, desc_ok)
    case False{}:
      cons_stake_cancel_2(M.stake_cancel_due(now, exp), st, snd, id, fid, fow, amt, wa, stt, rvt, exp, now, hfind, desc_ok)

def cons_stake_cancel_0(
  found: Maybe<&2, M.StakeEntry>, dp: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), snd, id) == found : Maybe<&2, M.StakeEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step0(found, dp, st, snd, id, now), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.stake_cancel_step0(found, dp, st, snd, id, now), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.stake_cancel_step0(found, dp, st, snd, id, now), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.stake_cancel_step0(found, dp, st, snd, id, now), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.StkRec{+fid, +fow, +amt, +wa, +stt, +rvt, +exp}}:
      cons_stake_cancel_1(M.stake_post_dp_reject_revoked(dp, rvt), st, snd, id, fid, fow, amt, wa, stt, rvt, exp, now, hfind, desc_ok)

# Plasma Fuse & CancelFuse conservation
def cons_plasma_fuse_2(fresh: Bool, +st: M.EscrowState, +id: Nat, +ow: Nat, +ben: Nat, +amt: Nat, +fh: Nat, +lb: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.plasma_fuse_step2(fresh, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.plasma_fuse_step2(fresh, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.plasma_fuse_step2(fresh, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.plasma_fuse_step2(fresh, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))) == True{} : Bool})):
  match fresh st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrNotUnique{}, s, s, amt, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +e = {M.FusRec{id, ow, amt, Nat.add(fh, lb), ben} : M.FusionEntry}
      +nxt = {M.EState{hv, hs, pxy, pv, ps, sv, ss, Nat.add(plv, amt), e <> fs, M.ben_add(bs, ben, amt)} : M.EscrowState}
      vm_wrap_ok_conserves(desc_ok, orig, amt, 0n, 0n, nxt,
        add_slot3_in(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(fs)),
        hvm =>
          and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
            {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
              and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                  and_k(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)),
                    {M.vaults_match_entries(nxt) == True{} : Bool}, h34)(h3 => h4 =>
                      Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                        Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.add(plv, amt), Nat.add(amt, M.sum_fusions(fs))))),
                        h1, Arith.bool_and_intro(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                          Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.add(plv, amt), Nat.add(amt, M.sum_fusions(fs)))),
                          h2, Arith.bool_and_intro(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.add(plv, amt), Nat.add(amt, M.sum_fusions(fs))),
                            h3, vault_eq_add(plv, M.sum_fusions(fs), amt, h4))))))))

def cons_plasma_fuse_1(b: Bool, +st: M.EscrowState, +id: Nat, +ow: Nat, +ben: Nat, +amt: Nat, +fh: Nat, +lb: Nat, desc_ok: Bool) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.plasma_fuse_step1(b, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.plasma_fuse_step1(b, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.plasma_fuse_step1(b, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))))
    == Nat.add(M.total_locked_entries(st), amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.plasma_fuse_step1(b, st, id, ow, ben, amt, fh, lb), st, amt, desc_ok))) == True{} : Bool})):
  match b:
    case False{}:
      vm_wrap_err_conserves(M.EErrInvalidTokenOrAmount{}, st, st, amt, desc_ok)
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          cons_plasma_fuse_2(Bool.not(M.fusions_has_id(fs, id)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, ow, ben, amt, fh, lb, desc_ok)

def cons_plasma_cancel_1(
  due: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +fid: Nat, +fow: Nat, +amt: Nat, +eh: Nat, +ben: Nat,
  hfind: {M.fusions_find(M.st_fusions(st), snd, id) == Some{M.FusRec{fid, fow, amt, eh, ben}} : Maybe<&2, M.FusionEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.plasma_cancel_step1(due, st, snd, id, amt, ben), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.plasma_cancel_step1(due, st, snd, id, amt, ben), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.plasma_cancel_step1(due, st, snd, id, amt, ben), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.plasma_cancel_step1(due, st, snd, id, amt, ben), st, 0n, desc_ok))) == True{} : Bool})):
  match due st:
    case False{} s:
      vm_wrap_err_conserves(M.EErrRevokeNotDue{}, s, s, 0n, desc_ok)
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +nxt = {M.EState{hv, hs, pxy, pv, ps, sv, ss, Nat.sub(plv, amt), M.fusions_delete(fs, snd, id), M.ben_sub_del(bs, ben, amt)} : M.EscrowState}
      e_sum = fusions_find_del_sum(fs, snd, id, fid, fow, amt, eh, ben, hfind)
      dup_k(Nat, Nat.add(amt, M.sum_fusions(M.fusions_delete(fs, snd, id))), M.sum_fusions(fs),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))),
                 Nat.add(M.vm_payout(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt)),
                         M.vm_refund(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))))
         == Nat.add(M.total_locked_entries(orig), 0n) : Nat}
        & ({M.vaults_match_entries(orig) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_wrap_desc(desc_ok, orig, 0n, snd, amt, nxt))) == True{} : Bool}),
        e_sum)(es1 => es2 =>
          vm_wrap_ok_conserves(desc_ok, orig, 0n, snd, amt, nxt,
            add_slot3_out(amt, M.sum_htlcs(hs), M.sum_ptlcs(ps), M.sum_stakes(ss), M.sum_fusions(M.fusions_delete(fs, snd, id)), M.sum_fusions(fs), es1),
            hvm =>
              and_k(Nat.is_eq(hv, M.sum_htlcs(hs)),
                Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)))),
                {M.vaults_match_entries(nxt) == True{} : Bool}, hvm)(h1 => h234 =>
                  and_k(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                    Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs))),
                    {M.vaults_match_entries(nxt) == True{} : Bool}, h234)(h2 => h34 =>
                      and_k(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(plv, M.sum_fusions(fs)),
                        {M.vaults_match_entries(nxt) == True{} : Bool}, h34)(h3 => h4 =>
                          Arith.bool_and_intro(Nat.is_eq(hv, M.sum_htlcs(hs)),
                            Bool.and(Nat.is_eq(pv, M.sum_ptlcs(ps)), Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.sub(plv, amt), M.sum_fusions(M.fusions_delete(fs, snd, id))))),
                            h1, Arith.bool_and_intro(Nat.is_eq(pv, M.sum_ptlcs(ps)),
                              Bool.and(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.sub(plv, amt), M.sum_fusions(M.fusions_delete(fs, snd, id)))),
                              h2, Arith.bool_and_intro(Nat.is_eq(sv, M.sum_stakes(ss)), Nat.is_eq(Nat.sub(plv, amt), M.sum_fusions(M.fusions_delete(fs, snd, id))),
                                h3, vault_eq_sub(plv, M.sum_fusions(fs), M.sum_fusions(M.fusions_delete(fs, snd, id)), amt, h4, es2)))))))))

def cons_plasma_cancel_0(
  found: Maybe<&2, M.FusionEntry>, +st: M.EscrowState, +snd: Nat, +id: Nat, +fh: Nat,
  hfind: {M.fusions_find(M.st_fusions(st), snd, id) == found : Maybe<&2, M.FusionEntry>}, desc_ok: Bool
) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res(M.plasma_cancel_step0(found, st, snd, id, fh), st, 0n, desc_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res(M.plasma_cancel_step0(found, st, snd, id, fh), st, 0n, desc_ok)),
                    M.vm_refund(M.vm_wrap_res(M.plasma_cancel_step0(found, st, snd, id, fh), st, 0n, desc_ok))))
    == Nat.add(M.total_locked_entries(st), 0n) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res(M.plasma_cancel_step0(found, st, snd, id, fh), st, 0n, desc_ok))) == True{} : Bool})):
  match found:
    case None{}:
      vm_wrap_err_conserves(M.EErrDataNonExistent{}, st, st, 0n, desc_ok)
    case Some{M.FusRec{+fid, +fow, +amt, +eh, +ben}}:
      cons_plasma_cancel_1(M.plasma_cancel_due(fh, eh), st, snd, id, fid, fow, amt, eh, ben, hfind, desc_ok)

# Law 1: vault_keeps_value (single-step + multi-step conservation & vault consistency)
law vault_keeps_value_step:
  for +st: M.EscrowState
  for +step: M.EscrowStep
  for +desc_ok: Bool
  {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))),
           Nat.add(M.vm_payout(M.vm_exec_with_desc(st, step, desc_ok)),
                   M.vm_refund(M.vm_exec_with_desc(st, step, desc_ok))))
   == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
  & ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))) == True{} : Bool})

def vault_keeps_value_step(st, step, desc_ok):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      match step:
        case M.StepHtlcCreate{id, mk, tk, amt, now, exp, ht, llen, kms, hl}:
          cons_htlc_create_1(M.htlc_hash_type_ok(ht), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, mk, tk, amt, now, exp, ht, llen, kms, hl, desc_ok)
        case M.StepHtlcUnlock{dp, snd, id, now, plen, ph}:
          cons_htlc_unlock_0(M.htlc_post_dp_len_ok(dp, plen), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, plen, ph, desc_ok)
        case M.StepHtlcReclaim{snd, id, now}:
          cons_htlc_reclaim_0(M.htlcs_find(hs, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, {==}, desc_ok)
        case M.StepHtlcSetProxy{snd, al}:
          +orig = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
          +nxt = {M.EState{hv, hs, M.proxies_set(pxy, snd, al), pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
          vm_wrap_ok_conserves(desc_ok, orig, 0n, 0n, 0n, nxt, {==}, h => h)
        case M.StepPtlcCreate{id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl}:
          cons_ptlc_create_1(Nat.is_gt(amt, 0n), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl, desc_ok)
        case M.StepPtlcUnlock{ip, snd, id, dst, du, now, slen, wok}:
          cons_ptlc_unlock_0(Bool.or(Nat.is_eq(slen, 32n), Nat.is_eq(slen, 64n)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, M.ptlc_effective_dest(ip, snd, dst), du, now, slen, wok, desc_ok)
        case M.StepPtlcReclaim{ws, snd, id, now, slen, sok}:
          cons_ptlc_reclaim_0(M.ptlcs_find(ps, id), ws, M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, slen, sok, {==}, desc_ok)
        case M.StepStakeCreate{id, ow, amt, ms, mo, us, now}:
          cons_stake_create_1(Bool.and(Nat.is_gt(amt, 0n), Nat.is_le(ms, amt)), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, ow, amt, mo, us, now, desc_ok)
        case M.StepStakeCancel{dp, snd, id, now}:
          cons_stake_cancel_0(M.stakes_find(ss, snd, id), dp, M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, {==}, desc_ok)
        case M.StepPlasmaFuse{id, ow, ben, amt, mf, su, fh, lb}:
          cons_plasma_fuse_1(Bool.and(Nat.is_gt(amt, 0n), Bool.and(Nat.is_le(mf, amt), M.plasma_amount_step_ok(amt, su))), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, ow, ben, amt, fh, lb, desc_ok)
        case M.StepPlasmaCancel{snd, id, fh}:
          cons_plasma_cancel_0(M.fusions_find(fs, snd, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, fh, {==}, desc_ok)

# Law 2: windows_do_not_overlap (predicate partition + out-of-window operation refusals across all 4 contracts)
law lt_le_partition:
  for now: Nat
  for expiry: Nat
  {Bool.and(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)) == False{} : Bool}
  & {Bool.or(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)) == True{} : Bool}

def lt_le_partition(now, expiry):
  match now expiry:
    case 0n 0n:
      ({==}, {==})
    case 0n 1n+ep:
      ({==}, {==})
    case 1n+np 0n:
      ({==}, {==})
    case 1n+np 1n+ep:
      lt_le_partition(np, ep)

def htlc_unlock_expired_h(st: M.EscrowState, +dp: Bool, +sender: Nat, +id: Nat, +maker: Nat, +taker: Nat, +amt: Nat, +now: Nat, +expiry: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat,
  hsend: {M.htlc_post_dp_len_ok(dp, plen) == True{} : Bool},
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>},
  hpxy: {Bool.or(M.proxies_allowed(M.st_proxies(st), taker), Nat.is_eq(sender, taker)) == True{} : Bool},
  hexp: {Nat.is_le(expiry, now) == True{} : Bool}
) -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(M.htlc_post_dp_len_ok(dp, plen), hsend) :
        {M.htlc_unlock_step0(_, s, sender, id, now, plen, ph) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}}, hfind) :
        {M.htlc_unlock_step1(_, s, sender, id, now, plen, ph) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %sym_t(Bool.or(M.proxies_allowed(pxy, taker), Nat.is_eq(sender, taker)), hpxy) :
        {M.htlc_unlock_step2(_, s, sender, id, taker, amt, expiry, kms, hl, now, plen, ph) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      hf = Arith.nat_lt_false_of_le(now, expiry, hexp)
      %sym_f(Nat.is_lt(now, expiry), hf) :
        {M.htlc_unlock_step3(_, s, sender, id, taker, amt, kms, hl, plen, ph) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      {==}

def htlc_reclaim_early_h(st: M.EscrowState, +id: Nat, +maker: Nat, +taker: Nat, +amt: Nat, +now: Nat, +expiry: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>},
  hlt: {Nat.is_lt(now, expiry) == True{} : Bool}
) -> {M.htlc_reclaim(st, maker, id, now) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}}, hfind) :
        {M.htlc_reclaim_step0(_, s, maker, id, now) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      %sym_t(Nat.is_eq(maker, maker), Arith.nat_eq_refl(maker)) :
        {M.htlc_reclaim_step1(_, s, id, maker, amt, expiry, now) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      hf = Arith.nat_le_false_of_lt(now, expiry, hlt)
      %sym_f(Nat.is_le(expiry, now), hf) :
        {M.htlc_reclaim_step2(_, s, id, maker, amt) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      {==}

def ptlc_unlock_expired_h(st: M.EscrowState, +ip: Bool, +snd: Nat, +dst: Nat, +iu: Bool, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +sl: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>},
  hlen: {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool},
  hpay: {M.is_payable_dest(iu, M.ptlc_effective_dest(ip, snd, dst)) == True{} : Bool},
  hbind: {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(ip, snd, dst), ed)) == True{} : Bool},
  hexp: {Nat.is_le(exp, now) == True{} : Bool}
) -> {M.ptlc_unlock(st, ip, snd, id, dst, iu, now, sl, wok) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +edst = M.ptlc_effective_dest(ip, snd, dst)
      %sym_t(Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)), hlen) :
        {M.ptlc_unlock_step0(_, s, id, edst, iu, now, sl, wok) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %sym_t(M.is_payable_dest(iu, edst), hpay) :
        {M.ptlc_unlock_step1(_, s, id, edst, now, sl, wok) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_unlock_step2(_, s, id, edst, now, sl, wok) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %sym_t(Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(edst, ed)), hbind) :
        {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, pt, now, sl, wok) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      %sym_f(Nat.is_lt(now, exp), Arith.nat_lt_false_of_le(now, exp, hexp)) :
        {M.ptlc_unlock_step4(_, s, id, edst, amt, pt, sl, wok) == M.EscErr{M.EErrExpired{}, s} : M.EscrowRes}
      {==}

def ptlc_reclaim_early_match_h(hrl: Bool, +s: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +sl: Nat, +wok: Bool,
  hlt: {Nat.is_lt(now, exp) == True{} : Bool}
) -> {M.ptlc_reclaim_step2(hrl, hrl, M.ptlc_reclaim_window(now, exp), s, id, mk, amt, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}:
  match hrl:
    case False{}:
      %sym_f(Nat.is_le(exp, now), Arith.nat_le_false_of_lt(now, exp, hlt)) :
        {M.ptlc_reclaim_step3(_, False{}, s, id, mk, amt, 0n, False{}) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      {==}
    case True{}:
      %sym_f(Nat.is_le(exp, now), Arith.nat_le_false_of_lt(now, exp, hlt)) :
        {M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      {==}

def ptlc_reclaim_early_h(st: M.EscrowState, +ws: Bool, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat, +sl: Nat, +wok: Bool,
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>},
  heq: {ws == hrl : Bool},
  hlt: {Nat.is_lt(now, exp) == True{} : Bool}
) -> {M.ptlc_reclaim(st, ws, mk, id, now, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_reclaim_step0(_, ws, s, mk, id, now, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      %sym_t(Nat.is_eq(mk, mk), Arith.nat_eq_refl(mk)) :
        {M.ptlc_reclaim_step1(_, ws, hrl, s, id, mk, amt, exp, now, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      %Equal.sym(Bool, ws, hrl, heq) :
        {M.ptlc_reclaim_step2(_, hrl, M.ptlc_reclaim_window(now, exp), s, id, mk, amt, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, s} : M.EscrowRes}
      ptlc_reclaim_early_match_h(hrl, s, id, mk, amt, now, exp, sl, wok, hlt)

def stake_cancel_early_h(st: M.EscrowState, +dp: Bool, +owner: Nat, +id: Nat, +amt: Nat, +wa: Nat, +stt: Nat, +exp: Nat, +now: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), owner, id) == Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}} : Maybe<&2, M.StakeEntry>},
  hlt: {Nat.is_lt(now, exp) == True{} : Bool}
) -> {M.stake_cancel(st, dp, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, owner, id), Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}}, hfind) :
        {M.stake_cancel_step0(_, dp, s, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, s} : M.EscrowRes}
      hf_rev = bool_and_false_r(dp, False{}, {==})
      %sym_f(Bool.and(dp, False{}), hf_rev) :
        {M.stake_cancel_step1(_, s, owner, id, amt, exp, now) == M.EscErr{M.EErrRevokeNotDue{}, s} : M.EscrowRes}
      %sym_f(Nat.is_le(exp, now), Arith.nat_le_false_of_lt(now, exp, hlt)) :
        {M.stake_cancel_step2(_, s, owner, id, amt, now) == M.EscErr{M.EErrRevokeNotDue{}, s} : M.EscrowRes}
      {==}

def plasma_cancel_early_h(st: M.EscrowState, +owner: Nat, +id: Nat, +amt: Nat, +exp_h: Nat, +ben: Nat, +fh: Nat,
  hfind: {M.fusions_find(M.st_fusions(st), owner, id) == Some{M.FusRec{id, owner, amt, exp_h, ben}} : Maybe<&2, M.FusionEntry>},
  hlt: {Nat.is_lt(fh, exp_h) == True{} : Bool}
) -> {M.plasma_cancel_fuse(st, owner, id, fh) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.FusionEntry>, M.fusions_find(fs, owner, id), Some{M.FusRec{id, owner, amt, exp_h, ben}}, hfind) :
        {M.plasma_cancel_step0(_, s, owner, id, fh) == M.EscErr{M.EErrRevokeNotDue{}, s} : M.EscrowRes}
      %sym_f(Nat.is_le(exp_h, fh), Arith.nat_le_false_of_lt(fh, exp_h, hlt)) :
        {M.plasma_cancel_step1(_, s, owner, id, amt, ben) == M.EscErr{M.EErrRevokeNotDue{}, s} : M.EscrowRes}
      {==}

def windows_preds_only(+now: Nat, +expiry: Nat) ->
  ({Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
   & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
   & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
   & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
   & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
   & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool}):
  pair_elim(
    {Bool.and(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)) == False{} : Bool},
    {Bool.or(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)) == True{} : Bool},
    {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
    & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
    & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
    & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
    & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
    & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool},
    lt_le_partition(now, expiry),
    h_and => h_or =>
      dup_k(Bool, Bool.and(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)), False{},
        {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
        & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
        & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
        & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
        & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
        & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool},
        h_and)(ha1 => ha234 =>
          dup_k(Bool, Bool.and(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)), False{},
            {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
            & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
            & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
            & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
            & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
            & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool},
            ha234)(ha2 => ha34 =>
              dup_k(Bool, Bool.and(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)), False{},
                {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
                & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
                & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
                & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
                & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
                & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool},
                ha34)(ha3 => ha4 =>
                  dup_k(Bool, Bool.or(Nat.is_lt(now, expiry), Nat.is_le(expiry, now)), True{},
                    {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
                    & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
                    & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
                    & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
                    & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
                    & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool},
                    h_or)(ho1 => ho2 =>
                      (ha1, (ho1, (ha2, (ho2, (ha3, ha4))))))))))

def windows_assemble(
  +now: Nat,
  +expiry: Nat,
  preds: {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
         & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
         & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
         & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
         & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
         & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool}
) -> (
  {Bool.and(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == False{} : Bool}
  & {Bool.or(M.htlc_unlock_window(now, expiry), M.htlc_reclaim_window(now, expiry)) == True{} : Bool}
  & {Bool.and(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == False{} : Bool}
  & {Bool.or(M.ptlc_unlock_window(now, expiry), M.ptlc_reclaim_window(now, expiry)) == True{} : Bool}
  & {Bool.and(Nat.is_lt(now, expiry), M.stake_cancel_due(now, expiry)) == False{} : Bool}
  & {Bool.and(Nat.is_lt(now, expiry), M.plasma_cancel_due(now, expiry)) == False{} : Bool}
  & (@+st: M.EscrowState -> @+dp: Bool -> @+sender: Nat -> @+id: Nat -> @+maker: Nat -> @+taker: Nat ->
     @+amt: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat -> @+plen: Nat -> @+ph: Nat ->
     {M.htlc_post_dp_len_ok(dp, plen) == True{} : Bool} ->
     {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
     {Bool.or(M.proxies_allowed(M.st_proxies(st), taker), Nat.is_eq(sender, taker)) == True{} : Bool} ->
     {Nat.is_le(expiry, now) == True{} : Bool} ->
     {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+id: Nat -> @+maker: Nat -> @+taker: Nat -> @+amt: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
     {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.htlc_reclaim(st, maker, id, now) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+is_proxy: Bool -> @+sender: Nat -> @+dest: Nat -> @+is_user: Bool ->
     @+id: Nat -> @+maker: Nat -> @+amt: Nat -> @+pt: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
     @+sl: Nat -> @+wok: Bool ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, expiry, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool} ->
     {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
     {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), ed)) == True{} : Bool} ->
     {Nat.is_le(expiry, now) == True{} : Bool} ->
     {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sl, wok) == M.EscErr{M.EErrExpired{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+with_sig: Bool -> @+id: Nat -> @+maker: Nat -> @+amt: Nat ->
     @+pt: Nat -> @+pl: Nat -> @+ed: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat -> @+sl: Nat -> @+wok: Bool ->
     {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, expiry, pt, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {with_sig == hrl : Bool} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.ptlc_reclaim(st, with_sig, maker, id, now, sl, wok) == M.EscErr{M.EErrReclaimNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+dp: Bool -> @+owner: Nat -> @+id: Nat -> @+amt: Nat -> @+wa: Nat -> @+stt: Nat ->
     {M.stakes_find(M.st_stakes(st), owner, id) == Some{M.StkRec{id, owner, amt, wa, stt, 0n, expiry}} : Maybe<&2, M.StakeEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.stake_cancel(st, dp, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes})
  & (@+st: M.EscrowState -> @+owner: Nat -> @+id: Nat -> @+amt: Nat -> @+ben: Nat ->
     {M.fusions_find(M.st_fusions(st), owner, id) == Some{M.FusRec{id, owner, amt, expiry, ben}} : Maybe<&2, M.FusionEntry>} ->
     {Nat.is_lt(now, expiry) == True{} : Bool} ->
     {M.plasma_cancel_fuse(st, owner, id, now) == M.EscErr{M.EErrRevokeNotDue{}, st} : M.EscrowRes})):
  match preds:
    case (p1, (p2, (p3, (p4, (p5, p6))))):
      (p1, (p2, (p3, (p4, (p5, (p6,
        (st => dp => snd => id => mk => tk => amt => ht => kms => hl => plen => ph => hsend => hfind => hpxy => hexp =>
           htlc_unlock_expired_h(st, dp, snd, id, mk, tk, amt, now, expiry, ht, kms, hl, plen, ph, hsend, hfind, hpxy, hexp),
          (st => id => mk => tk => amt => ht => kms => hl => hfind => hlt =>
             htlc_reclaim_early_h(st, id, mk, tk, amt, now, expiry, ht, kms, hl, hfind, hlt),
            (st => ip => snd => dst => iu => id => mk => amt => pt => pl => ed => hrl => rpt => rpl => sl => wok => hfind => hlen => hpay => hbind => hexp =>
               ptlc_unlock_expired_h(st, ip, snd, dst, iu, id, mk, amt, now, expiry, pt, pl, ed, hrl, rpt, rpl, sl, wok, hfind, hlen, hpay, hbind, hexp),
              (st => ws => id => mk => amt => pt => pl => ed => hrl => rpt => rpl => sl => wok => hfind => heq => hlt =>
                 ptlc_reclaim_early_h(st, ws, id, mk, amt, now, expiry, pt, pl, ed, hrl, rpt, rpl, sl, wok, hfind, heq, hlt),
                (st => dp => ow => id => amt => wa => stt => hfind => hlt =>
                   stake_cancel_early_h(st, dp, ow, id, amt, wa, stt, expiry, now, hfind, hlt),
                  st => ow => id => amt => ben => hfind => hlt =>
                    plasma_cancel_early_h(st, ow, id, amt, expiry, ben, now, hfind, hlt))))))))))))

def Laws.windows_do_not_overlap(now, expiry):
  windows_assemble(now, expiry, windows_preds_only(now, expiry))

# Law 3: failed_call_or_descendant_rolls_back_all
def failed_call_h(+st: M.EscrowState, +step: M.EscrowStep, +err: M.EscrowErr, +st_err: M.EscrowState,
  hfail: {M.eval_escrow_step(st, step) == M.EscErr{err, st_err} : M.EscrowRes}
) -> ({M.vm_ok(M.vm_exec_escrow(st, step)) == False{} : Bool}
      & {M.vm_err(M.vm_exec_escrow(st, step)) == err : M.EscrowErr}
      & {M.vm_state(M.vm_exec_escrow(st, step)) == st : M.EscrowState}
      & {M.vm_payout(M.vm_exec_escrow(st, step)) == 0n : Nat}
      & {M.vm_refund(M.vm_exec_escrow(st, step)) == M.step_sent_amount(step) : Nat}):
  %Equal.sym(M.EscrowRes, M.eval_escrow_step(st, step), M.EscErr{err, st_err}, hfail) :
    {M.vm_ok(M.vm_wrap_res(_, st, M.step_sent_amount(step), True{})) == False{} : Bool}
    & {M.vm_err(M.vm_wrap_res(_, st, M.step_sent_amount(step), True{})) == err : M.EscrowErr}
    & {M.vm_state(M.vm_wrap_res(_, st, M.step_sent_amount(step), True{})) == st : M.EscrowState}
    & {M.vm_payout(M.vm_wrap_res(_, st, M.step_sent_amount(step), True{})) == 0n : Nat}
    & {M.vm_refund(M.vm_wrap_res(_, st, M.step_sent_amount(step), True{})) == M.step_sent_amount(step) : Nat}
  ({==}, ({==}, ({==}, ({==}, {==}))))

def vm_desc_fail_go(res: M.EscrowRes, +st: M.EscrowState, +sent_amt: Nat) ->
  ({M.vm_ok(M.vm_wrap_res(res, st, sent_amt, False{})) == False{} : Bool}
   & {M.vm_state(M.vm_wrap_res(res, st, sent_amt, False{})) == st : M.EscrowState}
   & {M.vm_payout(M.vm_wrap_res(res, st, sent_amt, False{})) == 0n : Nat}
   & {M.vm_refund(M.vm_wrap_res(res, st, sent_amt, False{})) == sent_amt : Nat}):
  match res:
    case M.EscOk{_, _, _}:
      ({==}, ({==}, ({==}, {==})))
    case M.EscErr{_, _}:
      ({==}, ({==}, ({==}, {==})))

def vm_desc_fail_err_h(+st: M.EscrowState, +step: M.EscrowStep, +rcp: Nat, +pay: Nat, +st_ok: M.EscrowState,
  hok: {M.eval_escrow_step(st, step) == M.EscOk{rcp, pay, st_ok} : M.EscrowRes}
) -> {M.vm_err(M.vm_exec_with_desc(st, step, False{})) == M.EErrDescendantFailed{} : M.EscrowErr}:
  %Equal.sym(M.EscrowRes, M.eval_escrow_step(st, step), M.EscOk{rcp, pay, st_ok}, hok) :
    {M.vm_err(M.vm_wrap_res(_, st, M.step_sent_amount(step), False{})) == M.EErrDescendantFailed{} : M.EscrowErr}
  {==}

def Laws.failed_call_or_descendant_rolls_back_all(st, step):
  (err => st_err => hfail => failed_call_h(st, step, err, st_err, hfail),
    (vm_desc_fail_go(M.eval_escrow_step(st, step), st, M.step_sent_amount(step)),
      rcp => pay => st_ok => hok => vm_desc_fail_err_h(st, step, rcp, pay, st_ok, hok)))

# Law 4: descendant_depth_bounded_rollback
def bounded_desc_fail_h(
  +st: M.EscrowState,
  +step: M.EscrowStep,
  +desc_depth: Nat,
  +max_depth: Nat,
  +err: M.EscrowErr,
  +st_err: M.EscrowState,
  hfail: {M.eval_escrow_step(st, step) == M.EscErr{err, st_err} : M.EscrowRes}
) -> ({M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes}
      & {M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
      & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == err : M.EscrowErr}
      & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
      & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
      & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat}):
  %Equal.sym(M.EscrowRes, M.eval_escrow_step(st, step), M.EscErr{err, st_err}, hfail) :
    {M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth)) == M.vm_wrap_res(_, st, M.step_sent_amount(step), True{}) : M.VmExecRes}
    & {M.vm_ok(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == False{} : Bool}
    & {M.vm_err(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == err : M.EscrowErr}
    & {M.vm_state(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == st : M.EscrowState}
    & {M.vm_payout(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == 0n : Nat}
    & {M.vm_refund(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == M.step_sent_amount(step) : Nat}
  ({==}, ({==}, ({==}, ({==}, ({==}, {==})))))

def bounded_desc_exceeds_h(
  +st: M.EscrowState,
  +step: M.EscrowStep,
  +desc_depth: Nat,
  +max_depth: Nat,
  +rcp: Nat,
  +pay: Nat,
  +st_ok: M.EscrowState,
  hok: {M.eval_escrow_step(st, step) == M.EscOk{rcp, pay, st_ok} : M.EscrowRes},
  hgt: {Nat.is_lt(max_depth, desc_depth) == True{} : Bool}
) -> ({M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
      & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.EErrMaxDescendantDepth{} : M.EscrowErr}
      & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
      & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
      & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat}):
  hf = Arith.nat_le_false_of_lt(max_depth, desc_depth, hgt)
  %Equal.sym(M.EscrowRes, M.eval_escrow_step(st, step), M.EscOk{rcp, pay, st_ok}, hok) :
    {M.vm_ok(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == False{} : Bool}
    & {M.vm_err(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == M.EErrMaxDescendantDepth{} : M.EscrowErr}
    & {M.vm_state(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == st : M.EscrowState}
    & {M.vm_payout(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == 0n : Nat}
    & {M.vm_refund(M.vm_wrap_res_bounded(_, st, M.step_sent_amount(step), M.vm_desc_depth_ok(desc_depth, max_depth))) == M.step_sent_amount(step) : Nat}
  %sym_f(Nat.is_le(desc_depth, max_depth), hf) :
    {M.vm_ok(M.vm_wrap_desc_depth(_, st, M.step_sent_amount(step), rcp, pay, st_ok)) == False{} : Bool}
    & {M.vm_err(M.vm_wrap_desc_depth(_, st, M.step_sent_amount(step), rcp, pay, st_ok)) == M.EErrMaxDescendantDepth{} : M.EscrowErr}
    & {M.vm_state(M.vm_wrap_desc_depth(_, st, M.step_sent_amount(step), rcp, pay, st_ok)) == st : M.EscrowState}
    & {M.vm_payout(M.vm_wrap_desc_depth(_, st, M.step_sent_amount(step), rcp, pay, st_ok)) == 0n : Nat}
    & {M.vm_refund(M.vm_wrap_desc_depth(_, st, M.step_sent_amount(step), rcp, pay, st_ok)) == M.step_sent_amount(step) : Nat}
  ({==}, ({==}, ({==}, ({==}, {==}))))

def vm_wrap_res_bounded_true_eq(res: M.EscrowRes, +st: M.EscrowState, +sent_amt: Nat) ->
  {M.vm_wrap_res_bounded(res, st, sent_amt, True{}) == M.vm_wrap_res(res, st, sent_amt, True{}) : M.VmExecRes}:
  match res:
    case M.EscOk{_, _, _}:
      {==}
    case M.EscErr{_, _}:
      {==}

def bounded_desc_within_h(+st: M.EscrowState, +step: M.EscrowStep, +desc_depth: Nat, +max_depth: Nat,
  hle: {Nat.is_le(desc_depth, max_depth) == True{} : Bool}
) -> {M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes}:
  %sym_t(Nat.is_le(desc_depth, max_depth), hle) :
    {M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), _) == M.vm_exec_escrow(st, step) : M.VmExecRes}
  vm_wrap_res_bounded_true_eq(M.eval_escrow_step(st, step), st, M.step_sent_amount(step))

def vm_wrap_res_bounded_false_conserves(res: M.EscrowRes, +st: M.EscrowState, +sent_amt: Nat) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res_bounded(res, st, sent_amt, False{}))),
            Nat.add(M.vm_payout(M.vm_wrap_res_bounded(res, st, sent_amt, False{})),
                    M.vm_refund(M.vm_wrap_res_bounded(res, st, sent_amt, False{}))))
    == Nat.add(M.total_locked_entries(st), sent_amt) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res_bounded(res, st, sent_amt, False{}))) == True{} : Bool})):
  match res:
    case M.EscOk{_, _, _}:
      ({==}, h => h)
    case M.EscErr{_, _}:
      ({==}, h => h)

def bounded_desc_conserves_h(depth_ok: Bool, +st: M.EscrowState, +step: M.EscrowStep) ->
  ({Nat.add(M.total_locked_entries(M.vm_state(M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), depth_ok))),
            Nat.add(M.vm_payout(M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), depth_ok)),
                    M.vm_refund(M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), depth_ok))))
    == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
   & ({M.vaults_match_entries(st) == True{} : Bool} ->
      {M.vaults_match_entries(M.vm_state(M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), depth_ok))) == True{} : Bool})):
  match depth_ok:
    case True{}:
      %Equal.sym(M.VmExecRes,
        M.vm_wrap_res_bounded(M.eval_escrow_step(st, step), st, M.step_sent_amount(step), True{}),
        M.vm_exec_escrow(st, step),
        vm_wrap_res_bounded_true_eq(M.eval_escrow_step(st, step), st, M.step_sent_amount(step))) :
        ({Nat.add(M.total_locked_entries(M.vm_state(_)),
                  Nat.add(M.vm_payout(_), M.vm_refund(_)))
          == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
         & ({M.vaults_match_entries(st) == True{} : Bool} ->
            {M.vaults_match_entries(M.vm_state(_)) == True{} : Bool}))
      vault_keeps_value_step(st, step, True{})
    case False{}:
      vm_wrap_res_bounded_false_conserves(M.eval_escrow_step(st, step), st, M.step_sent_amount(step))

def Laws.descendant_depth_bounded_rollback(st, step, desc_depth, max_depth):
  pair_elim(
    {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))),
             Nat.add(M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)),
                     M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))))
     == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat},
    ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))) == True{} : Bool}),
    (@+err: M.EscrowErr -> @+st_err: M.EscrowState ->
     {M.eval_escrow_step(st, step) == M.EscErr{err, st_err} : M.EscrowRes} ->
     {M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes}
     & {M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
     & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == err : M.EscrowErr}
     & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
     & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
     & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat})
    & (@+rcp: Nat -> @+pay: Nat -> @+st_ok: M.EscrowState ->
       {M.eval_escrow_step(st, step) == M.EscOk{rcp, pay, st_ok} : M.EscrowRes} ->
       {Nat.is_lt(max_depth, desc_depth) == True{} : Bool} ->
       {M.vm_ok(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == False{} : Bool}
       & {M.vm_err(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.EErrMaxDescendantDepth{} : M.EscrowErr}
       & {M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == st : M.EscrowState}
       & {M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == 0n : Nat}
       & {M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)) == M.step_sent_amount(step) : Nat})
    & ({Nat.is_le(desc_depth, max_depth) == True{} : Bool} ->
       {M.vm_exec_bounded_desc(st, step, desc_depth, max_depth) == M.vm_exec_escrow(st, step) : M.VmExecRes})
    & {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))),
               Nat.add(M.vm_payout(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth)),
                       M.vm_refund(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))))
       == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
    & ({M.vaults_match_entries(st) == True{} : Bool} ->
       {M.vaults_match_entries(M.vm_state(M.vm_exec_bounded_desc(st, step, desc_depth, max_depth))) == True{} : Bool}),
    bounded_desc_conserves_h(M.vm_desc_depth_ok(desc_depth, max_depth), st, step),
    h_cons => h_vm =>
      (err => st_err => hfail => bounded_desc_fail_h(st, step, desc_depth, max_depth, err, st_err, hfail),
        (rcp => pay => st_ok => hok => hgt => bounded_desc_exceeds_h(st, step, desc_depth, max_depth, rcp, pay, st_ok, hok, hgt),
          (hle => bounded_desc_within_h(st, step, desc_depth, max_depth, hle),
            (h_cons, h_vm)))))

# Law 5: only_the_maker_reclaims
def only_maker_htlc(st: M.EscrowState, +id: Nat, +maker: Nat, +sender: Nat, +now: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hne: {Nat.is_eq(sender, maker) == False{} : Bool},
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
) -> {M.htlc_reclaim(st, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}}, hfind) :
        {M.htlc_reclaim_step0(_, s, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      %sym_f(Nat.is_eq(sender, maker), hne) :
        {M.htlc_reclaim_step1(_, s, id, maker, amt, exp, now) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      {==}

def only_maker_ptlc(st: M.EscrowState, +with_sig: Bool, +id: Nat, +maker: Nat, +sender: Nat, +now: Nat, +sl: Nat, +sok: Bool,
  +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +dst: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hne: {Nat.is_eq(sender, maker) == False{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}
) -> {M.ptlc_reclaim(st, with_sig, sender, id, now, sl, sok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_reclaim_step0(_, with_sig, s, sender, id, now, sl, sok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      %sym_f(Nat.is_eq(sender, maker), hne) :
        {M.ptlc_reclaim_step1(_, with_sig, hrl, s, id, maker, amt, exp, now, sl, sok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      {==}

def only_maker_stake(st: M.EscrowState, +dp: Bool, +id: Nat, +maker: Nat, +sender: Nat, +now: Nat,
  +amt: Nat, +wa: Nat, +stt: Nat, +rvt: Nat, +exp: Nat,
  hne: {Nat.is_eq(sender, maker) == False{} : Bool},
  hnd: {M.stakes_no_dup(M.st_stakes(st)) == True{} : Bool},
  hfind: {M.stakes_find_by_id(M.st_stakes(st), id) == Some{M.StkRec{id, maker, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>}
) -> {M.stake_cancel(st, dp, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      hnone = stakes_find_other_owner_none(ss, id, maker, sender, amt, wa, stt, rvt, exp, hne, hnd, hfind)
      %Equal.sym(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, sender, id), None{}, hnone) :
        {M.stake_cancel_step0(_, dp, s, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def only_maker_plasma(st: M.EscrowState, +id: Nat, +maker: Nat, +sender: Nat, +now: Nat,
  +amt: Nat, +eh: Nat, +ben: Nat,
  hne: {Nat.is_eq(sender, maker) == False{} : Bool},
  hnd: {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool},
  hfind: {M.fusions_find_by_id(M.st_fusions(st), id) == Some{M.FusRec{id, maker, amt, eh, ben}} : Maybe<&2, M.FusionEntry>}
) -> {M.plasma_cancel_fuse(st, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      hnone = fusions_find_other_owner_none(fs, id, maker, sender, amt, eh, ben, hne, hnd, hfind)
      %Equal.sym(Maybe<&2, M.FusionEntry>, M.fusions_find(fs, sender, id), None{}, hnone) :
        {M.plasma_cancel_step0(_, s, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def Laws.only_the_maker_reclaims(st, id, maker, sender, now, with_sig, sig_len, sig_ok, dp, hne):
  dup_k(Bool, Nat.is_eq(sender, maker), False{},
    (@+tk: Nat -> @+amt: Nat -> @+exp: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
     {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
     {M.htlc_reclaim(st, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
    & (@+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+dst: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
       {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
       {M.ptlc_reclaim(st, with_sig, sender, id, now, sig_len, sig_ok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
    & (@+amt: Nat -> @+wa: Nat -> @+stt: Nat -> @+rvt: Nat -> @+exp: Nat ->
       {M.stakes_no_dup(M.st_stakes(st)) == True{} : Bool} ->
       {M.stakes_find_by_id(M.st_stakes(st), id) == Some{M.StkRec{id, maker, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>} ->
       {M.stake_cancel(st, dp, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes})
    & (@+amt: Nat -> @+eh: Nat -> @+ben: Nat ->
       {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool} ->
       {M.fusions_find_by_id(M.st_fusions(st), id) == Some{M.FusRec{id, maker, amt, eh, ben}} : Maybe<&2, M.FusionEntry>} ->
       {M.plasma_cancel_fuse(st, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes}),
    hne)(hn1 => hn234 =>
      dup_k(Bool, Nat.is_eq(sender, maker), False{},
        (@+tk: Nat -> @+amt: Nat -> @+exp: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
         {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
         {M.htlc_reclaim(st, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
        & (@+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+dst: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
           {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
           {M.ptlc_reclaim(st, with_sig, sender, id, now, sig_len, sig_ok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
        & (@+amt: Nat -> @+wa: Nat -> @+stt: Nat -> @+rvt: Nat -> @+exp: Nat ->
           {M.stakes_no_dup(M.st_stakes(st)) == True{} : Bool} ->
           {M.stakes_find_by_id(M.st_stakes(st), id) == Some{M.StkRec{id, maker, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>} ->
           {M.stake_cancel(st, dp, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes})
        & (@+amt: Nat -> @+eh: Nat -> @+ben: Nat ->
           {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool} ->
           {M.fusions_find_by_id(M.st_fusions(st), id) == Some{M.FusRec{id, maker, amt, eh, ben}} : Maybe<&2, M.FusionEntry>} ->
           {M.plasma_cancel_fuse(st, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes}),
        hn234)(hn2 => hn34 =>
          dup_k(Bool, Nat.is_eq(sender, maker), False{},
            (@+tk: Nat -> @+amt: Nat -> @+exp: Nat -> @+ht: Nat -> @+kms: Nat -> @+hl: Nat ->
             {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, maker, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>} ->
             {M.htlc_reclaim(st, sender, id, now) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
            & (@+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+dst: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
               {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, dst, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
               {M.ptlc_reclaim(st, with_sig, sender, id, now, sig_len, sig_ok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes})
            & (@+amt: Nat -> @+wa: Nat -> @+stt: Nat -> @+rvt: Nat -> @+exp: Nat ->
               {M.stakes_no_dup(M.st_stakes(st)) == True{} : Bool} ->
               {M.stakes_find_by_id(M.st_stakes(st), id) == Some{M.StkRec{id, maker, amt, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>} ->
               {M.stake_cancel(st, dp, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes})
            & (@+amt: Nat -> @+eh: Nat -> @+ben: Nat ->
               {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool} ->
               {M.fusions_find_by_id(M.st_fusions(st), id) == Some{M.FusRec{id, maker, amt, eh, ben}} : Maybe<&2, M.FusionEntry>} ->
               {M.plasma_cancel_fuse(st, sender, id, now) == M.EscErr{M.EErrDataNonExistent{}, st} : M.EscrowRes}),
            hn34)(hn3 => hn4 =>
              (tk => amt => exp => ht => kms => hl => hf => only_maker_htlc(st, id, maker, sender, now, tk, amt, exp, ht, kms, hl, hn1, hf),
                (amt => exp => pt => pl => dst => hrl => rpt => rpl => hf => only_maker_ptlc(st, with_sig, id, maker, sender, now, sig_len, sig_ok, amt, exp, pt, pl, dst, hrl, rpt, rpl, hn2, hf),
                  (amt => wa => stt => rvt => exp => hnd => hf => only_maker_stake(st, dp, id, maker, sender, now, amt, wa, stt, rvt, exp, hn3, hnd, hf),
                    amt => eh => ben => hnd => hf => only_maker_plasma(st, id, maker, sender, now, amt, eh, ben, hn4, hnd, hf)))))))

# Law 1 (continued): Multi-step conservation & Law 1 proof assembly
law add_acc_step:
  for +l0: Nat
  for +l1: Nat
  for +l2: Nat
  for +d: Nat
  for +p1: Nat
  for +r1: Nat
  for +ain: Nat
  for +ap: Nat
  for +ar: Nat
  for +bi: Nat
  for +bp: Nat
  for +br: Nat
  for hstep: {Nat.add(l1, Nat.add(p1, r1)) == Nat.add(l0, d) : Nat}
  for hacc: {Nat.add(l0, Nat.add(ap, ar)) == Nat.add(l0, Nat.add(ap, ar)) : Nat}
  {Nat.add(Nat.add(l1, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), 0n) ==
   Nat.add(Nat.add(l0, Nat.add(ap, ar)), d) : Nat}

def add_acc_step(l0, l1, l2, d, p1, r1, ain, ap, ar, bi, bp, br, hstep, hacc):
  # (l1 + ((ap+p1) + (ar+r1))) + 0 == l1 + ((ap+ar) + (p1+r1)) == (l1+(p1+r1)) + (ap+ar) == (l0+d) + (ap+ar) == (l0 + (ap+ar)) + d
  e0 = Arith.add_zero_r(Nat.add(l1, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))))
  e_swap = Equal.trans(Nat,
    Nat.add(Nat.add(ap, p1), Nat.add(ar, r1)),
    Nat.add(ap, Nat.add(ar, Nat.add(p1, r1))),
    Nat.add(Nat.add(ap, ar), Nat.add(p1, r1)),
    Equal.trans(Nat, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1)), Nat.add(ap, Nat.add(p1, Nat.add(ar, r1))), Nat.add(ap, Nat.add(ar, Nat.add(p1, r1))),
      Arith.add_assoc(ap, p1, Nat.add(ar, r1)),
      cong(Nat, Nat, Nat.add(p1, Nat.add(ar, r1)), Nat.add(ar, Nat.add(p1, r1)), x => Nat.add(ap, x), add_comm_mid(p1, ar, r1))),
    Equal.sym(Nat, Nat.add(Nat.add(ap, ar), Nat.add(p1, r1)), Nat.add(ap, Nat.add(ar, Nat.add(p1, r1))), Arith.add_assoc(ap, ar, Nat.add(p1, r1))))
  e1 = cong(Nat, Nat, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1)), Nat.add(Nat.add(ap, ar), Nat.add(p1, r1)), x => Nat.add(l1, x), e_swap)
  e2 = Equal.trans(Nat,
    Nat.add(l1, Nat.add(Nat.add(ap, ar), Nat.add(p1, r1))),
    Nat.add(Nat.add(ap, ar), Nat.add(l1, Nat.add(p1, r1))),
    Nat.add(Nat.add(ap, ar), Nat.add(l0, d)),
    add_comm_mid(l1, Nat.add(ap, ar), Nat.add(p1, r1)),
    cong(Nat, Nat, Nat.add(l1, Nat.add(p1, r1)), Nat.add(l0, d), x => Nat.add(Nat.add(ap, ar), x), hstep))
  e3 = Equal.trans(Nat,
    Nat.add(Nat.add(ap, ar), Nat.add(l0, d)),
    Nat.add(l0, Nat.add(Nat.add(ap, ar), d)),
    Nat.add(Nat.add(l0, Nat.add(ap, ar)), d),
    add_comm_mid(Nat.add(ap, ar), l0, d),
    Equal.sym(Nat, Nat.add(Nat.add(l0, Nat.add(ap, ar)), d), Nat.add(l0, Nat.add(Nat.add(ap, ar), d)), Arith.add_assoc(l0, Nat.add(ap, ar), d)))
  Equal.trans(Nat, Nat.add(Nat.add(l1, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), 0n),
    Nat.add(l1, Nat.add(Nat.add(ap, ar), Nat.add(p1, r1))), Nat.add(Nat.add(l0, Nat.add(ap, ar)), d),
    Equal.trans(Nat, Nat.add(Nat.add(l1, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), 0n),
      Nat.add(l1, Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), Nat.add(l1, Nat.add(Nat.add(ap, ar), Nat.add(p1, r1))), e0, e1),
    Equal.trans(Nat, Nat.add(l1, Nat.add(Nat.add(ap, ar), Nat.add(p1, r1))),
      Nat.add(Nat.add(ap, ar), Nat.add(l0, d)), Nat.add(Nat.add(l0, Nat.add(ap, ar)), d), e2, e3))

law vm_exec_steps_go_inv:
  for steps: List<&2, M.EscrowStep>
  for +st: M.EscrowState
  for +init_l: Nat
  for +ain: Nat
  for +ap: Nat
  for +ar: Nat
  for hinv: {Nat.add(M.total_locked_entries(st), Nat.add(ap, ar)) == Nat.add(init_l, ain) : Nat}
  {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps_go(steps, st, ain, ap, ar))),
           Nat.add(M.vmb_paid(M.vm_exec_steps_go(steps, st, ain, ap, ar)),
                   M.vmb_refunded(M.vm_exec_steps_go(steps, st, ain, ap, ar))))
   == Nat.add(init_l, M.vmb_in(M.vm_exec_steps_go(steps, st, ain, ap, ar))) : Nat}
  & ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps_go(steps, st, ain, ap, ar))) == True{} : Bool})

def vm_exec_steps_go_inv(steps, st, init_l, ain, ap, ar, hinv):
  match steps:
    case Nil{}:
      (hinv, h => h)
    case +s <> +rest:
      +r = M.vm_exec_escrow(st, s)
      +st1 = M.vm_state(r)
      +d = M.step_sent_amount(s)
      +p1 = M.vm_payout(r)
      +r1 = M.vm_refund(r)
      pair_elim(
        {Nat.add(M.total_locked_entries(st1), Nat.add(p1, r1)) == Nat.add(M.total_locked_entries(st), d) : Nat},
        ({M.vaults_match_entries(st) == True{} : Bool} -> {M.vaults_match_entries(st1) == True{} : Bool}),
        {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))),
                 Nat.add(M.vmb_paid(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1))),
                         M.vmb_refunded(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))))
         == Nat.add(init_l, M.vmb_in(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) : Nat}
        & ({M.vaults_match_entries(st) == True{} : Bool} ->
           {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) == True{} : Bool}),
        vault_keeps_value_step(st, s, True{}),
        hstep => hvm1 =>
          e_next = Equal.trans(Nat,
            Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))),
            Nat.add(Nat.add(M.total_locked_entries(st), Nat.add(ap, ar)), d),
            Nat.add(init_l, Nat.add(ain, d)),
            Equal.trans(Nat,
              Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))),
              Nat.add(Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), 0n),
              Nat.add(Nat.add(M.total_locked_entries(st), Nat.add(ap, ar)), d),
              Equal.sym(Nat, Nat.add(Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))), 0n),
                Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))),
                Arith.add_zero_r(Nat.add(M.total_locked_entries(st1), Nat.add(Nat.add(ap, p1), Nat.add(ar, r1))))),
              add_acc_step(M.total_locked_entries(st), M.total_locked_entries(st1), 0n, d, p1, r1, ain, ap, ar, 0n, 0n, 0n, hstep, {==})),
            Equal.trans(Nat,
              Nat.add(Nat.add(M.total_locked_entries(st), Nat.add(ap, ar)), d),
              Nat.add(Nat.add(init_l, ain), d),
              Nat.add(init_l, Nat.add(ain, d)),
              cong(Nat, Nat, Nat.add(M.total_locked_entries(st), Nat.add(ap, ar)), Nat.add(init_l, ain), x => Nat.add(x, d), hinv),
              Arith.add_assoc(init_l, ain, d)))
          pair_elim(
            {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))),
                     Nat.add(M.vmb_paid(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1))),
                             M.vmb_refunded(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))))
             == Nat.add(init_l, M.vmb_in(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) : Nat},
            ({M.vaults_match_entries(st1) == True{} : Bool} ->
             {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) == True{} : Bool}),
            {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))),
                     Nat.add(M.vmb_paid(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1))),
                             M.vmb_refunded(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))))
             == Nat.add(init_l, M.vmb_in(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) : Nat}
            & ({M.vaults_match_entries(st) == True{} : Bool} ->
               {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps_go(rest, st1, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1)))) == True{} : Bool}),
            vm_exec_steps_go_inv(rest, st1, init_l, Nat.add(ain, d), Nat.add(ap, p1), Nat.add(ar, r1), e_next),
            ih_c => ih_v => (ih_c, h => ih_v(hvm1(h)))))

def Laws.vault_keeps_value(st, step, desc_ok, steps):
  pair_elim(
    {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))),
             Nat.add(M.vm_payout(M.vm_exec_with_desc(st, step, desc_ok)),
                     M.vm_refund(M.vm_exec_with_desc(st, step, desc_ok))))
     == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat},
    ({M.vaults_match_entries(st) == True{} : Bool} ->
     {M.vaults_match_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))) == True{} : Bool}),
    {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))),
             Nat.add(M.vm_payout(M.vm_exec_with_desc(st, step, desc_ok)),
                     M.vm_refund(M.vm_exec_with_desc(st, step, desc_ok))))
     == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
    & ({M.vaults_match_entries(st) == True{} : Bool} ->
       {M.vaults_match_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))) == True{} : Bool})
    & {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps(steps, st))),
               Nat.add(M.vmb_paid(M.vm_exec_steps(steps, st)),
                       M.vmb_refunded(M.vm_exec_steps(steps, st))))
       == Nat.add(M.total_locked_entries(st), M.vmb_in(M.vm_exec_steps(steps, st))) : Nat}
    & ({M.vaults_match_entries(st) == True{} : Bool} ->
       {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps(steps, st))) == True{} : Bool}),
    vault_keeps_value_step(st, step, desc_ok),
    h_sc => h_sv =>
      pair_elim(
        {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps(steps, st))),
                 Nat.add(M.vmb_paid(M.vm_exec_steps(steps, st)),
                         M.vmb_refunded(M.vm_exec_steps(steps, st))))
         == Nat.add(M.total_locked_entries(st), M.vmb_in(M.vm_exec_steps(steps, st))) : Nat},
        ({M.vaults_match_entries(st) == True{} : Bool} ->
         {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps(steps, st))) == True{} : Bool}),
        {Nat.add(M.total_locked_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))),
                 Nat.add(M.vm_payout(M.vm_exec_with_desc(st, step, desc_ok)),
                         M.vm_refund(M.vm_exec_with_desc(st, step, desc_ok))))
         == Nat.add(M.total_locked_entries(st), M.step_sent_amount(step)) : Nat}
        & ({M.vaults_match_entries(st) == True{} : Bool} ->
           {M.vaults_match_entries(M.vm_state(M.vm_exec_with_desc(st, step, desc_ok))) == True{} : Bool})
        & {Nat.add(M.total_locked_entries(M.vmb_state(M.vm_exec_steps(steps, st))),
                   Nat.add(M.vmb_paid(M.vm_exec_steps(steps, st)),
                           M.vmb_refunded(M.vm_exec_steps(steps, st))))
           == Nat.add(M.total_locked_entries(st), M.vmb_in(M.vm_exec_steps(steps, st))) : Nat}
        & ({M.vaults_match_entries(st) == True{} : Bool} ->
           {M.vaults_match_entries(M.vmb_state(M.vm_exec_steps(steps, st))) == True{} : Bool}),
        vm_exec_steps_go_inv(steps, st, M.total_locked_entries(st), 0n, 0n, 0n, {==}),
        h_mc => h_mv => (h_sc, (h_sv, (h_mc, h_mv)))))

# =============================================================================
# Section 3: Group 2 Proofs — HTLC Laws (7-10) + Pay-Once Helpers
# =============================================================================

# Law 7: htlc_create_validates_params_and_expiry
def htlc_create_bad_ht(+st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +ap: Nat, +now: Nat, +exp: Nat, +ht: Nat, +ll: Nat, +kms: Nat, +hl: Nat,
  hge: {Nat.is_le(2n, ht) == True{} : Bool}
) -> {M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, ll, kms, hl) == M.EscErr{M.EErrInvalidHashType{}, st} : M.EscrowRes}:
  h_lt = Equal.trans(Bool, Nat.is_lt(1n, ht), Nat.is_le(2n, ht), True{}, Arith.nat_lt_to_succ_le(1n, ht), hge)
  hf = Arith.nat_le_false_of_lt(1n, ht, h_lt)
  %sym_f(Nat.is_le(ht, 1n), hf) :
    {M.htlc_create_step1(_, st, id, mk, tk, 1n+ap, now, exp, ht, ll, kms, hl) == M.EscErr{M.EErrInvalidHashType{}, st} : M.EscrowRes}
  {==}

def htlc_create_bad_len(+st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +ap: Nat, +now: Nat, +exp: Nat, +ht: Nat, +ll: Nat, +kms: Nat, +hl: Nat,
  hht: {M.htlc_hash_type_ok(ht) == True{} : Bool}, hne: {Nat.is_eq(ll, 32n) == False{} : Bool}
) -> {M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, ll, kms, hl) == M.EscErr{M.EErrInvalidHashDigest{}, st} : M.EscrowRes}:
  %sym_t(M.htlc_hash_type_ok(ht), hht) :
    {M.htlc_create_step1(_, st, id, mk, tk, 1n+ap, now, exp, ht, ll, kms, hl) == M.EscErr{M.EErrInvalidHashDigest{}, st} : M.EscrowRes}
  %sym_f(Nat.is_eq(ll, 32n), hne) :
    {M.htlc_create_step2(_, st, id, mk, tk, 1n+ap, now, exp, ht, kms, hl) == M.EscErr{M.EErrInvalidHashDigest{}, st} : M.EscrowRes}
  {==}

def htlc_create_zero_amt(+st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hht: {M.htlc_hash_type_ok(ht) == True{} : Bool}
) -> {M.htlc_create(st, id, mk, tk, 0n, now, exp, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidTokenOrAmount{}, st} : M.EscrowRes}:
  %sym_t(M.htlc_hash_type_ok(ht), hht) :
    {M.htlc_create_step1(_, st, id, mk, tk, 0n, now, exp, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidTokenOrAmount{}, st} : M.EscrowRes}
  {==}

def htlc_create_bad_exp(+st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +ap: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hht: {M.htlc_hash_type_ok(ht) == True{} : Bool}, hle: {Nat.is_le(exp, now) == True{} : Bool}
) -> {M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidExpirationTime{}, st} : M.EscrowRes}:
  %sym_t(M.htlc_hash_type_ok(ht), hht) :
    {M.htlc_create_step1(_, st, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl) == M.EscErr{M.EErrInvalidExpirationTime{}, st} : M.EscrowRes}
  hf = Arith.nat_lt_false_of_le(now, exp, hle)
  %sym_f(Nat.is_lt(now, exp), hf) :
    {M.htlc_create_step4(_, st, id, mk, tk, 1n+ap, exp, ht, kms, hl) == M.EscErr{M.EErrInvalidExpirationTime{}, st} : M.EscrowRes}
  {==}

def htlc_find_head_eq(+id: Nat, +e: M.HtlcEntry, +rest: List<&2, M.HtlcEntry>) ->
  {M.pick_maybe_htlc(Nat.is_eq(id, id), e, M.htlcs_find(rest, id)) == Some{e} : Maybe<&2, M.HtlcEntry>}:
  %sym_t(Nat.is_eq(id, id), Arith.nat_eq_refl(id)) : {M.pick_maybe_htlc(_, e, M.htlcs_find(rest, id)) == Some{e} : Maybe<&2, M.HtlcEntry>}
  {==}

def htlc_create_ok_clean(st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +ap: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat,
  hht: {M.htlc_hash_type_ok(ht) == True{} : Bool},
  hlt: {Nat.is_lt(now, exp) == True{} : Bool},
  hnh: {M.htlcs_has(M.st_htlcs(st), id) == False{} : Bool}
) -> ({M.esc_is_ok(M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl)) == True{} : Bool}
      & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl))), id)
         == Some{M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
      & ({M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool} ->
         {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create(st, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl)))) == True{} : Bool})):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(M.htlc_hash_type_ok(ht), hht) :
        {M.esc_is_ok(M.htlc_create_step1(_, s, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl)) == True{} : Bool}
        & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create_step1(_, s, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl))), id)
           == Some{M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
        & ({M.htlcs_no_dup(hs) == True{} : Bool} ->
           {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create_step1(_, s, id, mk, tk, 1n+ap, now, exp, ht, 32n, kms, hl)))) == True{} : Bool})
      %sym_t(Nat.is_lt(now, exp), hlt) :
        {M.esc_is_ok(M.htlc_create_step4(_, s, id, mk, tk, 1n+ap, exp, ht, kms, hl)) == True{} : Bool}
        & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create_step4(_, s, id, mk, tk, 1n+ap, exp, ht, kms, hl))), id)
           == Some{M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
        & ({M.htlcs_no_dup(hs) == True{} : Bool} ->
           {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create_step4(_, s, id, mk, tk, 1n+ap, exp, ht, kms, hl)))) == True{} : Bool})
      dup_k(Bool, M.htlcs_has(hs, id), False{},
        {M.esc_is_ok(M.htlc_create_step5(Bool.not(M.htlcs_has(hs, id)), s, id, mk, tk, 1n+ap, exp, ht, kms, hl)) == True{} : Bool}
        & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create_step5(Bool.not(M.htlcs_has(hs, id)), s, id, mk, tk, 1n+ap, exp, ht, kms, hl))), id)
           == Some{M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
        & ({M.htlcs_no_dup(hs) == True{} : Bool} ->
           {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create_step5(Bool.not(M.htlcs_has(hs, id)), s, id, mk, tk, 1n+ap, exp, ht, kms, hl)))) == True{} : Bool}),
        hnh)(hnh1 => hnh2 =>
          %sym_f(M.htlcs_has(hs, id), hnh1) :
            {M.esc_is_ok(M.htlc_create_step5(Bool.not(_), s, id, mk, tk, 1n+ap, exp, ht, kms, hl)) == True{} : Bool}
            & {M.htlcs_find(M.st_htlcs(M.esc_state(M.htlc_create_step5(Bool.not(_), s, id, mk, tk, 1n+ap, exp, ht, kms, hl))), id)
               == Some{M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
            & ({M.htlcs_no_dup(hs) == True{} : Bool} ->
               {M.htlcs_no_dup(M.st_htlcs(M.esc_state(M.htlc_create_step5(Bool.not(_), s, id, mk, tk, 1n+ap, exp, ht, kms, hl)))) == True{} : Bool})
          ({==},
            (htlc_find_head_eq(id, M.HtlcRec{id, mk, tk, 1n+ap, exp, ht, kms, hl}, hs),
             hnd => Arith.bool_and_intro(Bool.not(M.htlcs_has(hs, id)), M.htlcs_no_dup(hs),
               bool_not_true(M.htlcs_has(hs, id), hnh2), hnd))))

def Laws.htlc_create_validates_params_and_expiry(st, id, maker, taker, amt_p, now, expiry, ht, lock_len, kms, hl):
  (hge => htlc_create_bad_ht(st, id, maker, taker, amt_p, now, expiry, ht, lock_len, kms, hl, hge),
    (hht => hne => htlc_create_bad_len(st, id, maker, taker, amt_p, now, expiry, ht, lock_len, kms, hl, hht, hne),
      (hht => htlc_create_zero_amt(st, id, maker, taker, now, expiry, ht, kms, hl, hht),
        (hht => hle => htlc_create_bad_exp(st, id, maker, taker, amt_p, now, expiry, ht, kms, hl, hht, hle),
          hht => hlt => hnh => htlc_create_ok_clean(st, id, maker, taker, amt_p, now, expiry, ht, kms, hl, hht, hlt, hnh)))))

# Law 8: unlock_pays_once (inversion of htlc_unlock == EscOk -> st_htlcs(st1) == htlcs_delete(hs, id))
def htlc_unlock_ok_inv_5(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step5(b, st, snd, id, tk, amt) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b st:
    case False{} s:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(s), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrInvalidPreimage{}, s, rcp, pay, st1, hok))
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      Equal.sym(List<&2, M.HtlcEntry>, M.htlcs_delete(hs, id), M.st_htlcs(st1),
        cong(M.EscrowRes, List<&2, M.HtlcEntry>,
          M.EscOk{M.htlc_unlock_recipient(snd, tk), amt, M.EState{Nat.sub(hv, amt), M.htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs}},
          M.EscOk{rcp, pay, st1}, r => M.st_htlcs(M.esc_state(r)), hok))

def htlc_unlock_ok_inv_4(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +ph: Nat, +hl: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step4(b, st, snd, id, tk, amt, ph, hl) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrInvalidPreimage{}, st, rcp, pay, st1, hok))
    case True{}:
      htlc_unlock_ok_inv_5(M.htlc_hash_matches(ph, hl), st, snd, id, tk, amt, rcp, pay, st1, hok)

def htlc_unlock_ok_inv_3(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step3(b, st, snd, id, tk, amt, kms, hl, plen, ph) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrExpired{}, st, rcp, pay, st1, hok))
    case True{}:
      htlc_unlock_ok_inv_4(Nat.is_le(plen, kms), st, snd, id, tk, amt, ph, hl, rcp, pay, st1, hok)

def htlc_unlock_ok_inv_2(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +exp: Nat, +kms: Nat, +hl: Nat, +now: Nat, +plen: Nat, +ph: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step2(b, st, snd, id, tk, amt, exp, kms, hl, now, plen, ph) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrPermissionDenied{}, st, rcp, pay, st1, hok))
    case True{}:
      htlc_unlock_ok_inv_3(M.htlc_unlock_window(now, exp), st, snd, id, tk, amt, kms, hl, plen, ph, rcp, pay, st1, hok)

def htlc_unlock_ok_inv_1(found: Maybe<&2, M.HtlcEntry>, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +plen: Nat, +ph: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step1(found, st, snd, id, now, plen, ph) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match found:
    case None{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrDataNonExistent{}, st, rcp, pay, st1, hok))
    case Some{M.HtlcRec{_, _, +tk, +amt, +exp, _, +kms, +hl}}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          htlc_unlock_ok_inv_2(Bool.or(M.proxies_allowed(pxy, tk), Nat.is_eq(snd, tk)),
            M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, tk, amt, exp, kms, hl, now, plen, ph, rcp, pay, st1, hok)

def htlc_unlock_ok_inv_0(b: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +plen: Nat, +ph: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_unlock_step0(b, st, snd, id, now, plen, ph) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrInvalidPreimage{}, st, rcp, pay, st1, hok))
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          htlc_unlock_ok_inv_1(M.htlcs_find(hs, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, plen, ph, rcp, pay, st1, hok)

def htlc_missing_unlock(st1: M.EscrowState, +dp2: Bool, +s2: Nat, +id: Nat, +now2: Nat, +plen2: Nat, +ph2: Nat,
  hnone: {M.htlcs_find(M.st_htlcs(st1), id) == None{} : Maybe<&2, M.HtlcEntry>},
  hsend: {M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool}
) -> {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(M.htlc_post_dp_len_ok(dp2, plen2), hsend) :
        {M.htlc_unlock_step0(_, s, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), None{}, hnone) :
        {M.htlc_unlock_step1(_, s, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def htlc_missing_unlock_pay0_go(ok: Bool, st1: M.EscrowState, +s2: Nat, +id: Nat, +now2: Nat, +plen2: Nat, +ph2: Nat,
  hnone: {M.htlcs_find(M.st_htlcs(st1), id) == None{} : Maybe<&2, M.HtlcEntry>}
) -> {M.esc_payout(M.htlc_unlock_step0(ok, st1, s2, id, now2, plen2, ph2)) == 0n : Nat}:
  match ok st1:
    case False{} s:
      {==}
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), None{}, hnone) :
        {M.esc_payout(M.htlc_unlock_step1(_, s, s2, id, now2, plen2, ph2)) == 0n : Nat}
      {==}

def htlc_missing_reclaim(st1: M.EscrowState, +s2: Nat, +id: Nat, +now2: Nat,
  hnone: {M.htlcs_find(M.st_htlcs(st1), id) == None{} : Maybe<&2, M.HtlcEntry>}
) -> {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), None{}, hnone) :
        {M.htlc_reclaim_step0(_, s, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def htlc_unlock_pays_once_h(
  +st: M.EscrowState, +dp1: Bool, +dp2: Bool, +s1: Nat, +s2: Nat, +id: Nat, +now1: Nat, +now2: Nat,
  +plen1: Nat, +plen2: Nat, +ph1: Nat, +ph2: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hnd: {M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool},
  hok: {M.htlc_unlock(st, dp1, s1, id, now1, plen1, ph1) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> (({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
       {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
      & {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
      & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}
      & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}):
  e_del = htlc_unlock_ok_inv_0(M.htlc_post_dp_len_ok(dp1, plen1), st, s1, id, now1, plen1, ph1, rcp, pay, st1, hok)
  hnone = Equal.trans(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), M.htlcs_find(M.htlcs_delete(M.st_htlcs(st), id), id), None{},
    cong(List<&2, M.HtlcEntry>, Maybe<&2, M.HtlcEntry>, M.st_htlcs(st1), M.htlcs_delete(M.st_htlcs(st), id), xs => M.htlcs_find(xs, id), e_del),
    htlcs_find_after_del(M.st_htlcs(st), id, hnd))
  dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
    ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
     {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
    & {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
    & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}
    & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat},
    hnone)(hn1 => hn234 =>
      dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
        ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
         {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
        & {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
        & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}
        & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat},
        hn234)(hn2 => hn34 =>
          dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
            ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
             {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
            & {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
            & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}
            & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat},
            hn34)(hn3 => hn4 =>
              (hs => htlc_missing_unlock(st1, dp2, s2, id, now2, plen2, ph2, hn1, hs),
                (htlc_missing_reclaim(st1, s2, id, now2, hn2),
                  (htlc_missing_unlock_pay0_go(M.htlc_post_dp_len_ok(dp2, plen2), st1, s2, id, now2, plen2, ph2, hn3),
                    cong(M.EscrowRes, Nat, M.htlc_reclaim(st1, s2, id, now2), M.EscErr{M.EErrDataNonExistent{}, st1}, M.esc_payout,
                      htlc_missing_reclaim(st1, s2, id, now2, hn4))))))))

# Law 9: htlc_reclaim_pays_once
def htlc_reclaim_ok_inv_2(due: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_reclaim_step2(due, st, id, mk, amt) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match due st:
    case False{} s:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(s), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrReclaimNotDue{}, s, rcp, pay, st1, hok))
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      Equal.sym(List<&2, M.HtlcEntry>, M.htlcs_delete(hs, id), M.st_htlcs(st1),
        cong(M.EscrowRes, List<&2, M.HtlcEntry>,
          M.EscOk{mk, amt, M.EState{Nat.sub(hv, amt), M.htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs}},
          M.EscOk{rcp, pay, st1}, r => M.st_htlcs(M.esc_state(r)), hok))

def htlc_reclaim_ok_inv_1(b: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +now: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_reclaim_step1(b, st, id, mk, amt, exp, now) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrPermissionDenied{}, st, rcp, pay, st1, hok))
    case True{}:
      htlc_reclaim_ok_inv_2(M.htlc_reclaim_window(now, exp), st, id, mk, amt, rcp, pay, st1, hok)

def htlc_reclaim_ok_inv_0(found: Maybe<&2, M.HtlcEntry>, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_reclaim_step0(found, st, snd, id, now) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match found:
    case None{}:
      Arith.absurd({M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>},
        esc_err_ne_ok(M.EErrDataNonExistent{}, st, rcp, pay, st1, hok))
    case Some{M.HtlcRec{_, +mk, _, +amt, +exp, _, _, _}}:
      htlc_reclaim_ok_inv_1(M.htlc_reclaim_maker_ok(snd, mk), st, id, mk, amt, exp, now, rcp, pay, st1, hok)

def htlc_reclaim_ok_inv(st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.htlc_reclaim(st, snd, id, now) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_htlcs(st1) == M.htlcs_delete(M.st_htlcs(st), id) : List<&2, M.HtlcEntry>}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      htlc_reclaim_ok_inv_0(M.htlcs_find(hs, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, rcp, pay, st1, hok)

def htlc_reclaim_pays_once_h(
  +st: M.EscrowState, +s1: Nat, +s2: Nat, +dp2: Bool, +id: Nat, +now1: Nat, +now2: Nat,
  +plen2: Nat, +ph2: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hnd: {M.htlcs_no_dup(M.st_htlcs(st)) == True{} : Bool},
  hok: {M.htlc_reclaim(st, s1, id, now1) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> ({M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
      & ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
         {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
      & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}
      & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat}):
  e_del = htlc_reclaim_ok_inv(st, s1, id, now1, rcp, pay, st1, hok)
  hnone = Equal.trans(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), M.htlcs_find(M.htlcs_delete(M.st_htlcs(st), id), id), None{},
    cong(List<&2, M.HtlcEntry>, Maybe<&2, M.HtlcEntry>, M.st_htlcs(st1), M.htlcs_delete(M.st_htlcs(st), id), xs => M.htlcs_find(xs, id), e_del),
    htlcs_find_after_del(M.st_htlcs(st), id, hnd))
  dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
    {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
    & ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
       {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
    & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}
    & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat},
    hnone)(hn1 => hn234 =>
      dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
        {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
        & ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
           {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
        & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}
        & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat},
        hn234)(hn2 => hn34 =>
          dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st1), id), None{},
            {M.htlc_reclaim(st1, s2, id, now2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
            & ({M.htlc_post_dp_len_ok(dp2, plen2) == True{} : Bool} ->
               {M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
            & {M.esc_payout(M.htlc_reclaim(st1, s2, id, now2)) == 0n : Nat}
            & {M.esc_payout(M.htlc_unlock(st1, dp2, s2, id, now2, plen2, ph2)) == 0n : Nat},
            hn34)(hn3 => hn4 =>
              (htlc_missing_reclaim(st1, s2, id, now2, hn1),
                (hs => htlc_missing_unlock(st1, dp2, s2, id, now2, plen2, ph2, hn2, hs),
                  (cong(M.EscrowRes, Nat, M.htlc_reclaim(st1, s2, id, now2), M.EscErr{M.EErrDataNonExistent{}, st1}, M.esc_payout,
                     htlc_missing_reclaim(st1, s2, id, now2, hn3)),
                    htlc_missing_unlock_pay0_go(M.htlc_post_dp_len_ok(dp2, plen2), st1, s2, id, now2, plen2, ph2, hn4)))))))

# Law 10: htlc_unlock_requires_valid_preimage_size_and_hash
def htlc_unlock_at_step4(st: M.EscrowState, +dp: Bool, +snd: Nat, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat,
  hsend: {M.htlc_post_dp_len_ok(dp, plen) == True{} : Bool},
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>},
  hpxy: {Bool.or(M.proxies_allowed(M.st_proxies(st), tk), Nat.is_eq(snd, tk)) == True{} : Bool},
  hwin: {Nat.is_lt(now, exp) == True{} : Bool}
) -> {M.htlc_unlock(st, dp, snd, id, now, plen, ph) == M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, ph, hl) : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(M.htlc_post_dp_len_ok(dp, plen), hsend) :
        {M.htlc_unlock_step0(_, s, snd, id, now, plen, ph) == M.htlc_unlock_step4(Nat.is_le(plen, kms), s, snd, id, tk, amt, ph, hl) : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}}, hfind) :
        {M.htlc_unlock_step1(_, s, snd, id, now, plen, ph) == M.htlc_unlock_step4(Nat.is_le(plen, kms), s, snd, id, tk, amt, ph, hl) : M.EscrowRes}
      %sym_t(Bool.or(M.proxies_allowed(pxy, tk), Nat.is_eq(snd, tk)), hpxy) :
        {M.htlc_unlock_step2(_, s, snd, id, tk, amt, exp, kms, hl, now, plen, ph) == M.htlc_unlock_step4(Nat.is_le(plen, kms), s, snd, id, tk, amt, ph, hl) : M.EscrowRes}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.htlc_unlock_step3(_, s, snd, id, tk, amt, kms, hl, plen, ph) == M.htlc_unlock_step4(Nat.is_le(plen, kms), s, snd, id, tk, amt, ph, hl) : M.EscrowRes}
      {==}

def htlc_step4_big(+st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat,
  hlt: {Nat.is_lt(kms, plen) == True{} : Bool}
) -> {M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, ph, hl) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}:
  %sym_f(Nat.is_le(plen, kms), Arith.nat_le_false_of_lt(kms, plen, hlt)) :
    {M.htlc_unlock_step4(_, st, snd, id, tk, amt, ph, hl) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}
  {==}

def htlc_step4_bad_hash(+st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +kms: Nat, +hl: Nat, +plen: Nat, +ph: Nat,
  hle: {Nat.is_le(plen, kms) == True{} : Bool}, hne: {Nat.is_eq(ph, hl) == False{} : Bool}
) -> {M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, ph, hl) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}:
  %sym_t(Nat.is_le(plen, kms), hle) :
    {M.htlc_unlock_step4(_, st, snd, id, tk, amt, ph, hl) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}
  %sym_f(Nat.is_eq(ph, hl), hne) :
    {M.htlc_unlock_step5(_, st, snd, id, tk, amt) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}
  {==}

def htlc_step4_ok(st: M.EscrowState, +snd: Nat, +id: Nat, +tk: Nat, +amt: Nat, +kms: Nat, +hl: Nat, +plen: Nat,
  hle: {Nat.is_le(plen, kms) == True{} : Bool}
) -> ({M.esc_is_ok(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, hl, hl)) == True{} : Bool}
      & {M.esc_recipient(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, hl, hl)) == tk : Nat}
      & {M.esc_payout(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, snd, id, tk, amt, hl, hl)) == amt : Nat}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(Nat.is_le(plen, kms), hle) :
        {M.esc_is_ok(M.htlc_unlock_step4(_, s, snd, id, tk, amt, hl, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step4(_, s, snd, id, tk, amt, hl, hl)) == tk : Nat}
        & {M.esc_payout(M.htlc_unlock_step4(_, s, snd, id, tk, amt, hl, hl)) == amt : Nat}
      %sym_t(Nat.is_eq(hl, hl), Arith.nat_eq_refl(hl)) :
        {M.esc_is_ok(M.htlc_unlock_step5(_, s, snd, id, tk, amt)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step5(_, s, snd, id, tk, amt)) == tk : Nat}
        & {M.esc_payout(M.htlc_unlock_step5(_, s, snd, id, tk, amt)) == amt : Nat}
      ({==}, ({==}, {==}))

def Laws.htlc_unlock_requires_valid_preimage_size_and_hash(st, dp, sender, id, maker, taker, amt, now, expiry, ht, kms, hl, plen, ph, hsend, hfind, hpxy, hwin):
  dup_k(Bool, M.htlc_post_dp_len_ok(dp, plen), True{},
    ({Nat.is_lt(kms, plen) == True{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
    & ({Nat.is_le(plen, kms) == True{} : Bool} -> {Nat.is_eq(ph, hl) == False{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
    & ({Nat.is_le(plen, kms) == True{} : Bool} ->
       {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
       & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
       & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat}),
    hsend)(hs1 => hs2 =>
      dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st), id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}},
        ({Nat.is_lt(kms, plen) == True{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
        & ({Nat.is_le(plen, kms) == True{} : Bool} -> {Nat.is_eq(ph, hl) == False{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
        & ({Nat.is_le(plen, kms) == True{} : Bool} ->
           {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
           & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
           & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat}),
        hfind)(hf1 => hf2 =>
          dup_k(Bool, Bool.or(M.proxies_allowed(M.st_proxies(st), taker), Nat.is_eq(sender, taker)), True{},
            ({Nat.is_lt(kms, plen) == True{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
            & ({Nat.is_le(plen, kms) == True{} : Bool} -> {Nat.is_eq(ph, hl) == False{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
            & ({Nat.is_le(plen, kms) == True{} : Bool} ->
               {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
               & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
               & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat}),
            hpxy)(hp1 => hp2 =>
              dup_k(Bool, Nat.is_lt(now, expiry), True{},
                ({Nat.is_lt(kms, plen) == True{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
                & ({Nat.is_le(plen, kms) == True{} : Bool} -> {Nat.is_eq(ph, hl) == False{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
                & ({Nat.is_le(plen, kms) == True{} : Bool} ->
                   {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                   & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                   & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat}),
                hwin)(hw1 => hw2 =>
                  e_ph = htlc_unlock_at_step4(st, dp, sender, id, maker, taker, amt, now, expiry, ht, kms, hl, plen, ph, hs1, hf1, hp1, hw1)
                  e_hl = htlc_unlock_at_step4(st, dp, sender, id, maker, taker, amt, now, expiry, ht, kms, hl, plen, hl, hs2, hf2, hp2, hw2)
                  dup_k(M.EscrowRes, M.htlc_unlock(st, dp, sender, id, now, plen, ph), M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, ph, hl),
                    ({Nat.is_lt(kms, plen) == True{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
                    & ({Nat.is_le(plen, kms) == True{} : Bool} -> {Nat.is_eq(ph, hl) == False{} : Bool} -> {M.htlc_unlock(st, dp, sender, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes})
                    & ({Nat.is_le(plen, kms) == True{} : Bool} ->
                       {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                       & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                       & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat}),
                    e_ph)(eph1 => eph2 =>
                      (hlt => Equal.trans(M.EscrowRes, M.htlc_unlock(st, dp, sender, id, now, plen, ph),
                         M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, ph, hl),
                         M.EscErr{M.EErrInvalidPreimage{}, st}, eph1, htlc_step4_big(st, sender, id, taker, amt, kms, hl, plen, ph, hlt)),
                        (hle => hne => Equal.trans(M.EscrowRes, M.htlc_unlock(st, dp, sender, id, now, plen, ph),
                           M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, ph, hl),
                           M.EscErr{M.EErrInvalidPreimage{}, st}, eph2, htlc_step4_bad_hash(st, sender, id, taker, amt, kms, hl, plen, ph, hle, hne)),
                          hle =>
                            dup_k(M.EscrowRes, M.htlc_unlock(st, dp, sender, id, now, plen, hl), M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl),
                              {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                              & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                              & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat},
                              e_hl)(ehl1 => ehl23 =>
                                dup_k(M.EscrowRes, M.htlc_unlock(st, dp, sender, id, now, plen, hl), M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl),
                                  {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                                  & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                                  & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat},
                                  ehl23)(ehl2 => ehl3 =>
                                    pair_elim(
                                      {M.esc_is_ok(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)) == True{} : Bool},
                                      {M.esc_recipient(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)) == taker : Nat}
                                      & {M.esc_payout(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)) == amt : Nat},
                                      {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                                      & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                                      & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat},
                                      htlc_step4_ok(st, sender, id, taker, amt, kms, hl, plen, hle),
                                      p1 => p23 =>
                                        pair_elim(
                                          {M.esc_recipient(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)) == taker : Nat},
                                          {M.esc_payout(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)) == amt : Nat},
                                          {M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == True{} : Bool}
                                          & {M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == taker : Nat}
                                          & {M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)) == amt : Nat},
                                          p23,
                                          p2 => p3 =>
                                            (Equal.trans(Bool, M.esc_is_ok(M.htlc_unlock(st, dp, sender, id, now, plen, hl)),
                                               M.esc_is_ok(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)), True{},
                                               cong(M.EscrowRes, Bool, M.htlc_unlock(st, dp, sender, id, now, plen, hl),
                                                 M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl), M.esc_is_ok, ehl1), p1),
                                             (Equal.trans(Nat, M.esc_recipient(M.htlc_unlock(st, dp, sender, id, now, plen, hl)),
                                                M.esc_recipient(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)), taker,
                                                cong(M.EscrowRes, Nat, M.htlc_unlock(st, dp, sender, id, now, plen, hl),
                                                  M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl), M.esc_recipient, ehl2), p2),
                                              Equal.trans(Nat, M.esc_payout(M.htlc_unlock(st, dp, sender, id, now, plen, hl)),
                                                M.esc_payout(M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl)), amt,
                                                cong(M.EscrowRes, Nat, M.htlc_unlock(st, dp, sender, id, now, plen, hl),
                                                  M.htlc_unlock_step4(Nat.is_le(plen, kms), st, sender, id, taker, amt, hl, hl), M.esc_payout, ehl3), p3))))))))))))))

# Law 11: htlc_unlock_post_dp_255_byte_send_gate
def htlc_255_reject_clean(+st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +plen: Nat, +ph: Nat,
  hgt: {Nat.is_lt(255n, plen) == True{} : Bool}
) -> ({M.htlc_unlock_send_ok(True{}, 0n, plen) == False{} : Bool}
      & {M.htlc_unlock(st, True{}, snd, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes}):
  hf = Arith.nat_le_false_of_lt(255n, plen, hgt)
  dup_k(Bool, Nat.is_le(plen, 255n), False{},
    {M.htlc_unlock_send_ok(True{}, 0n, plen) == False{} : Bool}
    & {M.htlc_unlock(st, True{}, snd, id, now, plen, ph) == M.EscErr{M.EErrInvalidPreimage{}, st} : M.EscrowRes},
    hf)(hf1 => hf2 =>
      (hf1,
        cong(Bool, M.EscrowRes, Nat.is_le(plen, 255n), False{},
          b => M.htlc_unlock_step0(b, st, snd, id, now, plen, ph), hf2)))

def Laws.htlc_unlock_post_dp_255_byte_send_gate(st, sender, id, now, plen, ph):
  (hgt => htlc_255_reject_clean(st, sender, id, now, plen, ph, hgt),
    (hle => hle, {==}))

# Law 12: htlc_proxy_unlock_three_state_semantics
def htlc_proxy_deny_blocks(st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +pxy_a: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat,
  hne: {Nat.is_eq(pxy_a, tk) == False{} : Bool},
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>}
) -> {M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, tk, False{})), False{}, pxy_a, id, now, plen, hl)
      == M.EscErr{M.EErrPermissionDenied{}, M.esc_state(M.htlc_set_proxy(st, tk, False{}))} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s1 = {M.EState{hv, hs, M.proxies_set(pxy, tk, False{}), pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}}, hfind) :
        {M.htlc_unlock_step1(_, s1, pxy_a, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, s1} : M.EscrowRes}
      h_f = bool_or_false(M.proxies_allowed(M.proxies_set(pxy, tk, False{}), tk), Nat.is_eq(pxy_a, tk),
        proxies_set_get_same(pxy, tk, False{}), hne)
      %sym_f(Bool.or(M.proxies_allowed(M.proxies_set(pxy, tk, False{}), tk), Nat.is_eq(pxy_a, tk)), h_f) :
        {M.htlc_unlock_step2(_, s1, pxy_a, id, tk, amt, exp, kms, hl, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, s1} : M.EscrowRes}
      {==}

def htlc_proxy_taker_ok(st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>},
  hwin: {Nat.is_lt(now, exp) == True{} : Bool},
  hlen: {Nat.is_le(plen, kms) == True{} : Bool}
) -> {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, tk, False{})), False{}, tk, id, now, plen, hl)) == True{} : Bool}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s1 = {M.EState{hv, hs, M.proxies_set(pxy, tk, False{}), pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}}, hfind) :
        {M.esc_is_ok(M.htlc_unlock_step1(_, s1, tk, id, now, plen, hl)) == True{} : Bool}
      h_ok = bool_or_true_r(M.proxies_allowed(M.proxies_set(pxy, tk, False{}), tk), Nat.is_eq(tk, tk), Arith.nat_eq_refl(tk))
      %sym_t(Bool.or(M.proxies_allowed(M.proxies_set(pxy, tk, False{}), tk), Nat.is_eq(tk, tk)), h_ok) :
        {M.esc_is_ok(M.htlc_unlock_step2(_, s1, tk, id, tk, amt, exp, kms, hl, now, plen, hl)) == True{} : Bool}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.esc_is_ok(M.htlc_unlock_step3(_, s1, tk, id, tk, amt, kms, hl, plen, hl)) == True{} : Bool}
      %sym_t(Nat.is_le(plen, kms), hlen) :
        {M.esc_is_ok(M.htlc_unlock_step4(_, s1, tk, id, tk, amt, hl, hl)) == True{} : Bool}
      %sym_t(Nat.is_eq(hl, hl), Arith.nat_eq_refl(hl)) :
        {M.esc_is_ok(M.htlc_unlock_step5(_, s1, tk, id, tk, amt)) == True{} : Bool}
      {==}

def htlc_proxy_allow_ok(st: M.EscrowState, +id: Nat, +mk: Nat, +tk: Nat, +pxy_a: Nat, +amt: Nat, +now: Nat, +exp: Nat, +ht: Nat, +kms: Nat, +hl: Nat, +plen: Nat,
  hfind: {M.htlcs_find(M.st_htlcs(st), id) == Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}} : Maybe<&2, M.HtlcEntry>},
  hwin: {Nat.is_lt(now, exp) == True{} : Bool},
  hlen: {Nat.is_le(plen, kms) == True{} : Bool}
) -> ({M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, tk, True{})), False{}, pxy_a, id, now, plen, hl)) == True{} : Bool}
      & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, tk, True{})), False{}, pxy_a, id, now, plen, hl)) == tk : Nat}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s1 = {M.EState{hv, hs, M.proxies_set(pxy, tk, True{}), pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.HtlcEntry>, M.htlcs_find(hs, id), Some{M.HtlcRec{id, mk, tk, amt, exp, ht, kms, hl}}, hfind) :
        {M.esc_is_ok(M.htlc_unlock_step1(_, s1, pxy_a, id, now, plen, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step1(_, s1, pxy_a, id, now, plen, hl)) == tk : Nat}
      h_ok = bool_or_true_l(M.proxies_allowed(M.proxies_set(pxy, tk, True{}), tk), Nat.is_eq(pxy_a, tk), proxies_set_get_same(pxy, tk, True{}))
      %sym_t(Bool.or(M.proxies_allowed(M.proxies_set(pxy, tk, True{}), tk), Nat.is_eq(pxy_a, tk)), h_ok) :
        {M.esc_is_ok(M.htlc_unlock_step2(_, s1, pxy_a, id, tk, amt, exp, kms, hl, now, plen, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step2(_, s1, pxy_a, id, tk, amt, exp, kms, hl, now, plen, hl)) == tk : Nat}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.esc_is_ok(M.htlc_unlock_step3(_, s1, pxy_a, id, tk, amt, kms, hl, plen, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step3(_, s1, pxy_a, id, tk, amt, kms, hl, plen, hl)) == tk : Nat}
      %sym_t(Nat.is_le(plen, kms), hlen) :
        {M.esc_is_ok(M.htlc_unlock_step4(_, s1, pxy_a, id, tk, amt, hl, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step4(_, s1, pxy_a, id, tk, amt, hl, hl)) == tk : Nat}
      %sym_t(Nat.is_eq(hl, hl), Arith.nat_eq_refl(hl)) :
        {M.esc_is_ok(M.htlc_unlock_step5(_, s1, pxy_a, id, tk, amt)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock_step5(_, s1, pxy_a, id, tk, amt)) == tk : Nat}
      ({==}, {==})

def htlc_set_proxy_keeps_htlcs(st: M.EscrowState, +a: Nat, +al: Bool) ->
  {M.st_htlcs(M.esc_state(M.htlc_set_proxy(st, a, al))) == M.st_htlcs(st) : List<&2, M.HtlcEntry>}:
  match st:
    case M.EState{_, _, _, _, _, _, _, _, _, _}:
      {==}

def Laws.htlc_proxy_unlock_three_state_semantics(st, id, maker, taker, proxy, amt, now, expiry, ht, kms, hl, plen, hne, hfind, hwin, hlen):
  +st_deny = M.esc_state(M.htlc_set_proxy(st, taker, False{}))
  dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st), id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}},
    {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
    & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
    & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
    & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
    & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
    hfind)(hf1 => hf234 =>
      dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st), id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}},
        {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
        & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
        & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
        & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
        & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
        hf234)(hf2 => hf34 =>
          dup_k(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st), id), Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}},
            {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
            & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
            & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
            & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
            & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
            hf34)(hf3 => hf4 =>
              dup_k(Bool, Nat.is_lt(now, expiry), True{},
                {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                hwin)(hw1 => hw23 =>
                  dup_k(Bool, Nat.is_lt(now, expiry), True{},
                    {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                    & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                    & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                    & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                    & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                    hw23)(hw2 => hw3 =>
                      dup_k(Bool, Nat.is_le(plen, kms), True{},
                        {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                        & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                        & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                        & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                        & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                        hlen)(hl1 => hl23 =>
                          dup_k(Bool, Nat.is_le(plen, kms), True{},
                            {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                            & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                            & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                            & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                            & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                            hl23)(hl2 => hl3 =>
                              hf3_deny = Equal.trans(Maybe<&2, M.HtlcEntry>, M.htlcs_find(M.st_htlcs(st_deny), id), M.htlcs_find(M.st_htlcs(st), id),
                                Some{M.HtlcRec{id, maker, taker, amt, expiry, ht, kms, hl}},
                                cong(List<&2, M.HtlcEntry>, Maybe<&2, M.HtlcEntry>, M.st_htlcs(st_deny), M.st_htlcs(st), xs => M.htlcs_find(xs, id),
                                  htlc_set_proxy_keeps_htlcs(st, taker, False{})),
                                hf3)
                              pair_elim(
                                {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool},
                                {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                                {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                                & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                                & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                                & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                                & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                                htlc_proxy_allow_ok(st_deny, id, maker, taker, proxy, amt, now, expiry, ht, kms, hl, plen, hf3_deny, hw2, hl2),
                                p_re_ok => _ =>
                                  pair_elim(
                                    {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool},
                                    {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                                    {M.proxies_allowed(Nil{}, taker) == True{} : Bool}
                                    & {M.htlc_unlock(st_deny, False{}, proxy, id, now, plen, hl) == M.EscErr{M.EErrPermissionDenied{}, st_deny} : M.EscrowRes}
                                    & {M.esc_is_ok(M.htlc_unlock(st_deny, False{}, taker, id, now, plen, hl)) == True{} : Bool}
                                    & {M.esc_is_ok(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st_deny, taker, True{})), False{}, proxy, id, now, plen, hl)) == True{} : Bool}
                                    & {M.esc_recipient(M.htlc_unlock(M.esc_state(M.htlc_set_proxy(st, taker, True{})), False{}, proxy, id, now, plen, hl)) == taker : Nat},
                                    htlc_proxy_allow_ok(st, id, maker, taker, proxy, amt, now, expiry, ht, kms, hl, plen, hf4, hw3, hl3),
                                    _ => p_rcp =>
                                      ({==},
                                        (htlc_proxy_deny_blocks(st, id, maker, taker, proxy, amt, now, expiry, ht, kms, hl, plen, hne, hf1),
                                          (htlc_proxy_taker_ok(st, id, maker, taker, amt, now, expiry, ht, kms, hl, plen, hf2, hw1, hl1),
                                            (p_re_ok, p_rcp)))))))))))))

# =============================================================================
# Section 4: Group 3 Proofs — PTLC Laws (11-16) + Pay-Once Helpers
# =============================================================================

# Law 15: ptlc_secp256k1_forbidden_as_reclaim_lock_and_requires_destination
def ptlc_bad_rl_pt(+st: M.EscrowState, +id: Nat, +mk: Nat, +ap: Nat, +now: Nat, +exp: Nat, +pl: Nat, +dp: Nat, +rlen: Nat, +rpl: Nat, +bad_pt: Nat,
  hge: {Nat.is_le(2n, bad_pt) == True{} : Bool}
) -> {M.ptlc_create(st, id, mk, 1n+ap, now, exp, 0n, 32n, pl, 1n+dp, True{}, True{}, bad_pt, rlen, rpl) == M.EscErr{M.EErrInvalidPointType{}, st} : M.EscrowRes}:
  h_lt = Equal.trans(Bool, Nat.is_lt(1n, bad_pt), Nat.is_le(2n, bad_pt), True{}, Arith.nat_lt_to_succ_le(1n, bad_pt), hge)
  hf = Arith.nat_le_false_of_lt(1n, bad_pt, h_lt)
  %sym_f(Nat.is_le(bad_pt, 1n), hf) :
    {M.ptlc_create_step5a(_, st, id, mk, 1n+ap, now, exp, 0n, pl, 1n+dp, bad_pt, rlen, rpl) == M.EscErr{M.EErrInvalidPointType{}, st} : M.EscrowRes}
  {==}

def Laws.ptlc_secp256k1_forbidden_as_reclaim_lock_and_requires_destination(st, id, maker, amt_p, now, expiry, pl, dst_p, rlen, rpl, bad_pt):
  ({==}, ({==}, ({==}, (hge => ptlc_bad_rl_pt(st, id, maker, amt_p, now, expiry, pl, dst_p, rlen, rpl, bad_pt, hge), {==}))))

# Law 16: ptlc_payable_destination_enforced
def ptlc_unlock_nonuser(+st: M.EscrowState, +ip: Bool, +snd: Nat, +id: Nat, +dst: Nat, +now: Nat, +sl: Nat, +wok: Bool,
  hlen: {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool}
) -> {M.ptlc_unlock(st, ip, snd, id, dst, False{}, now, sl, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}:
  %sym_t(Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)), hlen) :
    {M.ptlc_unlock_step0(_, st, id, M.ptlc_effective_dest(ip, snd, dst), False{}, now, sl, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
  {==}

def ptlc_unlock_zero_proxy(+st: M.EscrowState, +snd: Nat, +id: Nat, +is_user: Bool, +now: Nat, +sl: Nat, +wok: Bool,
  hlen: {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool}
) -> {M.ptlc_unlock(st, True{}, snd, id, 0n, is_user, now, sl, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}:
  %sym_t(Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)), hlen) :
    {M.ptlc_unlock_step0(_, st, id, M.ptlc_effective_dest(True{}, snd, 0n), is_user, now, sl, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
  hf = bool_and_false_r(is_user, False{}, {==})
  %sym_f(Bool.and(is_user, False{}), hf) :
    {M.ptlc_unlock_step1(_, st, id, 0n, now, sl, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
  {==}

def ptlc_unlock_wrong_bound(st: M.EscrowState, +ip: Bool, +snd: Nat, +id: Nat, +dst: Nat, +iu: Bool, +now: Nat, +sl: Nat, +wok: Bool,
  +mk: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +edp: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hlen: {Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)) == True{} : Bool},
  hpay: {M.is_payable_dest(iu, M.ptlc_effective_dest(ip, snd, dst)) == True{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, 1n+edp, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>},
  hne: {Nat.is_eq(M.ptlc_effective_dest(ip, snd, dst), 1n+edp) == False{} : Bool}
) -> {M.ptlc_unlock(st, ip, snd, id, dst, iu, now, sl, wok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +edst = M.ptlc_effective_dest(ip, snd, dst)
      %sym_t(Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)), hlen) :
        {M.ptlc_unlock_step0(_, s, id, edst, iu, now, sl, wok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      %sym_t(M.is_payable_dest(iu, edst), hpay) :
        {M.ptlc_unlock_step1(_, s, id, edst, now, sl, wok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, pt, pl, 1n+edp, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_unlock_step2(_, s, id, edst, now, sl, wok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      %sym_f(Nat.is_eq(edst, 1n+edp), hne) :
        {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, pt, now, sl, wok) == M.EscErr{M.EErrPermissionDenied{}, s} : M.EscrowRes}
      {==}

def Laws.ptlc_payable_destination_enforced(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok, hlen):
  dup_k(Bool, Bool.or(Nat.is_eq(sig_len, 32n), Nat.is_eq(sig_len, 64n)), True{},
    {M.is_payable_dest(False{}, dest) == False{} : Bool}
    & {M.is_payable_dest(is_user, 0n) == False{} : Bool}
    & {M.ptlc_unlock(st, is_proxy, sender, id, dest, False{}, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
    & {M.ptlc_unlock(st, True{}, sender, id, 0n, is_user, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
    & (@+mk: Nat -> @+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+ed_p: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
       {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
       {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, 1n+ed_p, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
       {Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), 1n+ed_p) == False{} : Bool} ->
       {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes}),
    hlen)(hl1 => hl23 =>
      dup_k(Bool, Bool.or(Nat.is_eq(sig_len, 32n), Nat.is_eq(sig_len, 64n)), True{},
        {M.is_payable_dest(False{}, dest) == False{} : Bool}
        & {M.is_payable_dest(is_user, 0n) == False{} : Bool}
        & {M.ptlc_unlock(st, is_proxy, sender, id, dest, False{}, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
        & {M.ptlc_unlock(st, True{}, sender, id, 0n, is_user, now, sig_len, wok) == M.EscErr{M.EErrInvalidDestination{}, st} : M.EscrowRes}
        & (@+mk: Nat -> @+amt: Nat -> @+exp: Nat -> @+pt: Nat -> @+pl: Nat -> @+ed_p: Nat -> @+hrl: Bool -> @+rpt: Nat -> @+rpl: Nat ->
           {M.is_payable_dest(is_user, M.ptlc_effective_dest(is_proxy, sender, dest)) == True{} : Bool} ->
           {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, 1n+ed_p, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
           {Nat.is_eq(M.ptlc_effective_dest(is_proxy, sender, dest), 1n+ed_p) == False{} : Bool} ->
           {M.ptlc_unlock(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok) == M.EscErr{M.EErrPermissionDenied{}, st} : M.EscrowRes}),
        hl23)(hl2 => hl3 =>
          ({==},
            (bool_and_false_r(is_user, False{}, {==}),
              (ptlc_unlock_nonuser(st, is_proxy, sender, id, dest, now, sig_len, wok, hl1),
                (ptlc_unlock_zero_proxy(st, sender, id, is_user, now, sig_len, wok, hl2),
                  mk => amt => exp => pt => pl => edp => hrl => rpt => rpl => hpay => hfind => hne =>
                    ptlc_unlock_wrong_bound(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok, mk, amt, exp, pt, pl, edp, hrl, rpt, rpl, hl3, hpay, hfind, hne)))))))

# Law 17 & 18: ptlc_unlock_pays_once & ptlc_reclaim_pays_once
def ptlc_del_leaf_inv(ok: Bool, +err_f: M.EscrowErr, +st: M.EscrowState, +id: Nat, +edst: Nat, +amt: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_witness_res(ok, err_f, st, id, edst, amt) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match ok st:
    case False{} s:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(s), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(err_f, s, rcp, pay, st1, hok))
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      Equal.sym(List<&2, M.PtlcEntry>, M.ptlcs_delete(ps, id), M.st_ptlcs(st1),
        cong(M.EscrowRes, List<&2, M.PtlcEntry>,
          M.EscOk{edst, amt, M.EState{hv, hs, pxy, Nat.sub(pv, amt), M.ptlcs_delete(ps, id), sv, ss, plv, fs, bs}},
          M.EscOk{rcp, pay, st1}, r => M.st_ptlcs(M.esc_state(r)), hok))

def ptlc_unlock_ok_inv_5(pt: Nat, +st: M.EscrowState, +id: Nat, +edst: Nat, +amt: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step5(pt, st, id, edst, amt, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match pt:
    case 2n:
      ptlc_del_leaf_inv(Bool.and(Nat.is_eq(sl, 32n), wok), M.ptlc_scalar_err(), st, id, edst, amt, rcp, pay, st1, hok)
    case 0n:
      ptlc_del_leaf_inv(Bool.and(Nat.is_eq(sl, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, amt, rcp, pay, st1, hok)
    case 1n:
      ptlc_del_leaf_inv(Bool.and(Nat.is_eq(sl, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, amt, rcp, pay, st1, hok)
    case 3n+ptp:
      ptlc_del_leaf_inv(Bool.and(Nat.is_eq(sl, 64n), wok), M.EErrInvalidPointSignature{}, st, id, edst, amt, rcp, pay, st1, hok)

def ptlc_unlock_ok_inv_4(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +amt: Nat, +pt: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step4(b, st, id, edst, amt, pt, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrExpired{}, st, rcp, pay, st1, hok))
    case True{}:
      ptlc_unlock_ok_inv_5(pt, st, id, edst, amt, sl, wok, rcp, pay, st1, hok)

def ptlc_unlock_ok_inv_3(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +amt: Nat, +exp: Nat, +pt: Nat, +now: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step3(b, st, id, edst, amt, exp, pt, now, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrPermissionDenied{}, st, rcp, pay, st1, hok))
    case True{}:
      ptlc_unlock_ok_inv_4(M.ptlc_unlock_window(now, exp), st, id, edst, amt, pt, sl, wok, rcp, pay, st1, hok)

def ptlc_unlock_ok_inv_2(found: Maybe<&2, M.PtlcEntry>, +st: M.EscrowState, +id: Nat, +edst: Nat, +now: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step2(found, st, id, edst, now, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match found:
    case None{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrDataNonExistent{}, st, rcp, pay, st1, hok))
    case Some{M.PtlcRec{_, _, +amt, +exp, +pt, _, +ed, _, _, _}}:
      ptlc_unlock_ok_inv_3(Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(edst, ed)), st, id, edst, amt, exp, pt, now, sl, wok, rcp, pay, st1, hok)

def ptlc_unlock_ok_inv_1(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +now: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step1(b, st, id, edst, now, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrInvalidDestination{}, st, rcp, pay, st1, hok))
    case True{}:
      match st:
        case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
          ptlc_unlock_ok_inv_2(M.ptlcs_find(ps, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, id, edst, now, sl, wok, rcp, pay, st1, hok)

def ptlc_unlock_ok_inv_0(b: Bool, +st: M.EscrowState, +id: Nat, +edst: Nat, +du: Bool, +now: Nat, +sl: Nat, +wok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_unlock_step0(b, st, id, edst, du, now, sl, wok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrInvalidPointSignature{}, st, rcp, pay, st1, hok))
    case True{}:
      ptlc_unlock_ok_inv_1(M.is_payable_dest(du, edst), st, id, edst, now, sl, wok, rcp, pay, st1, hok)

def ptlc_missing_unlock(st1: M.EscrowState, +ip2: Bool, +s2: Nat, +id: Nat, +d2: Nat, +u2: Bool, +now2: Nat, +sl2: Nat, +w2: Bool,
  hnone: {M.ptlcs_find(M.st_ptlcs(st1), id) == None{} : Maybe<&2, M.PtlcEntry>},
  hlen: {Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool},
  hpay: {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool}
) -> {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +edst = M.ptlc_effective_dest(ip2, s2, d2)
      %sym_t(Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)), hlen) :
        {M.ptlc_unlock_step0(_, s, id, edst, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      %sym_t(M.is_payable_dest(u2, edst), hpay) :
        {M.ptlc_unlock_step1(_, s, id, edst, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), None{}, hnone) :
        {M.ptlc_unlock_step2(_, s, id, edst, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def ptlc_missing_reclaim(st1: M.EscrowState, +ws: Bool, +s2: Nat, +id: Nat, +now2: Nat, +sl2: Nat, +w2: Bool,
  hnone: {M.ptlcs_find(M.st_ptlcs(st1), id) == None{} : Maybe<&2, M.PtlcEntry>}
) -> {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), None{}, hnone) :
        {M.ptlc_reclaim_step0(_, ws, s, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def ptlc_missing_unlock_pay0_step1(pay_ok: Bool, st1: M.EscrowState, +id: Nat, +edst: Nat, +now2: Nat, +sl2: Nat, +w2: Bool,
  hnone: {M.ptlcs_find(M.st_ptlcs(st1), id) == None{} : Maybe<&2, M.PtlcEntry>}
) -> {M.esc_payout(M.ptlc_unlock_step1(pay_ok, st1, id, edst, now2, sl2, w2)) == 0n : Nat}:
  match pay_ok st1:
    case False{} _:
      {==}
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), None{}, hnone) :
        {M.esc_payout(M.ptlc_unlock_step2(_, s, id, edst, now2, sl2, w2)) == 0n : Nat}
      {==}

def ptlc_missing_unlock_pay0_go(len_ok: Bool, st1: M.EscrowState, +id: Nat, +edst: Nat, +u2: Bool, +now2: Nat, +sl2: Nat, +w2: Bool,
  hnone: {M.ptlcs_find(M.st_ptlcs(st1), id) == None{} : Maybe<&2, M.PtlcEntry>}
) -> {M.esc_payout(M.ptlc_unlock_step0(len_ok, st1, id, edst, u2, now2, sl2, w2)) == 0n : Nat}:
  match len_ok:
    case False{}:
      {==}
    case True{}:
      ptlc_missing_unlock_pay0_step1(M.is_payable_dest(u2, edst), st1, id, edst, now2, sl2, w2, hnone)

def ptlc_unlock_pays_once_h(
  +st: M.EscrowState, +ip1: Bool, +ip2: Bool, +s1: Nat, +s2: Nat, +id: Nat, +d1: Nat, +d2: Nat,
  +u1: Bool, +u2: Bool, +now1: Nat, +now2: Nat, +sl1: Nat, +sl2: Nat, +w1: Bool, +w2: Bool, +ws: Bool,
  +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hnd: {M.ptlcs_no_dup(M.st_ptlcs(st)) == True{} : Bool},
  hok: {M.ptlc_unlock(st, ip1, s1, id, d1, u1, now1, sl1, w1) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> (({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
       {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
       {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
      & {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
      & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2)) == 0n : Nat}
      & {M.esc_payout(M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2)) == 0n : Nat}):
  e_del = ptlc_unlock_ok_inv_0(Bool.or(Nat.is_eq(sl1, 32n), Nat.is_eq(sl1, 64n)), st, id, M.ptlc_effective_dest(ip1, s1, d1), u1, now1, sl1, w1, rcp, pay, st1, hok)
  hnone = Equal.trans(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), M.ptlcs_find(M.ptlcs_delete(M.st_ptlcs(st), id), id), None{},
    cong(List<&2, M.PtlcEntry>, Maybe<&2, M.PtlcEntry>, M.st_ptlcs(st1), M.ptlcs_delete(M.st_ptlcs(st), id), xs => M.ptlcs_find(xs, id), e_del),
    ptlcs_find_after_del(M.st_ptlcs(st), id, hnd))
  dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
    ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
     {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
     {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
    & {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
    & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2)) == 0n : Nat}
    & {M.esc_payout(M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2)) == 0n : Nat},
    hnone)(hn1 => hn234 =>
      dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
        ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
         {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
         {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
        & {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
        & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2)) == 0n : Nat}
        & {M.esc_payout(M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2)) == 0n : Nat},
        hn234)(hn2 => hn34 =>
          dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
            ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
             {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
             {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
            & {M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
            & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2)) == 0n : Nat}
            & {M.esc_payout(M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2)) == 0n : Nat},
            hn34)(hn3 => hn4 =>
              (hl => hp => ptlc_missing_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, w2, hn1, hl, hp),
                (ptlc_missing_reclaim(st1, ws, s2, id, now2, sl2, w2, hn2),
                  (ptlc_missing_unlock_pay0_go(Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)), st1, id, M.ptlc_effective_dest(ip2, s2, d2), u2, now2, sl2, w2, hn3),
                    cong(M.EscrowRes, Nat, M.ptlc_reclaim(st1, ws, s2, id, now2, sl2, w2), M.EscErr{M.EErrDataNonExistent{}, st1}, M.esc_payout,
                      ptlc_missing_reclaim(st1, ws, s2, id, now2, sl2, w2, hn4))))))))

# Law 18: ptlc_reclaim_pays_once
def ptlc_reclaim_fin_inv(ok: Bool, +err_f: M.EscrowErr, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_finish(ok, err_f, st, id, mk, amt) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match ok st:
    case False{} s:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(s), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(err_f, s, rcp, pay, st1, hok))
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      Equal.sym(List<&2, M.PtlcEntry>, M.ptlcs_delete(ps, id), M.st_ptlcs(st1),
        cong(M.EscrowRes, List<&2, M.PtlcEntry>,
          M.EscOk{mk, amt, M.EState{hv, hs, pxy, Nat.sub(pv, amt), M.ptlcs_delete(ps, id), sv, ss, plv, fs, bs}},
          M.EscOk{rcp, pay, st1}, r => M.st_ptlcs(M.esc_state(r)), hok))

def ptlc_reclaim_ok_inv_3(due: Bool, ws: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +sl: Nat, +sok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_step3(due, ws, st, id, mk, amt, sl, sok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match due:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrReclaimNotDue{}, st, rcp, pay, st1, hok))
    case True{}:
      match ws:
        case False{}:
          ptlc_reclaim_fin_inv(True{}, M.EErrReclaimSignatureRequired{}, st, id, mk, amt, rcp, pay, st1, hok)
        case True{}:
          ptlc_reclaim_fin_inv(Bool.and(Nat.is_eq(sl, 64n), sok), M.EErrInvalidPointSignature{}, st, id, mk, amt, rcp, pay, st1, hok)

def ptlc_reclaim_ok_inv_2_nolock(no_lock_ok: Bool, due: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_step2_nolock(no_lock_ok, due, st, id, mk, amt) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match no_lock_ok:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrReclaimSignatureRequired{}, st, rcp, pay, st1, hok))
    case True{}:
      ptlc_reclaim_ok_inv_3(due, False{}, st, id, mk, amt, 0n, False{}, rcp, pay, st1, hok)

def ptlc_reclaim_ok_inv_2(ws: Bool, hrl: Bool, due: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +sl: Nat, +sok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_step2(ws, hrl, due, st, id, mk, amt, sl, sok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match ws hrl:
    case False{} False{}:
      ptlc_reclaim_ok_inv_2_nolock(M.ptlc_reclaim_must_have_no_lock(False{}), due, st, id, mk, amt, rcp, pay, st1, hok)
    case False{} True{}:
      ptlc_reclaim_ok_inv_2_nolock(M.ptlc_reclaim_must_have_no_lock(True{}), due, st, id, mk, amt, rcp, pay, st1, hok)
    case True{} False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrNoReclaimLock{}, st, rcp, pay, st1, hok))
    case True{} True{}:
      ptlc_reclaim_ok_inv_3(due, True{}, st, id, mk, amt, sl, sok, rcp, pay, st1, hok)

def ptlc_reclaim_ok_inv_1(b: Bool, ws: Bool, hrl: Bool, +st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +exp: Nat, +now: Nat, +sl: Nat, +sok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_step1(b, ws, hrl, st, id, mk, amt, exp, now, sl, sok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match b:
    case False{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrPermissionDenied{}, st, rcp, pay, st1, hok))
    case True{}:
      ptlc_reclaim_ok_inv_2(ws, hrl, M.ptlc_reclaim_window(now, exp), st, id, mk, amt, sl, sok, rcp, pay, st1, hok)

def ptlc_reclaim_ok_inv_0(found: Maybe<&2, M.PtlcEntry>, ws: Bool, +st: M.EscrowState, +snd: Nat, +id: Nat, +now: Nat, +sl: Nat, +sok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim_step0(found, ws, st, snd, id, now, sl, sok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match found:
    case None{}:
      Arith.absurd({M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>},
        esc_err_ne_ok(M.EErrDataNonExistent{}, st, rcp, pay, st1, hok))
    case Some{M.PtlcRec{_, +mk, +amt, +exp, _, _, _, +hrl, _, _}}:
      ptlc_reclaim_ok_inv_1(Nat.is_eq(snd, mk), ws, hrl, st, id, mk, amt, exp, now, sl, sok, rcp, pay, st1, hok)

def ptlc_reclaim_ok_inv(st: M.EscrowState, +ws: Bool, +snd: Nat, +id: Nat, +now: Nat, +sl: Nat, +sok: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.ptlc_reclaim(st, ws, snd, id, now, sl, sok) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_ptlcs(st1) == M.ptlcs_delete(M.st_ptlcs(st), id) : List<&2, M.PtlcEntry>}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      ptlc_reclaim_ok_inv_0(M.ptlcs_find(ps, id), ws, M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, snd, id, now, sl, sok, rcp, pay, st1, hok)

def ptlc_reclaim_pays_once_h(
  +st: M.EscrowState, +ws1: Bool, +ws2: Bool, +ip2: Bool, +s1: Nat, +s2: Nat, +id: Nat, +d2: Nat, +u2: Bool,
  +now1: Nat, +now2: Nat, +sl1: Nat, +sl2: Nat, +ok1: Bool, +ok2: Bool, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hnd: {M.ptlcs_no_dup(M.st_ptlcs(st)) == True{} : Bool},
  hok: {M.ptlc_reclaim(st, ws1, s1, id, now1, sl1, ok1) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> ({M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
      & ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
         {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
         {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
      & {M.esc_payout(M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2)) == 0n : Nat}
      & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2)) == 0n : Nat}):
  e_del = ptlc_reclaim_ok_inv(st, ws1, s1, id, now1, sl1, ok1, rcp, pay, st1, hok)
  hnone = Equal.trans(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), M.ptlcs_find(M.ptlcs_delete(M.st_ptlcs(st), id), id), None{},
    cong(List<&2, M.PtlcEntry>, Maybe<&2, M.PtlcEntry>, M.st_ptlcs(st1), M.ptlcs_delete(M.st_ptlcs(st), id), xs => M.ptlcs_find(xs, id), e_del),
    ptlcs_find_after_del(M.st_ptlcs(st), id, hnd))
  dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
    {M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
    & ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
       {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
       {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
    & {M.esc_payout(M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2)) == 0n : Nat}
    & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2)) == 0n : Nat},
    hnone)(hn1 => hn234 =>
      dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
        {M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
        & ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
           {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
           {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
        & {M.esc_payout(M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2)) == 0n : Nat}
        & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2)) == 0n : Nat},
        hn234)(hn2 => hn34 =>
          dup_k(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(M.st_ptlcs(st1), id), None{},
            {M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
            & ({Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)) == True{} : Bool} ->
               {M.is_payable_dest(u2, M.ptlc_effective_dest(ip2, s2, d2)) == True{} : Bool} ->
               {M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes})
            & {M.esc_payout(M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2)) == 0n : Nat}
            & {M.esc_payout(M.ptlc_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2)) == 0n : Nat},
            hn34)(hn3 => hn4 =>
              (ptlc_missing_reclaim(st1, ws2, s2, id, now2, sl2, ok2, hn1),
                (hl => hp => ptlc_missing_unlock(st1, ip2, s2, id, d2, u2, now2, sl2, ok2, hn2, hl, hp),
                  (cong(M.EscrowRes, Nat, M.ptlc_reclaim(st1, ws2, s2, id, now2, sl2, ok2), M.EscErr{M.EErrDataNonExistent{}, st1}, M.esc_payout,
                     ptlc_missing_reclaim(st1, ws2, s2, id, now2, sl2, ok2, hn3)),
                    ptlc_missing_unlock_pay0_go(Bool.or(Nat.is_eq(sl2, 32n), Nat.is_eq(sl2, 64n)), st1, id, M.ptlc_effective_dest(ip2, s2, d2), u2, now2, sl2, ok2, hn4)))))))

# Law 19: ptlc_unlock_witness_rules_and_error_codes
def ptlc_unlock_bad_len(+st: M.EscrowState, +ip: Bool, +snd: Nat, +id: Nat, +dst: Nat, +iu: Bool, +now: Nat, +sl: Nat, +wok: Bool,
  h32: {Nat.is_eq(sl, 32n) == False{} : Bool}, h64: {Nat.is_eq(sl, 64n) == False{} : Bool}
) -> {M.ptlc_unlock(st, ip, snd, id, dst, iu, now, sl, wok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}:
  hf = bool_or_false(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n), h32, h64)
  %sym_f(Bool.or(Nat.is_eq(sl, 32n), Nat.is_eq(sl, 64n)), hf) :
    {M.ptlc_unlock_step0(_, st, id, M.ptlc_effective_dest(ip, snd, dst), iu, now, sl, wok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
  {==}

def ptlc_unlock_secp_errs(st: M.EscrowState, +ip: Bool, +snd: Nat, +id: Nat, +dst: Nat, +iu: Bool, +now: Nat,
  +mk: Nat, +amt: Nat, +exp: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hpay: {M.is_payable_dest(iu, M.ptlc_effective_dest(ip, snd, dst)) == True{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, 2n, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>},
  hbind: {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(ip, snd, dst), ed)) == True{} : Bool},
  hwin: {Nat.is_lt(now, exp) == True{} : Bool}
) -> ({M.ptlc_unlock(st, ip, snd, id, dst, iu, now, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, st} : M.EscrowRes}
      & {M.ptlc_unlock(st, ip, snd, id, dst, iu, now, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, st} : M.EscrowRes}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +edst = M.ptlc_effective_dest(ip, snd, dst)
      %sym_t(M.is_payable_dest(iu, edst), hpay) :
        {M.ptlc_unlock_step1(_, s, id, edst, now, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step1(_, s, id, edst, now, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, 2n, pl, ed, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_unlock_step2(_, s, id, edst, now, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step2(_, s, id, edst, now, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
      %sym_t(Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(edst, ed)), hbind) :
        {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, 2n, now, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, 2n, now, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.ptlc_unlock_step4(_, s, id, edst, amt, 2n, 64n, True{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step4(_, s, id, edst, amt, 2n, 32n, False{}) == M.EscErr{M.EErrInvalidPointScalar{}, s} : M.EscrowRes}
      ({==}, {==})

def ptlc_unlock_ed_errs(st: M.EscrowState, +ip: Bool, +snd: Nat, +id: Nat, +dst: Nat, +iu: Bool, +now: Nat,
  +mk: Nat, +amt: Nat, +exp: Nat, +pl: Nat, +ed: Nat, +hrl: Bool, +rpt: Nat, +rpl: Nat,
  hpay: {M.is_payable_dest(iu, M.ptlc_effective_dest(ip, snd, dst)) == True{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, 0n, pl, ed, hrl, rpt, rpl}} : Maybe<&2, M.PtlcEntry>},
  hbind: {Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(M.ptlc_effective_dest(ip, snd, dst), ed)) == True{} : Bool},
  hwin: {Nat.is_lt(now, exp) == True{} : Bool}
) -> ({M.ptlc_unlock(st, ip, snd, id, dst, iu, now, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
      & {M.ptlc_unlock(st, ip, snd, id, dst, iu, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +edst = M.ptlc_effective_dest(ip, snd, dst)
      %sym_t(M.is_payable_dest(iu, edst), hpay) :
        {M.ptlc_unlock_step1(_, s, id, edst, now, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step1(_, s, id, edst, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, 0n, pl, ed, hrl, rpt, rpl}}, hfind) :
        {M.ptlc_unlock_step2(_, s, id, edst, now, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step2(_, s, id, edst, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
      %sym_t(Bool.or(Nat.is_eq(ed, 0n), Nat.is_eq(edst, ed)), hbind) :
        {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, 0n, now, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step3(_, s, id, edst, amt, exp, 0n, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.ptlc_unlock_step4(_, s, id, edst, amt, 0n, 32n, True{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
        & {M.ptlc_unlock_step4(_, s, id, edst, amt, 0n, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
      ({==}, {==})

def Laws.ptlc_unlock_witness_rules_and_error_codes(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok):
  (h32 => h64 => ptlc_unlock_bad_len(st, is_proxy, sender, id, dest, is_user, now, sig_len, wok, h32, h64),
    (mk => amt => exp => pl => ed => hrl => rpt => rpl => hpay => hfind => hbind => hwin =>
       ptlc_unlock_secp_errs(st, is_proxy, sender, id, dest, is_user, now, mk, amt, exp, pl, ed, hrl, rpt, rpl, hpay, hfind, hbind, hwin),
      mk => amt => exp => pl => ed => hrl => rpt => rpl => hpay => hfind => hbind => hwin =>
        ptlc_unlock_ed_errs(st, is_proxy, sender, id, dest, is_user, now, mk, amt, exp, pl, ed, hrl, rpt, rpl, hpay, hfind, hbind, hwin)))

# Law 20: ptlc_proxy_unlock_pays_explicit_destination
def Laws.ptlc_proxy_unlock_pays_explicit_destination(st, sender_p, dest_p, id, mk, amt, now, exp, pl, hrl, rpt, rpl, hfind, hwin):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, 0n, pl, 0n, hrl, rpt, rpl}}, hfind) :
        {M.esc_is_ok(M.ptlc_unlock_step2(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), now, 64n, True{})) == True{} : Bool}
        & {M.esc_recipient(M.ptlc_unlock_step2(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), now, 64n, True{})) == 1n+dest_p : Nat}
        & {M.esc_payout(M.ptlc_unlock_step2(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), now, 64n, True{})) == amt : Nat}
        & {M.esc_is_ok(M.ptlc_unlock_step2(_, s, id, M.ptlc_effective_dest(False{}, 1n+sender_p, 1n+dest_p), now, 64n, True{})) == True{} : Bool}
        & {M.esc_recipient(M.ptlc_unlock_step2(_, s, id, M.ptlc_effective_dest(False{}, 1n+sender_p, 1n+dest_p), now, 64n, True{})) == 1n+sender_p : Nat}
      %sym_t(Nat.is_lt(now, exp), hwin) :
        {M.esc_is_ok(M.ptlc_unlock_step4(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), amt, 0n, 64n, True{})) == True{} : Bool}
        & {M.esc_recipient(M.ptlc_unlock_step4(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), amt, 0n, 64n, True{})) == 1n+dest_p : Nat}
        & {M.esc_payout(M.ptlc_unlock_step4(_, s, id, M.ptlc_effective_dest(True{}, 1n+sender_p, 1n+dest_p), amt, 0n, 64n, True{})) == amt : Nat}
        & {M.esc_is_ok(M.ptlc_unlock_step4(_, s, id, M.ptlc_effective_dest(False{}, 1n+sender_p, 1n+dest_p), amt, 0n, 64n, True{})) == True{} : Bool}
        & {M.esc_recipient(M.ptlc_unlock_step4(_, s, id, M.ptlc_effective_dest(False{}, 1n+sender_p, 1n+dest_p), amt, 0n, 64n, True{})) == 1n+sender_p : Nat}
      ({==}, ({==}, ({==}, ({==}, {==}))))

# Law 21: ptlc_reclaim_without_signature_rejected_when_reclaim_lock_present
def Laws.ptlc_reclaim_without_signature_rejected_when_reclaim_lock_present(st, id, maker, amt, now, exp, pt, pl, ed, rpt, rpl, sl, sok, hfind, hdue):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, True{}, rpt, rpl}}, hfind) :
        {M.ptlc_reclaim_step0(_, False{}, s, maker, id, now, sl, sok) == M.EscErr{M.EErrReclaimSignatureRequired{}, s} : M.EscrowRes}
      %sym_t(Nat.is_eq(maker, maker), Arith.nat_eq_refl(maker)) :
        {M.ptlc_reclaim_step1(_, False{}, True{}, s, id, maker, amt, exp, now, sl, sok) == M.EscErr{M.EErrReclaimSignatureRequired{}, s} : M.EscrowRes}
      {==}

# Law 22: ptlc_reclaim_with_signature_requires_reclaim_lock_and_valid_64b_sig
def ptlc_rws_no_lock(st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +rpt: Nat, +rpl: Nat, +sl: Nat, +sok: Bool,
  hdue: {Nat.is_le(exp, now) == True{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, False{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}
) -> {M.ptlc_reclaim(st, True{}, mk, id, now, sl, sok) == M.EscErr{M.EErrNoReclaimLock{}, st} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, False{}, rpt, rpl}}, hfind) :
        {M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, sl, sok) == M.EscErr{M.EErrNoReclaimLock{}, s} : M.EscrowRes}
      %sym_t(Nat.is_eq(mk, mk), Arith.nat_eq_refl(mk)) :
        {M.ptlc_reclaim_step1(_, True{}, False{}, s, id, mk, amt, exp, now, sl, sok) == M.EscErr{M.EErrNoReclaimLock{}, s} : M.EscrowRes}
      {==}

def ptlc_rws_with_lock(st: M.EscrowState, +id: Nat, +mk: Nat, +amt: Nat, +now: Nat, +exp: Nat, +pt: Nat, +pl: Nat, +ed: Nat, +rpt: Nat, +rpl: Nat, +sl: Nat, +sok: Bool,
  hdue: {Nat.is_le(exp, now) == True{} : Bool},
  hfind: {M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, True{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>}
) -> (({Nat.is_eq(sl, 64n) == False{} : Bool} -> {M.ptlc_reclaim(st, True{}, mk, id, now, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes})
      & {M.ptlc_reclaim(st, True{}, mk, id, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
      & {M.esc_is_ok(M.ptlc_reclaim(st, True{}, mk, id, now, 64n, True{})) == True{} : Bool}
      & {M.esc_recipient(M.ptlc_reclaim(st, True{}, mk, id, now, 64n, True{})) == mk : Nat}
      & {M.esc_payout(M.ptlc_reclaim(st, True{}, mk, id, now, 64n, True{})) == amt : Nat}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.PtlcEntry>, M.ptlcs_find(ps, id), Some{M.PtlcRec{id, mk, amt, exp, pt, pl, ed, True{}, rpt, rpl}}, hfind) :
        (({Nat.is_eq(sl, 64n) == False{} : Bool} -> {M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes})
         & {M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
         & {M.esc_is_ok(M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, 64n, True{})) == True{} : Bool}
         & {M.esc_recipient(M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, 64n, True{})) == mk : Nat}
         & {M.esc_payout(M.ptlc_reclaim_step0(_, True{}, s, mk, id, now, 64n, True{})) == amt : Nat})
      %sym_t(Nat.is_eq(mk, mk), Arith.nat_eq_refl(mk)) :
        (({Nat.is_eq(sl, 64n) == False{} : Bool} -> {M.ptlc_reclaim_step1(_, True{}, True{}, s, id, mk, amt, exp, now, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes})
         & {M.ptlc_reclaim_step1(_, True{}, True{}, s, id, mk, amt, exp, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
         & {M.esc_is_ok(M.ptlc_reclaim_step1(_, True{}, True{}, s, id, mk, amt, exp, now, 64n, True{})) == True{} : Bool}
         & {M.esc_recipient(M.ptlc_reclaim_step1(_, True{}, True{}, s, id, mk, amt, exp, now, 64n, True{})) == mk : Nat}
         & {M.esc_payout(M.ptlc_reclaim_step1(_, True{}, True{}, s, id, mk, amt, exp, now, 64n, True{})) == amt : Nat})
      %sym_t(Nat.is_le(exp, now), hdue) :
        (({Nat.is_eq(sl, 64n) == False{} : Bool} -> {M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes})
         & {M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, s} : M.EscrowRes}
         & {M.esc_is_ok(M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, 64n, True{})) == True{} : Bool}
         & {M.esc_recipient(M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, 64n, True{})) == mk : Nat}
         & {M.esc_payout(M.ptlc_reclaim_step3(_, True{}, s, id, mk, amt, 64n, True{})) == amt : Nat})
      (hne => cong(Bool, M.EscrowRes, Bool.and(Nat.is_eq(sl, 64n), sok), False{},
         b => M.ptlc_reclaim_finish(b, M.EErrInvalidPointSignature{}, s, id, mk, amt), bool_and_false_l(Nat.is_eq(sl, 64n), sok, hne)),
        ({==}, ({==}, ({==}, {==}))))

def Laws.ptlc_reclaim_with_signature_requires_reclaim_lock_and_valid_64b_sig(st, id, maker, amt, now, exp, pt, pl, ed, rpt, rpl, sl, sok, hdue):
  dup_k(Bool, Nat.is_le(exp, now), True{},
    ({M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, False{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
     {M.ptlc_reclaim(st, True{}, maker, id, now, sl, sok) == M.EscErr{M.EErrNoReclaimLock{}, st} : M.EscrowRes})
    & ({M.ptlcs_find(M.st_ptlcs(st), id) == Some{M.PtlcRec{id, maker, amt, exp, pt, pl, ed, True{}, rpt, rpl}} : Maybe<&2, M.PtlcEntry>} ->
       ({Nat.is_eq(sl, 64n) == False{} : Bool} -> {M.ptlc_reclaim(st, True{}, maker, id, now, sl, sok) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes})
       & {M.ptlc_reclaim(st, True{}, maker, id, now, 64n, False{}) == M.EscErr{M.EErrInvalidPointSignature{}, st} : M.EscrowRes}
       & {M.esc_is_ok(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == True{} : Bool}
       & {M.esc_recipient(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == maker : Nat}
       & {M.esc_payout(M.ptlc_reclaim(st, True{}, maker, id, now, 64n, True{})) == amt : Nat}),
    hdue)(hd1 => hd2 =>
      (hf => ptlc_rws_no_lock(st, id, maker, amt, now, exp, pt, pl, ed, rpt, rpl, sl, sok, hd1, hf),
        hf => ptlc_rws_with_lock(st, id, maker, amt, now, exp, pt, pl, ed, rpt, rpl, sl, sok, hd2, hf)))

# =============================================================================
# Section 5: Group 4 Proofs — Stake Laws (17-18) + Pay-Once Helpers
# =============================================================================

# Law 24: stake_create_period_bounds_and_weighted_amount
def stake_find_head_eq(+ow: Nat, +id: Nat, +e: M.StakeEntry, +rest: List<&2, M.StakeEntry>) ->
  {M.pick_maybe_stake(Bool.and(Nat.is_eq(ow, ow), Nat.is_eq(id, id)), e, M.stakes_find(rest, ow, id)) == Some{e} : Maybe<&2, M.StakeEntry>}:
  h = Arith.bool_and_intro(Nat.is_eq(ow, ow), Nat.is_eq(id, id), Arith.nat_eq_refl(ow), Arith.nat_eq_refl(id))
  %sym_t(Bool.and(Nat.is_eq(ow, ow), Nat.is_eq(id, id)), h) :
    {M.pick_maybe_stake(_, e, M.stakes_find(rest, ow, id)) == Some{e} : Maybe<&2, M.StakeEntry>}
  {==}

def stake_create_zero_mo(+st: M.EscrowState, +id: Nat, +ow: Nat, +ap: Nat, +ms: Nat, +us: Nat, +now: Nat,
  hle: {Nat.is_le(ms, 1n+ap) == True{} : Bool}
) -> {M.stake_create(st, id, ow, 1n+ap, ms, 0n, us, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}:
  %sym_t(Nat.is_le(ms, 1n+ap), hle) :
    {M.stake_create_step1(_, st, id, ow, 1n+ap, 0n, us, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
  {==}

def stake_create_big_mo(+st: M.EscrowState, +id: Nat, +ow: Nat, +ap: Nat, +ms: Nat, +mo: Nat, +us: Nat, +now: Nat,
  hle: {Nat.is_le(ms, 1n+ap) == True{} : Bool}, hgt: {Nat.is_lt(12n, mo) == True{} : Bool}
) -> {M.stake_create(st, id, ow, 1n+ap, ms, mo, us, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}:
  %sym_t(Nat.is_le(ms, 1n+ap), hle) :
    {M.stake_create_step1(_, st, id, ow, 1n+ap, mo, us, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
  hf = bool_and_false_r(Nat.is_le(1n, mo), Nat.is_le(mo, 12n), Arith.nat_le_false_of_lt(12n, mo, hgt))
  %sym_f(M.stake_period_ok(mo), hf) :
    {M.stake_create_step2(_, st, id, ow, 1n+ap, mo, us, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
  {==}

def stake_create_ok(st: M.EscrowState, +id: Nat, +ow: Nat, +ap: Nat, +ms: Nat, +mo: Nat, +us: Nat, +now: Nat,
  hle: {Nat.is_le(ms, 1n+ap) == True{} : Bool},
  hper: {M.stake_period_ok(mo) == True{} : Bool},
  hnh: {M.stakes_has_id(M.st_stakes(st), id) == False{} : Bool}
) -> ({M.esc_is_ok(M.stake_create(st, id, ow, 1n+ap, ms, mo, us, now)) == True{} : Bool}
      & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create(st, id, ow, 1n+ap, ms, mo, us, now))), ow, id)
         == Some{M.StkRec{id, ow, 1n+ap, M.stake_weight(mo, 1n+ap), now, 0n, Nat.add(now, Nat.mul(mo, us))}} : Maybe<&2, M.StakeEntry>}):
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %sym_t(Nat.is_le(ms, 1n+ap), hle) :
        {M.esc_is_ok(M.stake_create_step1(_, s, id, ow, 1n+ap, mo, us, now)) == True{} : Bool}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create_step1(_, s, id, ow, 1n+ap, mo, us, now))), ow, id)
           == Some{M.StkRec{id, ow, 1n+ap, M.stake_weight(mo, 1n+ap), now, 0n, Nat.add(now, Nat.mul(mo, us))}} : Maybe<&2, M.StakeEntry>}
      %sym_t(M.stake_period_ok(mo), hper) :
        {M.esc_is_ok(M.stake_create_step2(_, s, id, ow, 1n+ap, mo, us, now)) == True{} : Bool}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create_step2(_, s, id, ow, 1n+ap, mo, us, now))), ow, id)
           == Some{M.StkRec{id, ow, 1n+ap, M.stake_weight(mo, 1n+ap), now, 0n, Nat.add(now, Nat.mul(mo, us))}} : Maybe<&2, M.StakeEntry>}
      %sym_f(M.stakes_has_id(ss, id), hnh) :
        {M.esc_is_ok(M.stake_create_step3(Bool.not(_), s, id, ow, 1n+ap, mo, us, now)) == True{} : Bool}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create_step3(Bool.not(_), s, id, ow, 1n+ap, mo, us, now))), ow, id)
           == Some{M.StkRec{id, ow, 1n+ap, M.stake_weight(mo, 1n+ap), now, 0n, Nat.add(now, Nat.mul(mo, us))}} : Maybe<&2, M.StakeEntry>}
      ({==}, stake_find_head_eq(ow, id, M.StkRec{id, ow, 1n+ap, M.stake_weight(mo, 1n+ap), now, 0n, Nat.add(now, Nat.mul(mo, us))}, ss))

def Laws.stake_create_period_bounds_and_weighted_amount(st, id, owner, amt_p, min_s, months, unit_s, now):
  ({==},
    hle =>
      dup_k(Bool, Nat.is_le(min_s, 1n+amt_p), True{},
        {M.stake_create(st, id, owner, 1n+amt_p, min_s, 0n, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
        & ({Nat.is_lt(12n, months) == True{} : Bool} ->
           {M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes})
        & ({M.stake_period_ok(months) == True{} : Bool} ->
           {M.stakes_has_id(M.st_stakes(st), id) == False{} : Bool} ->
           {M.esc_is_ok(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now)) == True{} : Bool}
           & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now))), owner, id)
              == Some{M.StkRec{id, owner, 1n+amt_p, M.stake_weight(months, 1n+amt_p), now, 0n, Nat.add(now, Nat.mul(months, unit_s))}} : Maybe<&2, M.StakeEntry>}),
        hle)(hl1 => hl23 =>
          dup_k(Bool, Nat.is_le(min_s, 1n+amt_p), True{},
            {M.stake_create(st, id, owner, 1n+amt_p, min_s, 0n, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes}
            & ({Nat.is_lt(12n, months) == True{} : Bool} ->
               {M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now) == M.EscErr{M.EErrInvalidStakingPeriod{}, st} : M.EscrowRes})
            & ({M.stake_period_ok(months) == True{} : Bool} ->
               {M.stakes_has_id(M.st_stakes(st), id) == False{} : Bool} ->
               {M.esc_is_ok(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now)) == True{} : Bool}
               & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_create(st, id, owner, 1n+amt_p, min_s, months, unit_s, now))), owner, id)
                  == Some{M.StkRec{id, owner, 1n+amt_p, M.stake_weight(months, 1n+amt_p), now, 0n, Nat.add(now, Nat.mul(months, unit_s))}} : Maybe<&2, M.StakeEntry>}),
            hl23)(hl2 => hl3 =>
              (stake_create_zero_mo(st, id, owner, amt_p, min_s, unit_s, now, hl1),
                (hgt => stake_create_big_mo(st, id, owner, amt_p, min_s, months, unit_s, now, hl2, hgt),
                  hper => hnh => stake_create_ok(st, id, owner, amt_p, min_s, months, unit_s, now, hl3, hper, hnh))))))

# Stake Cancel pay-once helper & Law 18: stake_cancel_pre_dp_zero_overwrite_vs_post_dp_already_revoked
def stake_cancel_first_rewrite(st: M.EscrowState, +dp1: Bool, +ow: Nat, +id: Nat, +amt: Nat, +wa: Nat, +stt: Nat, +exp: Nat, +now1: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), ow, id) == Some{M.StkRec{id, ow, amt, wa, stt, 0n, exp}} : Maybe<&2, M.StakeEntry>},
  hdue: {Nat.is_le(exp, now1) == True{} : Bool}
) -> {M.stake_cancel(st, dp1, ow, id, now1) ==
      M.EscOk{ow, amt, M.EState{M.st_htlc_vault(st), M.st_htlcs(st), M.st_proxies(st), M.st_ptlc_vault(st), M.st_ptlcs(st),
        Nat.sub(M.st_stake_vault(st), amt), M.stakes_revoke(M.st_stakes(st), ow, id, now1), M.st_plasma_vault(st), M.st_fusions(st), M.st_ben_totals(st)}} : M.EscrowRes}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      +rhs = {M.EscOk{ow, amt, M.EState{hv, hs, pxy, pv, ps, Nat.sub(sv, amt), M.stakes_revoke(ss, ow, id, now1), plv, fs, bs}} : M.EscrowRes}
      %Equal.sym(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, ow, id), Some{M.StkRec{id, ow, amt, wa, stt, 0n, exp}}, hfind) :
        {M.stake_cancel_step0(_, dp1, s, ow, id, now1) == rhs : M.EscrowRes}
      hf = bool_and_false_r(dp1, False{}, {==})
      %sym_f(Bool.and(dp1, False{}), hf) :
        {M.stake_cancel_step1(_, s, ow, id, amt, exp, now1) == rhs : M.EscrowRes}
      %sym_t(Nat.is_le(exp, now1), hdue) :
        {M.stake_cancel_step2(_, s, ow, id, amt, now1) == rhs : M.EscrowRes}
      {==}

def stake_cancel_pay0_step2(due: Bool, +st: M.EscrowState, +ow: Nat, +id: Nat, +now: Nat) ->
  {M.esc_payout(M.stake_cancel_step2(due, st, ow, id, 0n, now)) == 0n : Nat}:
  match due st:
    case False{} _:
      {==}
    case True{} M.EState{_, _, _, _, _, _, _, _, _, _}:
      {==}

def stake_cancel_pay0_step1(rej: Bool, +st: M.EscrowState, +ow: Nat, +id: Nat, +exp: Nat, +now: Nat) ->
  {M.esc_payout(M.stake_cancel_step1(rej, st, ow, id, 0n, exp, now)) == 0n : Nat}:
  match rej:
    case True{}:
      {==}
    case False{}:
      stake_cancel_pay0_step2(M.stake_cancel_due(now, exp), st, ow, id, now)

def stake_cancel_zero_entry_pay0(st1: M.EscrowState, +dp2: Bool, +ow: Nat, +id: Nat, +wa: Nat, +stt: Nat, +rvt: Nat, +exp: Nat, +now2: Nat,
  hfind1: {M.stakes_find(M.st_stakes(st1), ow, id) == Some{M.StkRec{id, ow, 0n, wa, stt, rvt, exp}} : Maybe<&2, M.StakeEntry>}
) -> {M.esc_payout(M.stake_cancel(st1, dp2, ow, id, now2)) == 0n : Nat}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, ow, id), Some{M.StkRec{id, ow, 0n, wa, stt, rvt, exp}}, hfind1) :
        {M.esc_payout(M.stake_cancel_step0(_, dp2, s, ow, id, now2)) == 0n : Nat}
      stake_cancel_pay0_step1(M.stake_post_dp_reject_revoked(dp2, rvt), s, ow, id, exp, now2)

def stake_claim_pays_once_h(
  +st: M.EscrowState, +dp1: Bool, +dp2: Bool, +owner: Nat, +id: Nat, +amt: Nat, +wa: Nat, +stt: Nat, +exp: Nat, +now1: Nat, +now2: Nat,
  hfind: {M.stakes_find(M.st_stakes(st), owner, id) == Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}} : Maybe<&2, M.StakeEntry>},
  hdue: {Nat.is_le(exp, now1) == True{} : Bool}
) -> ({M.esc_is_ok(M.stake_cancel(st, dp1, owner, id, now1)) == True{} : Bool}
      & {M.esc_payout(M.stake_cancel(st, dp1, owner, id, now1)) == amt : Nat}
      & {M.esc_payout(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, now1)), dp2, owner, id, now2)) == 0n : Nat}):
  dup_k(Maybe<&2, M.StakeEntry>, M.stakes_find(M.st_stakes(st), owner, id), Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}},
    {M.esc_is_ok(M.stake_cancel(st, dp1, owner, id, now1)) == True{} : Bool}
    & {M.esc_payout(M.stake_cancel(st, dp1, owner, id, now1)) == amt : Nat}
    & {M.esc_payout(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, now1)), dp2, owner, id, now2)) == 0n : Nat},
    hfind)(hf1 => hf2 =>
      +r1 = M.stake_cancel(st, dp1, owner, id, now1)
      +st1_rhs = {M.EState{M.st_htlc_vault(st), M.st_htlcs(st), M.st_proxies(st), M.st_ptlc_vault(st), M.st_ptlcs(st),
        Nat.sub(M.st_stake_vault(st), amt), M.stakes_revoke(M.st_stakes(st), owner, id, now1), M.st_plasma_vault(st), M.st_fusions(st), M.st_ben_totals(st)} : M.EscrowState}
      +r1_rhs = {M.EscOk{owner, amt, st1_rhs} : M.EscrowRes}
      e1 = stake_cancel_first_rewrite(st, dp1, owner, id, amt, wa, stt, exp, now1, hf1, hdue)
      dup_k(M.EscrowRes, r1, r1_rhs,
        {M.esc_is_ok(r1) == True{} : Bool}
        & {M.esc_payout(r1) == amt : Nat}
        & {M.esc_payout(M.stake_cancel(M.esc_state(r1), dp2, owner, id, now2)) == 0n : Nat},
        e1)(er1 => er23 =>
          dup_k(M.EscrowRes, r1, r1_rhs,
            {M.esc_is_ok(r1) == True{} : Bool}
            & {M.esc_payout(r1) == amt : Nat}
            & {M.esc_payout(M.stake_cancel(M.esc_state(r1), dp2, owner, id, now2)) == 0n : Nat},
            er23)(er2 => er3 =>
              hfind1 = stakes_find_after_revoke(M.st_stakes(st), owner, id, now1, id, owner, amt, wa, stt, 0n, exp, hf2)
              (cong(M.EscrowRes, Bool, r1, r1_rhs, M.esc_is_ok, er1),
                (cong(M.EscrowRes, Nat, r1, r1_rhs, M.esc_payout, er2),
                  Equal.trans(Nat,
                    M.esc_payout(M.stake_cancel(M.esc_state(r1), dp2, owner, id, now2)),
                    M.esc_payout(M.stake_cancel(st1_rhs, dp2, owner, id, now2)),
                    0n,
                    cong(M.EscrowRes, Nat, r1, r1_rhs, r => M.esc_payout(M.stake_cancel(M.esc_state(r), dp2, owner, id, now2)), er3),
                    stake_cancel_zero_entry_pay0(st1_rhs, dp2, owner, id, wa, stt, now1, exp, now2, hfind1)))))))

# Law 27: stake_cancel_pre_dp_zero_overwrite_vs_post_dp_already_revoked
def stake_cancel_second_post_pre(st1: M.EscrowState, +ow: Nat, +id: Nat, +wa: Nat, +stt: Nat, +t1: Nat, +exp: Nat, +now2: Nat,
  hfind1: {M.stakes_find(M.st_stakes(st1), ow, id) == Some{M.StkRec{id, ow, 0n, wa, stt, 1n+t1, exp}} : Maybe<&2, M.StakeEntry>},
  hdue2: {Nat.is_le(exp, now2) == True{} : Bool}
) -> ({M.stake_cancel(st1, True{}, ow, id, now2) == M.EscErr{M.EErrStakeAlreadyRevoked{}, st1} : M.EscrowRes}
      & {M.esc_is_ok(M.stake_cancel(st1, False{}, ow, id, now2)) == True{} : Bool}
      & {M.esc_payout(M.stake_cancel(st1, False{}, ow, id, now2)) == 0n : Nat}
      & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel(st1, False{}, ow, id, now2))), ow, id)
         == Some{M.StkRec{id, ow, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>}):
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      dup_k(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, ow, id), Some{M.StkRec{id, ow, 0n, wa, stt, 1n+t1, exp}},
        {M.stake_cancel(s, True{}, ow, id, now2) == M.EscErr{M.EErrStakeAlreadyRevoked{}, s} : M.EscrowRes}
        & {M.esc_is_ok(M.stake_cancel(s, False{}, ow, id, now2)) == True{} : Bool}
        & {M.esc_payout(M.stake_cancel(s, False{}, ow, id, now2)) == 0n : Nat}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel(s, False{}, ow, id, now2))), ow, id)
           == Some{M.StkRec{id, ow, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>},
        hfind1)(hf1 => hf2 =>
          %Equal.sym(Maybe<&2, M.StakeEntry>, M.stakes_find(ss, ow, id), Some{M.StkRec{id, ow, 0n, wa, stt, 1n+t1, exp}}, hf1) :
            {M.stake_cancel_step0(_, True{}, s, ow, id, now2) == M.EscErr{M.EErrStakeAlreadyRevoked{}, s} : M.EscrowRes}
            & {M.esc_is_ok(M.stake_cancel_step0(_, False{}, s, ow, id, now2)) == True{} : Bool}
            & {M.esc_payout(M.stake_cancel_step0(_, False{}, s, ow, id, now2)) == 0n : Nat}
            & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel_step0(_, False{}, s, ow, id, now2))), ow, id)
               == Some{M.StkRec{id, ow, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>}
          %sym_t(Nat.is_le(exp, now2), hdue2) :
            {M.EscErr{M.EErrStakeAlreadyRevoked{}, s} == M.EscErr{M.EErrStakeAlreadyRevoked{}, s} : M.EscrowRes}
            & {M.esc_is_ok(M.stake_cancel_step2(_, s, ow, id, 0n, now2)) == True{} : Bool}
            & {M.esc_payout(M.stake_cancel_step2(_, s, ow, id, 0n, now2)) == 0n : Nat}
            & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel_step2(_, s, ow, id, 0n, now2))), ow, id)
               == Some{M.StkRec{id, ow, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>}
          ({==}, ({==}, ({==}, stakes_find_after_revoke(ss, ow, id, now2, id, ow, 0n, wa, stt, 1n+t1, exp, hf2)))))

def Laws.stake_cancel_pre_dp_zero_overwrite_vs_post_dp_already_revoked(st, dp1, owner, id, amt, wa, stt, exp, t1, now2, hfind, hdue1, hdue2):
  dup_k(Maybe<&2, M.StakeEntry>, M.stakes_find(M.st_stakes(st), owner, id), Some{M.StkRec{id, owner, amt, wa, stt, 0n, exp}},
    {M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), True{}, owner, id, now2)
     == M.EscErr{M.EErrStakeAlreadyRevoked{}, M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1))} : M.EscrowRes}
    & {M.esc_is_ok(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2)) == True{} : Bool}
    & {M.esc_payout(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2)) == 0n : Nat}
    & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel(M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1)), False{}, owner, id, now2))), owner, id)
       == Some{M.StkRec{id, owner, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>},
    hfind)(hf1 => hf2 =>
      +st1 = M.esc_state(M.stake_cancel(st, dp1, owner, id, 1n+t1))
      +st1_rhs = {M.EState{M.st_htlc_vault(st), M.st_htlcs(st), M.st_proxies(st), M.st_ptlc_vault(st), M.st_ptlcs(st),
        Nat.sub(M.st_stake_vault(st), amt), M.stakes_revoke(M.st_stakes(st), owner, id, 1n+t1), M.st_plasma_vault(st), M.st_fusions(st), M.st_ben_totals(st)} : M.EscrowState}
      e_st1 = cong(M.EscrowRes, M.EscrowState, M.stake_cancel(st, dp1, owner, id, 1n+t1), M.EscOk{owner, amt, st1_rhs}, M.esc_state,
        stake_cancel_first_rewrite(st, dp1, owner, id, amt, wa, stt, exp, 1n+t1, hf1, hdue1))
      %Equal.sym(M.EscrowState, st1, st1_rhs, e_st1) :
        {M.stake_cancel(_, True{}, owner, id, now2) == M.EscErr{M.EErrStakeAlreadyRevoked{}, _} : M.EscrowRes}
        & {M.esc_is_ok(M.stake_cancel(_, False{}, owner, id, now2)) == True{} : Bool}
        & {M.esc_payout(M.stake_cancel(_, False{}, owner, id, now2)) == 0n : Nat}
        & {M.stakes_find(M.st_stakes(M.esc_state(M.stake_cancel(_, False{}, owner, id, now2))), owner, id)
           == Some{M.StkRec{id, owner, 0n, wa, stt, now2, exp}} : Maybe<&2, M.StakeEntry>}
      hfind1 = stakes_find_after_revoke(M.st_stakes(st), owner, id, 1n+t1, id, owner, amt, wa, stt, 0n, exp, hf2)
      stake_cancel_second_post_pre(st1_rhs, owner, id, wa, stt, t1, exp, now2, hfind1, hdue2))

# =============================================================================
# Section 6: Plasma Pay-Once Helpers & Law 6 (`escrow_entry_consumed_at_most_once`)
# =============================================================================

def plasma_cancel_ok_inv_1(due: Bool, +st: M.EscrowState, +ow: Nat, +id: Nat, +amt: Nat, +ben: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.plasma_cancel_step1(due, st, ow, id, amt, ben) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_fusions(st1) == M.fusions_delete(M.st_fusions(st), ow, id) : List<&2, M.FusionEntry>}:
  match due st:
    case False{} s:
      Arith.absurd({M.st_fusions(st1) == M.fusions_delete(M.st_fusions(s), ow, id) : List<&2, M.FusionEntry>},
        esc_err_ne_ok(M.EErrRevokeNotDue{}, s, rcp, pay, st1, hok))
    case True{} M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      Equal.sym(List<&2, M.FusionEntry>, M.fusions_delete(fs, ow, id), M.st_fusions(st1),
        cong(M.EscrowRes, List<&2, M.FusionEntry>,
          M.EscOk{ow, amt, M.EState{hv, hs, pxy, pv, ps, sv, ss, Nat.sub(plv, amt), M.fusions_delete(fs, ow, id), M.ben_sub_del(bs, ben, amt)}},
          M.EscOk{rcp, pay, st1}, r => M.st_fusions(M.esc_state(r)), hok))

def plasma_cancel_ok_inv_0(found: Maybe<&2, M.FusionEntry>, +st: M.EscrowState, +ow: Nat, +id: Nat, +fh: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.plasma_cancel_step0(found, st, ow, id, fh) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_fusions(st1) == M.fusions_delete(M.st_fusions(st), ow, id) : List<&2, M.FusionEntry>}:
  match found:
    case None{}:
      Arith.absurd({M.st_fusions(st1) == M.fusions_delete(M.st_fusions(st), ow, id) : List<&2, M.FusionEntry>},
        esc_err_ne_ok(M.EErrDataNonExistent{}, st, rcp, pay, st1, hok))
    case Some{M.FusRec{_, _, +amt, +eh, +ben}}:
      plasma_cancel_ok_inv_1(M.plasma_cancel_due(fh, eh), st, ow, id, amt, ben, rcp, pay, st1, hok)

def plasma_cancel_ok_inv(st: M.EscrowState, +ow: Nat, +id: Nat, +fh: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hok: {M.plasma_cancel_fuse(st, ow, id, fh) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> {M.st_fusions(st1) == M.fusions_delete(M.st_fusions(st), ow, id) : List<&2, M.FusionEntry>}:
  match st:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      plasma_cancel_ok_inv_0(M.fusions_find(fs, ow, id), M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, ow, id, fh, rcp, pay, st1, hok)

def plasma_missing_cancel(st1: M.EscrowState, +ow: Nat, +id: Nat, +h2: Nat,
  hnone: {M.fusions_find(M.st_fusions(st1), ow, id) == None{} : Maybe<&2, M.FusionEntry>}
) -> {M.plasma_cancel_fuse(st1, ow, id, h2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}:
  match st1:
    case M.EState{+hv, +hs, +pxy, +pv, +ps, +sv, +ss, +plv, +fs, +bs}:
      +s = {M.EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs} : M.EscrowState}
      %Equal.sym(Maybe<&2, M.FusionEntry>, M.fusions_find(fs, ow, id), None{}, hnone) :
        {M.plasma_cancel_step0(_, s, ow, id, h2) == M.EscErr{M.EErrDataNonExistent{}, s} : M.EscrowRes}
      {==}

def plasma_reclaim_pays_once_h(
  +st: M.EscrowState, +owner: Nat, +id: Nat, +h1: Nat, +h2: Nat, +rcp: Nat, +pay: Nat, +st1: M.EscrowState,
  hnd: {M.fusions_no_dup(M.st_fusions(st)) == True{} : Bool},
  hok: {M.plasma_cancel_fuse(st, owner, id, h1) == M.EscOk{rcp, pay, st1} : M.EscrowRes}
) -> ({M.plasma_cancel_fuse(st1, owner, id, h2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
      & {M.esc_payout(M.plasma_cancel_fuse(st1, owner, id, h2)) == 0n : Nat}):
  e_del = plasma_cancel_ok_inv(st, owner, id, h1, rcp, pay, st1, hok)
  hnone = Equal.trans(Maybe<&2, M.FusionEntry>, M.fusions_find(M.st_fusions(st1), owner, id), M.fusions_find(M.fusions_delete(M.st_fusions(st), owner, id), owner, id), None{},
    cong(List<&2, M.FusionEntry>, Maybe<&2, M.FusionEntry>, M.st_fusions(st1), M.fusions_delete(M.st_fusions(st), owner, id), xs => M.fusions_find(xs, owner, id), e_del),
    fusions_find_after_del(M.st_fusions(st), owner, id, hnd))
  e_err = plasma_missing_cancel(st1, owner, id, h2, hnone)
  dup_k(M.EscrowRes, M.plasma_cancel_fuse(st1, owner, id, h2), M.EscErr{M.EErrDataNonExistent{}, st1},
    {M.plasma_cancel_fuse(st1, owner, id, h2) == M.EscErr{M.EErrDataNonExistent{}, st1} : M.EscrowRes}
    & {M.esc_payout(M.plasma_cancel_fuse(st1, owner, id, h2)) == 0n : Nat},
    e_err)(ee1 => ee2 =>
      (ee1, cong(M.EscrowRes, Nat, M.plasma_cancel_fuse(st1, owner, id, h2), M.EscErr{M.EErrDataNonExistent{}, st1}, M.esc_payout, ee2)))

# Law 6: escrow_entry_consumed_at_most_once
def Laws.escrow_entry_consumed_at_most_once(st, id, s1, s2, now1, now2):
  (dp1 => dp2 => plen1 => plen2 => ph1 => ph2 => rcp => pay => st1 => hnd => hok =>
     htlc_unlock_pays_once_h(st, dp1, dp2, s1, s2, id, now1, now2, plen1, plen2, ph1, ph2, rcp, pay, st1, hnd, hok),
    (dp2 => plen2 => ph2 => rcp => pay => st1 => hnd => hok =>
       htlc_reclaim_pays_once_h(st, s1, s2, dp2, id, now1, now2, plen2, ph2, rcp, pay, st1, hnd, hok),
      (ip1 => ip2 => d1 => d2 => u1 => u2 => sl1 => sl2 => w1 => w2 => ws => rcp => pay => st1 => hnd => hok =>
         ptlc_unlock_pays_once_h(st, ip1, ip2, s1, s2, id, d1, d2, u1, u2, now1, now2, sl1, sl2, w1, w2, ws, rcp, pay, st1, hnd, hok),
        (ws1 => ws2 => ip2 => d2 => u2 => sl1 => sl2 => ok1 => ok2 => rcp => pay => st1 => hnd => hok =>
           ptlc_reclaim_pays_once_h(st, ws1, ws2, ip2, s1, s2, id, d2, u2, now1, now2, sl1, sl2, ok1, ok2, rcp, pay, st1, hnd, hok),
          (dp1 => dp2 => amt => wa => stt => exp => hfind => hdue =>
             stake_claim_pays_once_h(st, dp1, dp2, s1, id, amt, wa, stt, exp, now1, now2, hfind, hdue),
            rcp => pay => st1 => hnd => hok =>
              plasma_reclaim_pays_once_h(st, s1, id, now1, now2, rcp, pay, st1, hnd, hok))))))
