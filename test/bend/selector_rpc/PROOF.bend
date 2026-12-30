import Base
import ../common/arith.bend as Arith
import ./model.bend as M
import ./LAWS.bend as Laws

# Constructive proofs for all 4 Phase 7 consensus laws in test/bend/selector_rpc/LAWS.bend.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# Section 0: Shared Proof Combinators & Nat/Bool/List Lemmas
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

def cong(-A: Type, -B: Type, -a: A, -b: A, -f: A -> B, e: {a == b : A}) -> {f(a) == f(b) : B}:
  %e : {f(a) == f(_) : B}
  {==}

law bool_or_true_l:
  for a: Bool
  for b: Bool
  for ha: {a == True{} : Bool}
  {Bool.or(a, b) == True{} : Bool}

def bool_or_true_l(a, b, ha):
  match a:
    case True{}:
      {==}
    case False{}:
      Arith.absurd({b == True{} : Bool}, Arith.bool_false_ne_true(ha))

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

law bool_or_false_l:
  for a: Bool
  for b: Bool
  for ha: {a == False{} : Bool}
  {Bool.or(a, b) == b : Bool}

def bool_or_false_l(a, b, ha):
  %Equal.sym(Bool, a, False{}, ha) : {Bool.or(_, b) == b : Bool}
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

law nat_lt_asym:
  for a: Nat
  for b: Nat
  for h: {Nat.is_lt(a, b) == True{} : Bool}
  {Nat.is_lt(b, a) == False{} : Bool}

def nat_lt_asym(a, b, h):
  match a b:
    case 0n 0n:
      {==}
    case 0n 1n+_:
      {==}
    case 1n+ap 0n:
      Arith.absurd({Nat.is_lt(0n, 1n+ap) == False{} : Bool}, Arith.bool_false_ne_true(h))
    case 1n+ap 1n+bp:
      nat_lt_asym(ap, bp, h)

law nat_lt_trans:
  for a: Nat
  for b: Nat
  for c: Nat
  for hab: {Nat.is_lt(a, b) == True{} : Bool}
  for hbc: {Nat.is_lt(b, c) == True{} : Bool}
  {Nat.is_lt(a, c) == True{} : Bool}

def nat_lt_trans(a, b, c, hab, hbc):
  match a b c:
    case 0n 0n _:
      Arith.absurd({Nat.is_lt(0n, c) == True{} : Bool}, Arith.bool_false_ne_true(hab))
    case 0n 1n+_ 0n:
      hbc
    case 0n 1n+_ 1n+_:
      {==}
    case 1n+ap 0n _:
      Arith.absurd({Nat.is_lt(1n+ap, c) == True{} : Bool}, Arith.bool_false_ne_true(hab))
    case 1n+ap 1n+bp 0n:
      Arith.absurd({Nat.is_lt(1n+ap, 0n) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case 1n+ap 1n+bp 1n+cp:
      nat_lt_trans(ap, bp, cp, hab, hbc)

law cmp_gt_to_lt_rev:
  for a: Nat
  for b: Nat
  for h: {Nat.cmp(a, b) == GT{} : Cmp}
  {Nat.cmp(b, a) == LT{} : Cmp}

def cmp_gt_to_lt_rev(a, b, h):
  match a b:
    case 0n 0n:
      Arith.absurd({EQ{} == LT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, EQ{}, GT{}, Cmp.is_gt, h)))
    case 0n 1n+bp:
      Arith.absurd({GT{} == LT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, LT{}, GT{}, Cmp.is_gt, h)))
    case 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp:
      cmp_gt_to_lt_rev(ap, bp, h)

law cmp_gt_trans:
  for a: Nat
  for b: Nat
  for c: Nat
  for hab: {Nat.cmp(a, b) == GT{} : Cmp}
  for hbc: {Nat.cmp(b, c) == GT{} : Cmp}
  {Nat.cmp(a, c) == GT{} : Cmp}

def cmp_gt_trans(a, b, c, hab, hbc):
  match a b c:
    case 0n 0n _:
      Arith.absurd({Nat.cmp(0n, c) == GT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, EQ{}, GT{}, Cmp.is_gt, hab)))
    case 0n 1n+_ _:
      Arith.absurd({Nat.cmp(0n, c) == GT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, LT{}, GT{}, Cmp.is_gt, hab)))
    case 1n+_ 0n 0n:
      Arith.absurd({GT{} == GT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, EQ{}, GT{}, Cmp.is_gt, hbc)))
    case 1n+ap 0n 1n+cp:
      Arith.absurd({Nat.cmp(ap, cp) == GT{} : Cmp}, Arith.bool_false_ne_true(cong(Cmp, Bool, LT{}, GT{}, Cmp.is_gt, hbc)))
    case 1n+_ 1n+_ 0n:
      {==}
    case 1n+ap 1n+bp 1n+cp:
      cmp_gt_trans(ap, bp, cp, hab, hbc)

def entry_list_disc(xs: List<&2, M.SelectedEntry>) -> Type:
  match xs:
    case Nil{}:
      Empty
    case _ <> _:
      Unit

law entry_cons_ne_nil:
  for -x: M.SelectedEntry
  for -xs: List<&2, M.SelectedEntry>
  for e: {x <> xs == Nil{} : List<&2, M.SelectedEntry>}
  Empty

def entry_cons_ne_nil(x, xs, e):
  %e : entry_list_disc(_)
  Unit{}

# =============================================================================
# Section 1: Law 1 (`selector_momentum_spec`) — 8 ContentSelector Guarantees
# =============================================================================

# --- 1.1: Phase Ordering (Contracts strictly precede Users) ---

law all_contracts_append:
  for xs: List<&2, M.SelectedEntry>
  for ys: List<&2, M.SelectedEntry>
  for hx: {M.all_contracts(xs) == True{} : Bool}
  for hy: {M.all_contracts(ys) == True{} : Bool}
  {M.all_contracts(M.entry_append(xs, ys)) == True{} : Bool}

def all_contracts_append(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      hy
    case M.SEntry{k, _, _, _, _, _, _} <> rest:
      match k:
        case M.KindContract{}:
          all_contracts_append(rest, ys, hx, hy)
        case M.KindUser{}:
          Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hx))

law all_users_append:
  for xs: List<&2, M.SelectedEntry>
  for ys: List<&2, M.SelectedEntry>
  for hx: {M.all_users(xs) == True{} : Bool}
  for hy: {M.all_users(ys) == True{} : Bool}
  {M.all_users(M.entry_append(xs, ys)) == True{} : Bool}

def all_users_append(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      hy
    case M.SEntry{k, _, _, _, _, _, _} <> rest:
      match k:
        case M.KindUser{}:
          all_users_append(rest, ys, hx, hy)
        case M.KindContract{}:
          Arith.absurd({False{} == True{} : Bool}, Arith.bool_false_ne_true(hx))

law contracts_then_users_ok:
  for xs: List<&2, M.SelectedEntry>
  for ys: List<&2, M.SelectedEntry>
  for hx: {M.all_contracts(xs) == True{} : Bool}
  for hy: {M.all_users(ys) == True{} : Bool}
  {M.contracts_precede_users(M.entry_append(xs, ys)) == True{} : Bool}

def contracts_then_users_ok(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      match ys:
        case Nil{}:
          {==}
        case M.SEntry{k, _, _, _, _, _, _} <> yrest:
          match k:
            case M.KindUser{}:
              hy
            case M.KindContract{}:
              Arith.absurd({M.contracts_precede_users(yrest) == True{} : Bool}, Arith.bool_false_ne_true(hy))
    case M.SEntry{k, _, _, _, _, _, _} <> rest:
      match k:
        case M.KindContract{}:
          contracts_then_users_ok(rest, ys, hx, hy)
        case M.KindUser{}:
          Arith.absurd({M.all_users(M.entry_append(rest, ys)) == True{} : Bool}, Arith.bool_false_ne_true(hx))

law descs_to_entries_all_contracts:
  for ds: List<&2, M.DescSpec>
  for +bid: Nat
  {M.all_contracts(M.descs_to_entries(ds, bid)) == True{} : Bool}

def descs_to_entries_all_contracts(ds, bid):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, _, _} <> rest:
      descs_to_entries_all_contracts(rest, bid)

law batch_to_entries_all_contracts:
  for +cb: M.ContractBatch
  {M.all_contracts(M.batch_to_entries(cb)) == True{} : Bool}

def batch_to_entries_all_contracts(cb):
  match cb:
    case M.CBatch{+bid, pa, ph, pw, pp, +ds, _}:
      all_contracts_append(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}], descs_to_entries_all_contracts(ds, bid), {==})

law apply_one_cb_step_all_contracts:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.all_contracts(M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))) == True{} : Bool}

def apply_one_cb_step_all_contracts(already, fits, cb, u, b, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      batch_to_entries_all_contracts(cb)
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          {==}

law apply_one_cb_all_contracts:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.all_contracts(M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk))) == True{} : Bool}

def apply_one_cb_all_contracts(cb, u, b, sk):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_one_cb_step_all_contracts(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk)

law join_phases_entries:
  for +p1: M.SelectRes
  for +p2: M.SelectRes
  {M.sel_entries(M.join_phases(p1, p2)) == M.entry_append(M.sel_entries(p1), M.sel_entries(p2)) : List<&2, M.SelectedEntry>}

def join_phases_entries(p1, p2):
  match p1 p2:
    case M.SRes{_, _, _} M.SRes{_, _, _}:
      {==}

law join_phases_usage:
  for +p1: M.SelectRes
  for +p2: M.SelectRes
  {M.sel_usage(M.join_phases(p1, p2)) == M.sel_usage(p2) : M.Usage}

def join_phases_usage(p1, p2):
  match p1 p2:
    case M.SRes{_, _, _} M.SRes{_, _, _}:
      {==}

law select_contracts_all_contracts:
  for +cbs: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.all_contracts(M.sel_entries(M.select_contracts(cbs, u, b, sk))) == True{} : Bool}

def select_contracts_all_contracts(cbs, u, b, sk):
  match cbs:
    case Nil{}:
      {==}
    case +cb <> +rest:
      +step = M.apply_one_contract_batch(cb, u, b, sk)
      +tail_res = M.select_contracts(rest, M.sel_usage(step), b, M.sel_skipped(step))
      e_join = join_phases_entries(step, tail_res)
      Equal.trans(Bool,
        M.all_contracts(M.sel_entries(M.join_phases(step, tail_res))),
        M.all_contracts(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res))),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), M.all_contracts, e_join),
        all_contracts_append(M.sel_entries(step), M.sel_entries(tail_res), apply_one_cb_all_contracts(cb, u, b, sk), select_contracts_all_contracts(rest, M.sel_usage(step), b, M.sel_skipped(step))))

law apply_one_user_step_all_users:
  for already: Bool
  for fits: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  {M.all_users(M.sel_entries(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk))) == True{} : Bool}

def apply_one_user_step_all_users(already, fits, addr, height, wire, proto, plasma, u, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      {==}
    case False{} False{}:
      {==}

law apply_one_user_all_users:
  for +uc: M.UserCand
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.all_users(M.sel_entries(M.apply_one_user(uc, u, b, sk))) == True{} : Bool}

def apply_one_user_all_users(uc, u, b, sk):
  match uc:
    case M.UCand{+addr, height, _, _, +wire, +proto, +plasma, valid}:
      apply_one_user_step_all_users(M.check_skipped_addr(sk, addr), Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)), addr, height, wire, proto, plasma, u, sk)

law select_users_all_users:
  for +us: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.all_users(M.sel_entries(M.select_users(us, u, b, sk))) == True{} : Bool}

def select_users_all_users(us, u, b, sk):
  match us:
    case Nil{}:
      {==}
    case +uc <> +rest:
      +step = M.apply_one_user(uc, u, b, sk)
      +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
      e_join = join_phases_entries(step, tail_res)
      Equal.trans(Bool,
        M.all_users(M.sel_entries(M.join_phases(step, tail_res))),
        M.all_users(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res))),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), M.all_users, e_join),
        all_users_append(M.sel_entries(step), M.sel_entries(tail_res), apply_one_user_all_users(uc, u, b, sk), select_users_all_users(rest, M.sel_usage(step), b, M.sel_skipped(step))))

law selector_contracts_precede_users_pf:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  {M.contracts_precede_users(M.sel_entries(M.select_momentum(contracts, users, base_u, b))) == True{} : Bool}

def selector_contracts_precede_users_pf(contracts, users, base_u, b):
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  e_join = join_phases_entries(p1, p2)
  Equal.trans(Bool,
    M.contracts_precede_users(M.sel_entries(M.join_phases(p1, p2))),
    M.contracts_precede_users(M.entry_append(M.sel_entries(p1), M.sel_entries(p2))),
    True{},
    cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(p1, p2)), M.entry_append(M.sel_entries(p1), M.sel_entries(p2)), M.contracts_precede_users, e_join),
    contracts_then_users_ok(M.sel_entries(p1), M.sel_entries(p2), select_contracts_all_contracts(contracts, base_u, b, Nil{}), select_users_all_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))))

# --- 1.2: Atomic Contract Batch ---

law len_entry_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  {List.length(&2, M.SelectedEntry, M.entry_append(xs, ys))
   == Nat.add(List.length(&2, M.SelectedEntry, xs), List.length(&2, M.SelectedEntry, ys)) : Nat}

def len_entry_append(xs, ys):
  match xs:
    case Nil{}:
      {==}
    case _ <> +rest:
      cong(Nat, Nat,
        List.length(&2, M.SelectedEntry, M.entry_append(rest, ys)),
        Nat.add(List.length(&2, M.SelectedEntry, rest), List.length(&2, M.SelectedEntry, ys)),
        x => 1n+x,
        len_entry_append(rest, ys))

law len_descs_to_entries:
  for +ds: List<&2, M.DescSpec>
  for +bid: Nat
  {List.length(&2, M.SelectedEntry, M.descs_to_entries(ds, bid)) == List.length(&2, M.DescSpec, ds) : Nat}

def len_descs_to_entries(ds, bid):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, _, _} <> +rest:
      cong(Nat, Nat, List.length(&2, M.SelectedEntry, M.descs_to_entries(rest, bid)), List.length(&2, M.DescSpec, rest), x => 1n+x, len_descs_to_entries(rest, bid))

law len_batch_to_entries:
  for +cb: M.ContractBatch
  {List.length(&2, M.SelectedEntry, M.batch_to_entries(cb)) == 1n+List.length(&2, M.DescSpec, M.cb_descs(cb)) : Nat}

def len_batch_to_entries(cb):
  match cb:
    case M.CBatch{+bid, pa, ph, pw, pp, +ds, _}:
      e1 = len_entry_append(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}])
      e2 = cong(Nat, Nat, List.length(&2, M.SelectedEntry, M.descs_to_entries(ds, bid)), List.length(&2, M.DescSpec, ds), x => Nat.add(x, 1n), len_descs_to_entries(ds, bid))
      e3 = Equal.trans(Nat, Nat.add(List.length(&2, M.DescSpec, ds), 1n), 1n+Nat.add(List.length(&2, M.DescSpec, ds), 0n), 1n+List.length(&2, M.DescSpec, ds),
        Arith.add_succ_r(List.length(&2, M.DescSpec, ds), 0n),
        cong(Nat, Nat, Nat.add(List.length(&2, M.DescSpec, ds), 0n), List.length(&2, M.DescSpec, ds), x => 1n+x, Arith.add_zero_r(List.length(&2, M.DescSpec, ds))))
      Equal.trans(Nat,
        List.length(&2, M.SelectedEntry, M.batch_to_entries(M.CBatch{bid, pa, ph, pw, pp, ds, True{}})),
        Nat.add(List.length(&2, M.DescSpec, ds), 1n),
        1n+List.length(&2, M.DescSpec, ds),
        Equal.trans(Nat,
          List.length(&2, M.SelectedEntry, M.entry_append(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}])),
          Nat.add(List.length(&2, M.SelectedEntry, M.descs_to_entries(ds, bid)), 1n),
          Nat.add(List.length(&2, M.DescSpec, ds), 1n),
          e1, e2),
        e3)

law entries_all_batch_id_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  for +bid: Nat
  for hx: {M.entries_all_batch_id(xs, bid) == True{} : Bool}
  for hy: {M.entries_all_batch_id(ys, bid) == True{} : Bool}
  {M.entries_all_batch_id(M.entry_append(xs, ys), bid) == True{} : Bool}

def entries_all_batch_id_append(xs, ys, bid, hx, hy):
  match xs:
    case Nil{}:
      hy
    case M.SEntry{+k, _, _, +id, _, _, _} <> +rest:
      and_k(Bool.and(M.kind_is_contract(k), Nat.is_eq(id, bid)), M.entries_all_batch_id(rest, bid),
        {Bool.and(Bool.and(M.kind_is_contract(k), Nat.is_eq(id, bid)), M.entries_all_batch_id(M.entry_append(rest, ys), bid)) == True{} : Bool},
        hx,
        h1 => hrest =>
          Arith.bool_and_intro(
            Bool.and(M.kind_is_contract(k), Nat.is_eq(id, bid)),
            M.entries_all_batch_id(M.entry_append(rest, ys), bid),
            h1, entries_all_batch_id_append(rest, ys, bid, hrest, hy)))

law descs_to_entries_batch_id:
  for +ds: List<&2, M.DescSpec>
  for +bid: Nat
  {M.entries_all_batch_id(M.descs_to_entries(ds, bid), bid) == True{} : Bool}

def descs_to_entries_batch_id(ds, bid):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, _, _} <> +rest:
      Arith.bool_and_intro(Nat.is_eq(bid, bid), M.entries_all_batch_id(M.descs_to_entries(rest, bid), bid), Arith.nat_eq_refl(bid), descs_to_entries_batch_id(rest, bid))

law batch_to_entries_batch_id:
  for +cb: M.ContractBatch
  {M.entries_all_batch_id(M.batch_to_entries(cb), M.cb_id(cb)) == True{} : Bool}

def batch_to_entries_batch_id(cb):
  match cb:
    case M.CBatch{+bid, pa, ph, pw, pp, +ds, _}:
      entries_all_batch_id_append(
        M.descs_to_entries(ds, bid),
        [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}],
        bid,
        descs_to_entries_batch_id(ds, bid),
        Arith.bool_and_intro(Nat.is_eq(bid, bid), True{}, Arith.nat_eq_refl(bid), {==}))

law apply_cb_atomic_len_step:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {Bool.or(
     Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))), 0n),
     Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))), 1n+List.length(&2, M.DescSpec, M.cb_descs(cb)))) == True{} : Bool}

def apply_cb_atomic_len_step(already, fits, cb, u, b, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      e_len = len_batch_to_entries(cb)
      h_eq = Equal.trans(Bool,
        Nat.is_eq(List.length(&2, M.SelectedEntry, M.batch_to_entries(cb)), 1n+List.length(&2, M.DescSpec, M.cb_descs(cb))),
        Nat.is_eq(1n+List.length(&2, M.DescSpec, M.cb_descs(cb)), 1n+List.length(&2, M.DescSpec, M.cb_descs(cb))),
        True{},
        cong(Nat, Bool, List.length(&2, M.SelectedEntry, M.batch_to_entries(cb)), 1n+List.length(&2, M.DescSpec, M.cb_descs(cb)), x => Nat.is_eq(x, 1n+List.length(&2, M.DescSpec, M.cb_descs(cb))), e_len),
        Arith.nat_eq_refl(1n+List.length(&2, M.DescSpec, M.cb_descs(cb))))
      bool_or_true_r(Nat.is_eq(List.length(&2, M.SelectedEntry, M.batch_to_entries(cb)), 0n), Nat.is_eq(List.length(&2, M.SelectedEntry, M.batch_to_entries(cb)), 1n+List.length(&2, M.DescSpec, M.cb_descs(cb))), h_eq)
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          {==}

law apply_cb_atomic_id_step:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_all_batch_id(M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)), M.cb_id(cb)) == True{} : Bool}

def apply_cb_atomic_id_step(already, fits, cb, u, b, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      batch_to_entries_batch_id(cb)
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          {==}

law selector_contract_batch_atomic_len_pf:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {Bool.or(
     Nat.is_eq(List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk))), 0n),
     Nat.is_eq(
       List.length(&2, M.SelectedEntry, M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk))),
       1n+List.length(&2, M.DescSpec, M.cb_descs(cb)))) == True{} : Bool}

def selector_contract_batch_atomic_len_pf(cb, u, b, sk):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_cb_atomic_len_step(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk)

law selector_contract_batch_atomic_id_pf:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_all_batch_id(M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk)), M.cb_id(cb)) == True{} : Bool}

def selector_contract_batch_atomic_id_pf(cb, u, b, sk):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_cb_atomic_id_step(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk)

# --- 1.3 & 1.4: Skipped Address Contiguity & Progress on Other Addresses ---

law entries_has_addr_append_go:
  for c: Bool
  for r1: Bool
  for r2: Bool
  {Bool.or(c, Bool.or(r1, r2)) == Bool.or(Bool.or(c, r1), r2) : Bool}

def entries_has_addr_append_go(c, r1, r2):
  match c:
    case True{}:
      {==}
    case False{}:
      {==}

law entries_has_addr_append_clean:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  for +target: Nat
  {M.entries_has_addr(M.entry_append(xs, ys), target)
   == Bool.or(M.entries_has_addr(xs, target), M.entries_has_addr(ys, target)) : Bool}

def entries_has_addr_append_clean(xs, ys, target):
  match xs:
    case Nil{}:
      {==}
    case M.SEntry{_, +a, _, _, _, _, _} <> +rest:
      Equal.trans(Bool,
        Bool.or(Nat.is_eq(a, target), M.entries_has_addr(M.entry_append(rest, ys), target)),
        Bool.or(Nat.is_eq(a, target), Bool.or(M.entries_has_addr(rest, target), M.entries_has_addr(ys, target))),
        Bool.or(Bool.or(Nat.is_eq(a, target), M.entries_has_addr(rest, target)), M.entries_has_addr(ys, target)),
        cong(Bool, Bool, M.entries_has_addr(M.entry_append(rest, ys), target), Bool.or(M.entries_has_addr(rest, target), M.entries_has_addr(ys, target)), x => Bool.or(Nat.is_eq(a, target), x), entries_has_addr_append_clean(rest, ys, target)),
        entries_has_addr_append_go(Nat.is_eq(a, target), M.entries_has_addr(rest, target), M.entries_has_addr(ys, target)))

law apply_one_user_step_preserves_sk:
  for already: Bool
  for fits: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  for +target: Nat
  for h_mem: {M.nat_list_mem(sk, target) == True{} : Bool}
  {M.nat_list_mem(M.sel_skipped(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)), target) == True{} : Bool}

def apply_one_user_step_preserves_sk(already, fits, addr, height, wire, proto, plasma, u, sk, target, h_mem):
  match already fits:
    case True{} _:
      h_mem
    case False{} True{}:
      h_mem
    case False{} False{}:
      bool_or_true_r(Nat.is_eq(addr, target), M.nat_list_mem(sk, target), h_mem)

law apply_one_user_step_no_emit:
  for already: Bool
  for fits: Bool
  for eq_at: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  for +target: Nat
  for hal: {M.nat_list_mem(sk, addr) == already : Bool}
  for heq: {Nat.is_eq(addr, target) == eq_at : Bool}
  for h_mem: {M.nat_list_mem(sk, target) == True{} : Bool}
  {M.entries_has_addr(M.sel_entries(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)), target) == False{} : Bool}

def apply_one_user_step_no_emit(already, fits, eq_at, addr, height, wire, proto, plasma, u, sk, target, hal, heq, h_mem):
  match already fits eq_at:
    case True{} _ _:
      {==}
    case False{} False{} _:
      {==}
    case False{} True{} True{}:
      e_at = Arith.nat_eq_to_equal(addr, target, heq)
      h_contra = Equal.trans(Bool, True{}, M.nat_list_mem(sk, target), False{},
        Equal.sym(Bool, M.nat_list_mem(sk, target), True{}, h_mem),
        Equal.trans(Bool, M.nat_list_mem(sk, target), M.nat_list_mem(sk, addr), False{},
          cong(Nat, Bool, target, addr, x => M.nat_list_mem(sk, x), Equal.sym(Nat, addr, target, e_at)),
          hal))
      Arith.absurd({Bool.or(Nat.is_eq(addr, target), False{}) == False{} : Bool}, Arith.bool_true_ne_false(h_contra))
    case False{} True{} False{}:
      bool_or_false_l(Nat.is_eq(addr, target), False{}, heq)

law select_users_skipped_no_emit:
  for +us: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for +target: Nat
  for h_mem: {M.nat_list_mem(sk, target) == True{} : Bool}
  {M.entries_has_addr(M.sel_entries(M.select_users(us, u, b, sk)), target) == False{} : Bool}

def select_users_skipped_no_emit(us, u, b, sk, target, h_mem):
  match us:
    case Nil{}:
      {==}
    case M.UCand{+addr, height, price, hash, +wire, +proto, +plasma, valid} <> +rest:
      +uc = {M.UCand{addr, height, price, hash, wire, proto, plasma, valid} : M.UserCand}
      +step = M.apply_one_user(uc, u, b, sk)
      +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
      +al = M.check_skipped_addr(sk, addr)
      +ft = Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b))
      dup_k(Bool, M.nat_list_mem(sk, target), True{},
        {M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), target) == False{} : Bool},
        h_mem,
        hm1 => hm2 =>
          h_step_f = apply_one_user_step_no_emit(al, ft, Nat.is_eq(addr, target), addr, height, wire, proto, plasma, u, sk, target, {==}, {==}, hm1)
          h_sk1 = apply_one_user_step_preserves_sk(al, ft, addr, height, wire, proto, plasma, u, sk, target, hm2)
          h_tail_f = select_users_skipped_no_emit(rest, M.sel_usage(step), b, M.sel_skipped(step), target, h_sk1)
          e1 = cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), es => M.entries_has_addr(es, target), join_phases_entries(step, tail_res))
          e2 = entries_has_addr_append_clean(M.sel_entries(step), M.sel_entries(tail_res), target)
          e3 = Equal.trans(Bool, Bool.or(M.entries_has_addr(M.sel_entries(step), target), M.entries_has_addr(M.sel_entries(tail_res), target)), M.entries_has_addr(M.sel_entries(tail_res), target), False{},
            bool_or_false_l(M.entries_has_addr(M.sel_entries(step), target), M.entries_has_addr(M.sel_entries(tail_res), target), h_step_f),
            h_tail_f)
          Equal.trans(Bool,
            M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), target),
            Bool.or(M.entries_has_addr(M.sel_entries(step), target), M.entries_has_addr(M.sel_entries(tail_res), target)),
            False{},
            Equal.trans(Bool,
              M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), target),
              M.entries_has_addr(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), target),
              Bool.or(M.entries_has_addr(M.sel_entries(step), target), M.entries_has_addr(M.sel_entries(tail_res), target)),
              e1, e2),
            e3))

law apply_one_user_nil_records_sk_step:
  for already: Bool
  for fits: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  for hal: {M.nat_list_mem(sk, addr) == already : Bool}
  for hnil: {M.sel_entries(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)) == Nil{} : List<&2, M.SelectedEntry>}
  {M.nat_list_mem(M.sel_skipped(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)), addr) == True{} : Bool}

def apply_one_user_nil_records_sk_step(already, fits, addr, height, wire, proto, plasma, u, sk, hal, hnil):
  match already fits:
    case True{} _:
      hal
    case False{} True{}:
      Arith.absurd({M.nat_list_mem(sk, addr) == True{} : Bool}, entry_cons_ne_nil(M.SEntry{M.KindUser{}, addr, height, 0n, wire, proto, plasma}, Nil{}, hnil))
    case False{} False{}:
      cong(Bool, Bool, Nat.is_eq(addr, addr), True{}, x => Bool.or(x, M.nat_list_mem(sk, addr)), Arith.nat_eq_refl(addr))

law apply_one_user_nil_records_sk:
  for +uc: M.UserCand
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for hnil: {M.sel_entries(M.apply_one_user(uc, u, b, sk)) == Nil{} : List<&2, M.SelectedEntry>}
  {M.nat_list_mem(M.sel_skipped(M.apply_one_user(uc, u, b, sk)), M.uc_addr(uc)) == True{} : Bool}

def apply_one_user_nil_records_sk(uc, u, b, sk, hnil):
  match uc:
    case M.UCand{+addr, height, _, _, +wire, +proto, +plasma, valid}:
      apply_one_user_nil_records_sk_step(M.check_skipped_addr(sk, addr), Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)), addr, height, wire, proto, plasma, u, sk, {==}, hnil)

law select_users_nil_skips_tail_pf:
  for +uc: M.UserCand
  for +rest: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for hnil: {M.sel_entries(M.apply_one_user(uc, u, b, sk)) == Nil{} : List<&2, M.SelectedEntry>}
  {M.entries_has_addr(M.sel_entries(M.select_users(uc <> rest, u, b, sk)), M.uc_addr(uc)) == False{} : Bool}

def select_users_nil_skips_tail_pf(uc, rest, u, b, sk, hnil):
  +step = M.apply_one_user(uc, u, b, sk)
  +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
  dup_k(List<&2, M.SelectedEntry>, M.sel_entries(step), Nil{},
    {M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), M.uc_addr(uc)) == False{} : Bool},
    hnil,
    hn1 => hn2 =>
      h_sk = apply_one_user_nil_records_sk(uc, u, b, sk, hn1)
      e1 = cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), es => M.entries_has_addr(es, M.uc_addr(uc)), join_phases_entries(step, tail_res))
      e2 = cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(step), Nil{}, es => M.entries_has_addr(M.entry_append(es, M.sel_entries(tail_res)), M.uc_addr(uc)), hn2)
      Equal.trans(Bool,
        M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), M.uc_addr(uc)),
        M.entries_has_addr(M.sel_entries(tail_res), M.uc_addr(uc)),
        False{},
        Equal.trans(Bool,
          M.entries_has_addr(M.sel_entries(M.join_phases(step, tail_res)), M.uc_addr(uc)),
          M.entries_has_addr(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), M.uc_addr(uc)),
          M.entries_has_addr(M.sel_entries(tail_res), M.uc_addr(uc)),
          e1, e2),
        select_users_skipped_no_emit(rest, M.sel_usage(step), b, M.sel_skipped(step), M.uc_addr(uc), h_sk)))

law law4_step1:
  for al1: Bool
  for +a1: Nat
  for +h1: Nat
  for +w1: Nat
  for +pr1: Nat
  for +pl1: Nat
  for +a2: Nat
  for +h2: Nat
  for +p2: Nat
  for +hs2: Nat
  for +w2: Nat
  for +pr2: Nat
  for +pl2: Nat
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for h_neq: {Nat.is_eq(a1, a2) == False{} : Bool}
  for h_not_sk: {M.nat_list_mem(sk, a2) == False{} : Bool}
  for h_fits2: {M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b) == True{} : Bool}
  {M.entries_has_addr(
     M.sel_entries(M.join_phases(
       M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk),
       M.select_users([M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, True{}}],
         M.sel_usage(M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk)), b,
         M.sel_skipped(M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk))))),
     a2) == True{} : Bool}
  & {M.entries_has_addr(
       M.sel_entries(M.join_phases(
         M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk),
         M.select_users([M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, True{}}],
           M.sel_usage(M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk)), b,
           M.sel_skipped(M.apply_one_user_step(al1, False{}, a1, h1, w1, pr1, pl1, u, sk))))),
       a1) == False{} : Bool}

def law4_step1(al1, a1, h1, w1, pr1, pl1, a2, h2, p2, hs2, w2, pr2, pl2, u, b, sk, h_neq, h_not_sk, h_fits2):
  match al1:
    case True{}:
      %Equal.sym(Bool, M.nat_list_mem(sk, a2), False{}, h_not_sk) :
        {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, sk}, M.join_phases(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk)), M.sel_skipped(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk))}))), a2) == True{} : Bool}
        & {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, sk}, M.join_phases(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk)), M.sel_skipped(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, sk))}))), a1) == False{} : Bool}
      %Equal.sym(Bool, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), True{}, h_fits2) :
        {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, sk}, M.join_phases(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk)), M.sel_skipped(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk))}))), a2) == True{} : Bool}
        & {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, sk}, M.join_phases(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk)), M.sel_skipped(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, sk))}))), a1) == False{} : Bool}
      (cong(Bool, Bool, Nat.is_eq(a2, a2), True{}, x => Bool.or(x, False{}), Arith.nat_eq_refl(a2)),
       bool_or_false_l(Nat.is_eq(a2, a1), False{}, Equal.trans(Bool, Nat.is_eq(a2, a1), Nat.is_eq(a1, a2), False{}, nat_eq_sym(a2, a1), h_neq)))
    case False{}:
      dup_k(Bool, Nat.is_eq(a1, a2), False{},
        {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.select_users([M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, True{}}], u, b, a1 <> sk))), a2) == True{} : Bool}
        & {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.select_users([M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, True{}}], u, b, a1 <> sk))), a1) == False{} : Bool},
        h_neq,
        hne1 => hne2 =>
          h_sk2 = Equal.trans(Bool, Bool.or(Nat.is_eq(a1, a2), M.nat_list_mem(sk, a2)), M.nat_list_mem(sk, a2), False{},
            bool_or_false_l(Nat.is_eq(a1, a2), M.nat_list_mem(sk, a2), hne1), h_not_sk)
          %Equal.sym(Bool, M.nat_list_mem(a1 <> sk, a2), False{}, h_sk2) :
            {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.join_phases(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk)), M.sel_skipped(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk))}))), a2) == True{} : Bool}
            & {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.join_phases(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk)), M.sel_skipped(M.apply_one_user_step(_, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), a2, h2, w2, pr2, pl2, u, a1 <> sk))}))), a1) == False{} : Bool}
          %Equal.sym(Bool, M.usage_fits(M.usage_add(u, M.Use{w2, pr2, pl2, 0n, 1n}), b), True{}, h_fits2) :
            {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.join_phases(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk)), M.sel_skipped(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk))}))), a2) == True{} : Bool}
            & {M.entries_has_addr(M.sel_entries(M.join_phases(M.SRes{Nil{}, u, a1 <> sk}, M.join_phases(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk), M.SRes{Nil{}, M.sel_usage(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk)), M.sel_skipped(M.apply_one_user_step(False{}, _, a2, h2, w2, pr2, pl2, u, a1 <> sk))}))), a1) == False{} : Bool}
          (cong(Bool, Bool, Nat.is_eq(a2, a2), True{}, x => Bool.or(x, False{}), Arith.nat_eq_refl(a2)),
           bool_or_false_l(Nat.is_eq(a2, a1), False{}, Equal.trans(Bool, Nat.is_eq(a2, a1), Nat.is_eq(a1, a2), False{}, nat_eq_sym(a2, a1), hne2))))

law selector_skipped_continues_pf:
  for +u1: M.UserCand
  for +u2: M.UserCand
  for +base_u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for hv1: {M.uc_valid(u1) == False{} : Bool}
  for hv2: {M.uc_valid(u2) == True{} : Bool}
  for h_neq: {Nat.is_eq(M.uc_addr(u1), M.uc_addr(u2)) == False{} : Bool}
  for h_not_sk: {M.nat_list_mem(sk, M.uc_addr(u2)) == False{} : Bool}
  for h_fits2: {M.usage_fits(M.usage_add(base_u, M.uc_usage(u2)), b) == True{} : Bool}
  {M.entries_has_addr(M.sel_entries(M.select_users([u1, u2], base_u, b, sk)), M.uc_addr(u2)) == True{} : Bool}
  & {M.entries_has_addr(M.sel_entries(M.select_users([u1, u2], base_u, b, sk)), M.uc_addr(u1)) == False{} : Bool}

def selector_skipped_continues_pf(u1, u2, base_u, b, sk, hv1, hv2, h_neq, h_not_sk, h_fits2):
  match u1 u2:
    case M.UCand{+a1, +h1, +p1, +hs1, +w1, +pr1, +pl1, True{}} M.UCand{+a2, +h2, +p2, +hs2, +w2, +pr2, +pl2, v2}:
      Arith.absurd(
        {M.entries_has_addr(M.sel_entries(M.select_users([M.UCand{a1, h1, p1, hs1, w1, pr1, pl1, True{}}, M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, v2}], base_u, b, sk)), a2) == True{} : Bool}
        & {M.entries_has_addr(M.sel_entries(M.select_users([M.UCand{a1, h1, p1, hs1, w1, pr1, pl1, True{}}, M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, v2}], base_u, b, sk)), a1) == False{} : Bool},
        Arith.bool_true_ne_false(hv1))
    case M.UCand{+a1, +h1, +p1, +hs1, +w1, +pr1, +pl1, False{}} M.UCand{+a2, +h2, +p2, +hs2, +w2, +pr2, +pl2, False{}}:
      Arith.absurd(
        {M.entries_has_addr(M.sel_entries(M.select_users([M.UCand{a1, h1, p1, hs1, w1, pr1, pl1, False{}}, M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, False{}}], base_u, b, sk)), a2) == True{} : Bool}
        & {M.entries_has_addr(M.sel_entries(M.select_users([M.UCand{a1, h1, p1, hs1, w1, pr1, pl1, False{}}, M.UCand{a2, h2, p2, hs2, w2, pr2, pl2, False{}}], base_u, b, sk)), a1) == False{} : Bool},
        Arith.bool_false_ne_true(hv2))
    case M.UCand{+a1, +h1, +p1, +hs1, +w1, +pr1, +pl1, False{}} M.UCand{+a2, +h2, +p2, +hs2, +w2, +pr2, +pl2, True{}}:
      law4_step1(M.check_skipped_addr(sk, a1), a1, h1, w1, pr1, pl1, a2, h2, p2, hs2, w2, pr2, pl2, base_u, b, sk, h_neq, h_not_sk, h_fits2)

# --- 1.5: All 5 Budgets Preserved ---

def FiveOk(+u: M.Usage, +b: M.Budgets) -> Type:
  {M.usage_within_wire(u, b) == True{} : Bool}
  & {M.usage_within_proto(u, b) == True{} : Bool}
  & {M.usage_within_plasma(u, b) == True{} : Bool}
  & {M.usage_within_contract_cnt(u, b) == True{} : Bool}
  & {M.usage_within_account_cnt(u, b) == True{} : Bool}

law usage_fits_to_five:
  for +u: M.Usage
  for +b: M.Budgets
  for hf: {M.usage_fits(u, b) == True{} : Bool}
  FiveOk(u, b)

def usage_fits_to_five(u, b, hf):
  and_k(M.usage_within_wire(u, b),
    Bool.and(M.usage_within_proto(u, b), Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)))),
    FiveOk(u, b), hf,
    hw => hr1 => and_k(M.usage_within_proto(u, b),
      Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b))),
      FiveOk(u, b), hr1,
      hp => hr2 => and_k(M.usage_within_plasma(u, b),
        Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)),
        FiveOk(u, b), hr2,
        hpl => hr3 => and_k(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b),
          FiveOk(u, b), hr3,
          hcb => hab => (hw, (hp, (hpl, (hcb, hab))))))))

def apply_cb_step_five_clean(
  already: Bool,
  fits: Bool,
  +cb: M.ContractBatch,
  +u: M.Usage,
  +b: M.Budgets,
  +sk: List<&2, Nat>,
  valid: Bool,
  hfits_eq: {Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb)), b)) == fits : Bool},
  h5: FiveOk(u, b)
) -> FiveOk(M.sel_usage(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)), b):
  match already fits:
    case True{} _:
      h5
    case False{} True{}:
      and_k(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb)), b), FiveOk(M.usage_add(u, M.batch_usage(cb)), b), hfits_eq,
        _ => huf => usage_fits_to_five(M.usage_add(u, M.batch_usage(cb)), b, huf))
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          h5

law apply_one_cb_five:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for h5: FiveOk(u, b)
  FiveOk(M.sel_usage(M.apply_one_contract_batch(cb, u, b, sk)), b)

def apply_one_cb_five(cb, u, b, sk, h5):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, +valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_cb_step_five_clean(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk, valid, {==}, h5)

law select_contracts_five:
  for +cbs: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for h5: FiveOk(u, b)
  FiveOk(M.sel_usage(M.select_contracts(cbs, u, b, sk)), b)

def select_contracts_five(cbs, u, b, sk, h5):
  match cbs:
    case Nil{}:
      h5
    case +cb <> +rest:
      +step = M.apply_one_contract_batch(cb, u, b, sk)
      +tail_res = M.select_contracts(rest, M.sel_usage(step), b, M.sel_skipped(step))
      %Equal.sym(M.Usage, M.sel_usage(M.join_phases(step, tail_res)), M.sel_usage(tail_res), join_phases_usage(step, tail_res)) : FiveOk(_, b)
      select_contracts_five(rest, M.sel_usage(step), b, M.sel_skipped(step), apply_one_cb_five(cb, u, b, sk, h5))

def apply_user_step_five_clean(
  already: Bool,
  fits: Bool,
  +addr: Nat,
  height: Nat,
  +wire: Nat,
  +proto: Nat,
  +plasma: Nat,
  +u: M.Usage,
  +b: M.Budgets,
  +sk: List<&2, Nat>,
  valid: Bool,
  hfits_eq: {Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)) == fits : Bool},
  h5: FiveOk(u, b)
) -> FiveOk(M.sel_usage(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)), b):
  match already fits:
    case True{} _:
      h5
    case False{} True{}:
      and_k(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b), FiveOk(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b), hfits_eq,
        _ => huf => usage_fits_to_five(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b, huf))
    case False{} False{}:
      h5

law apply_one_user_five:
  for +uc: M.UserCand
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for h5: FiveOk(u, b)
  FiveOk(M.sel_usage(M.apply_one_user(uc, u, b, sk)), b)

def apply_one_user_five(uc, u, b, sk, h5):
  match uc:
    case M.UCand{+addr, height, _, _, +wire, +proto, +plasma, +valid}:
      apply_user_step_five_clean(M.check_skipped_addr(sk, addr), Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)), addr, height, wire, proto, plasma, u, b, sk, valid, {==}, h5)

law select_users_five:
  for +us: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for h5: FiveOk(u, b)
  FiveOk(M.sel_usage(M.select_users(us, u, b, sk)), b)

def select_users_five(us, u, b, sk, h5):
  match us:
    case Nil{}:
      h5
    case +uc <> +rest:
      +step = M.apply_one_user(uc, u, b, sk)
      +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
      %Equal.sym(M.Usage, M.sel_usage(M.join_phases(step, tail_res)), M.sel_usage(tail_res), join_phases_usage(step, tail_res)) : FiveOk(_, b)
      select_users_five(rest, M.sel_usage(step), b, M.sel_skipped(step), apply_one_user_five(uc, u, b, sk, h5))

law selector_five_budgets_pf:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  for h5: FiveOk(base_u, b)
  FiveOk(M.sel_usage(M.select_momentum(contracts, users, base_u, b)), b)

def selector_five_budgets_pf(contracts, users, base_u, b, h5):
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  %Equal.sym(M.Usage, M.sel_usage(M.join_phases(p1, p2)), M.sel_usage(p2), join_phases_usage(p1, p2)) : FiveOk(_, b)
  select_users_five(users, M.sel_usage(p1), b, M.sel_skipped(p1),
    select_contracts_five(contracts, base_u, b, Nil{}, h5))

# --- 1.6: Exact Usage Accounting ---

law usage_add_zero_r:
  for +u: M.Usage
  {M.usage_add(u, M.zero_usage()) == u : M.Usage}

def usage_add_zero_r(u):
  match u:
    case M.Use{+w, +p, +pl, +cb, +ab}:
      %Arith.add_zero_r(w) : {M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), Nat.add(ab, 0n)} == M.Use{_, p, pl, cb, ab} : M.Usage}
      %Arith.add_zero_r(p) : {M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), Nat.add(ab, 0n)} == M.Use{Nat.add(w, 0n), _, pl, cb, ab} : M.Usage}
      %Arith.add_zero_r(pl) : {M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), Nat.add(ab, 0n)} == M.Use{Nat.add(w, 0n), Nat.add(p, 0n), _, cb, ab} : M.Usage}
      %Arith.add_zero_r(cb) : {M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), Nat.add(ab, 0n)} == M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), _, ab} : M.Usage}
      %Arith.add_zero_r(ab) : {M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), Nat.add(ab, 0n)} == M.Use{Nat.add(w, 0n), Nat.add(p, 0n), Nat.add(pl, 0n), Nat.add(cb, 0n), _} : M.Usage}
      {==}

law usage_add_assoc:
  for +a: M.Usage
  for +b: M.Usage
  for +c: M.Usage
  {M.usage_add(M.usage_add(a, b), c) == M.usage_add(a, M.usage_add(b, c)) : M.Usage}

def usage_add_assoc(a, b, c):
  match a b c:
    case M.Use{+w1, +p1, +pl1, +cb1, +ab1} M.Use{+w2, +p2, +pl2, +cb2, +ab2} M.Use{+w3, +p3, +pl3, +cb3, +ab3}:
      %Arith.add_assoc(w1, w2, w3) : {M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), Nat.add(Nat.add(ab1, ab2), ab3)} == M.Use{_, Nat.add(p1, Nat.add(p2, p3)), Nat.add(pl1, Nat.add(pl2, pl3)), Nat.add(cb1, Nat.add(cb2, cb3)), Nat.add(ab1, Nat.add(ab2, ab3))} : M.Usage}
      %Arith.add_assoc(p1, p2, p3) : {M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), Nat.add(Nat.add(ab1, ab2), ab3)} == M.Use{Nat.add(Nat.add(w1, w2), w3), _, Nat.add(pl1, Nat.add(pl2, pl3)), Nat.add(cb1, Nat.add(cb2, cb3)), Nat.add(ab1, Nat.add(ab2, ab3))} : M.Usage}
      %Arith.add_assoc(pl1, pl2, pl3) : {M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), Nat.add(Nat.add(ab1, ab2), ab3)} == M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), _, Nat.add(cb1, Nat.add(cb2, cb3)), Nat.add(ab1, Nat.add(ab2, ab3))} : M.Usage}
      %Arith.add_assoc(cb1, cb2, cb3) : {M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), Nat.add(Nat.add(ab1, ab2), ab3)} == M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), _, Nat.add(ab1, Nat.add(ab2, ab3))} : M.Usage}
      %Arith.add_assoc(ab1, ab2, ab3) : {M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), Nat.add(Nat.add(ab1, ab2), ab3)} == M.Use{Nat.add(Nat.add(w1, w2), w3), Nat.add(Nat.add(p1, p2), p3), Nat.add(Nat.add(pl1, pl2), pl3), Nat.add(Nat.add(cb1, cb2), cb3), _} : M.Usage}
      {==}

law usage_add_zero_l:
  for u: M.Usage
  {M.usage_add(M.zero_usage(), u) == u : M.Usage}

def usage_add_zero_l(u):
  match u:
    case M.Use{_, _, _, _, _}:
      {==}

law entries_usage_append_clean:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  {M.entries_usage(M.entry_append(xs, ys)) == M.usage_add(M.entries_usage(xs), M.entries_usage(ys)) : M.Usage}

def entries_usage_append_clean(xs, ys):
  match xs:
    case Nil{}:
      Equal.sym(M.Usage, M.usage_add(M.zero_usage(), M.entries_usage(ys)), M.entries_usage(ys), usage_add_zero_l(M.entries_usage(ys)))
    case +e <> +rest:
      Equal.trans(M.Usage,
        M.usage_add(M.entry_usage(e), M.entries_usage(M.entry_append(rest, ys))),
        M.usage_add(M.entry_usage(e), M.usage_add(M.entries_usage(rest), M.entries_usage(ys))),
        M.usage_add(M.usage_add(M.entry_usage(e), M.entries_usage(rest)), M.entries_usage(ys)),
        cong(M.Usage, M.Usage, M.entries_usage(M.entry_append(rest, ys)), M.usage_add(M.entries_usage(rest), M.entries_usage(ys)), u => M.usage_add(M.entry_usage(e), u), entries_usage_append_clean(rest, ys)),
        Equal.sym(M.Usage, M.usage_add(M.usage_add(M.entry_usage(e), M.entries_usage(rest)), M.entries_usage(ys)), M.usage_add(M.entry_usage(e), M.usage_add(M.entries_usage(rest), M.entries_usage(ys))), usage_add_assoc(M.entry_usage(e), M.entries_usage(rest), M.entries_usage(ys))))

law descs_entries_usage_eq:
  for +ds: List<&2, M.DescSpec>
  for +bid: Nat
  {M.entries_usage(M.descs_to_entries(ds, bid)) == M.descs_usage(ds) : M.Usage}

def descs_entries_usage_eq(ds, bid):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, w, p} <> +rest:
      cong(M.Usage, M.Usage, M.entries_usage(M.descs_to_entries(rest, bid)), M.descs_usage(rest), u => M.usage_add(M.Use{w, p, 0n, 1n, 1n}, u), descs_entries_usage_eq(rest, bid))

law batch_entries_usage_eq:
  for +cb: M.ContractBatch
  {M.entries_usage(M.batch_to_entries(cb)) == M.batch_usage(cb) : M.Usage}

def batch_entries_usage_eq(cb):
  match cb:
    case M.CBatch{+bid, pa, ph, +pw, +pp, +ds, _}:
      +pu = {M.Use{pw, pp, 0n, 1n, 1n} : M.Usage}
      e1 = entries_usage_append_clean(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}])
      e2 = cong(M.Usage, M.Usage, M.entries_usage(M.descs_to_entries(ds, bid)), M.descs_usage(ds), x => M.usage_add(x, M.usage_add(pu, M.zero_usage())), descs_entries_usage_eq(ds, bid))
      e3 = cong(M.Usage, M.Usage, M.usage_add(pu, M.zero_usage()), pu, x => M.usage_add(M.descs_usage(ds), x), usage_add_zero_r(pu))
      Equal.trans(M.Usage,
        M.entries_usage(M.entry_append(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}])),
        M.usage_add(M.descs_usage(ds), M.usage_add(pu, M.zero_usage())),
        M.usage_add(M.descs_usage(ds), pu),
        Equal.trans(M.Usage,
          M.entries_usage(M.entry_append(M.descs_to_entries(ds, bid), [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}])),
          M.usage_add(M.entries_usage(M.descs_to_entries(ds, bid)), M.usage_add(pu, M.zero_usage())),
          M.usage_add(M.descs_usage(ds), M.usage_add(pu, M.zero_usage())),
          e1, e2),
        e3)

law apply_cb_step_usage_exact:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.sel_usage(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)))) : M.Usage}

def apply_cb_step_usage_exact(already, fits, cb, u, b, sk):
  match already fits:
    case True{} _:
      Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))
    case False{} True{}:
      cong(M.Usage, M.Usage, M.batch_usage(cb), M.entries_usage(M.batch_to_entries(cb)), x => M.usage_add(u, x),
        Equal.sym(M.Usage, M.entries_usage(M.batch_to_entries(cb)), M.batch_usage(cb), batch_entries_usage_eq(cb)))
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))

law apply_one_cb_usage_exact:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.sel_usage(M.apply_one_contract_batch(cb, u, b, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk)))) : M.Usage}

def apply_one_cb_usage_exact(cb, u, b, sk):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_cb_step_usage_exact(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk)

law join_usage_exact:
  for +u0: M.Usage
  for +p1: M.SelectRes
  for +p2: M.SelectRes
  for h1: {M.sel_usage(p1) == M.usage_add(u0, M.entries_usage(M.sel_entries(p1))) : M.Usage}
  for h2: {M.sel_usage(p2) == M.usage_add(M.sel_usage(p1), M.entries_usage(M.sel_entries(p2))) : M.Usage}
  {M.sel_usage(M.join_phases(p1, p2))
   == M.usage_add(u0, M.entries_usage(M.sel_entries(M.join_phases(p1, p2)))) : M.Usage}

def join_usage_exact(u0, p1, p2, h1, h2):
  +eu1 = M.entries_usage(M.sel_entries(p1))
  +eu2 = M.entries_usage(M.sel_entries(p2))
  e_l = Equal.trans(M.Usage, M.sel_usage(M.join_phases(p1, p2)), M.sel_usage(p2), M.usage_add(M.usage_add(u0, eu1), eu2),
    join_phases_usage(p1, p2),
    Equal.trans(M.Usage, M.sel_usage(p2), M.usage_add(M.sel_usage(p1), eu2), M.usage_add(M.usage_add(u0, eu1), eu2),
      h2, cong(M.Usage, M.Usage, M.sel_usage(p1), M.usage_add(u0, eu1), x => M.usage_add(x, eu2), h1)))
  e_r = Equal.trans(M.Usage,
    M.usage_add(u0, M.usage_add(eu1, eu2)),
    M.usage_add(u0, M.entries_usage(M.entry_append(M.sel_entries(p1), M.sel_entries(p2)))),
    M.usage_add(u0, M.entries_usage(M.sel_entries(M.join_phases(p1, p2)))),
    cong(M.Usage, M.Usage, M.usage_add(eu1, eu2), M.entries_usage(M.entry_append(M.sel_entries(p1), M.sel_entries(p2))), x => M.usage_add(u0, x),
      Equal.sym(M.Usage, M.entries_usage(M.entry_append(M.sel_entries(p1), M.sel_entries(p2))), M.usage_add(eu1, eu2), entries_usage_append_clean(M.sel_entries(p1), M.sel_entries(p2)))),
    cong(List<&2, M.SelectedEntry>, M.Usage, M.entry_append(M.sel_entries(p1), M.sel_entries(p2)), M.sel_entries(M.join_phases(p1, p2)), es => M.usage_add(u0, M.entries_usage(es)),
      Equal.sym(List<&2, M.SelectedEntry>, M.sel_entries(M.join_phases(p1, p2)), M.entry_append(M.sel_entries(p1), M.sel_entries(p2)), join_phases_entries(p1, p2))))
  Equal.trans(M.Usage,
    M.sel_usage(M.join_phases(p1, p2)),
    M.usage_add(u0, M.usage_add(eu1, eu2)),
    M.usage_add(u0, M.entries_usage(M.sel_entries(M.join_phases(p1, p2)))),
    Equal.trans(M.Usage, M.sel_usage(M.join_phases(p1, p2)), M.usage_add(M.usage_add(u0, eu1), eu2), M.usage_add(u0, M.usage_add(eu1, eu2)), e_l, usage_add_assoc(u0, eu1, eu2)),
    e_r)

law select_contracts_usage_exact:
  for +cbs: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.sel_usage(M.select_contracts(cbs, u, b, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.select_contracts(cbs, u, b, sk)))) : M.Usage}

def select_contracts_usage_exact(cbs, u, b, sk):
  match cbs:
    case Nil{}:
      Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))
    case +cb <> +rest:
      +step = M.apply_one_contract_batch(cb, u, b, sk)
      +tail_res = M.select_contracts(rest, M.sel_usage(step), b, M.sel_skipped(step))
      join_usage_exact(u, step, tail_res, apply_one_cb_usage_exact(cb, u, b, sk), select_contracts_usage_exact(rest, M.sel_usage(step), b, M.sel_skipped(step)))

law apply_user_step_usage_exact:
  for already: Bool
  for fits: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  {M.sel_usage(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk)))) : M.Usage}

def apply_user_step_usage_exact(already, fits, addr, height, wire, proto, plasma, u, sk):
  match already fits:
    case True{} _:
      Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))
    case False{} True{}:
      +du = {M.Use{wire, proto, plasma, 0n, 1n} : M.Usage}
      cong(M.Usage, M.Usage, du, M.usage_add(du, M.zero_usage()), x => M.usage_add(u, x), Equal.sym(M.Usage, M.usage_add(du, M.zero_usage()), du, usage_add_zero_r(du)))
    case False{} False{}:
      Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))

law apply_one_user_usage_exact:
  for +uc: M.UserCand
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.sel_usage(M.apply_one_user(uc, u, b, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.apply_one_user(uc, u, b, sk)))) : M.Usage}

def apply_one_user_usage_exact(uc, u, b, sk):
  match uc:
    case M.UCand{+addr, height, _, _, +wire, +proto, +plasma, valid}:
      apply_user_step_usage_exact(M.check_skipped_addr(sk, addr), Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)), addr, height, wire, proto, plasma, u, sk)

law select_users_usage_exact:
  for +us: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.sel_usage(M.select_users(us, u, b, sk))
   == M.usage_add(u, M.entries_usage(M.sel_entries(M.select_users(us, u, b, sk)))) : M.Usage}

def select_users_usage_exact(us, u, b, sk):
  match us:
    case Nil{}:
      Equal.sym(M.Usage, M.usage_add(u, M.zero_usage()), u, usage_add_zero_r(u))
    case +uc <> +rest:
      +step = M.apply_one_user(uc, u, b, sk)
      +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
      join_usage_exact(u, step, tail_res, apply_one_user_usage_exact(uc, u, b, sk), select_users_usage_exact(rest, M.sel_usage(step), b, M.sel_skipped(step)))

law selector_usage_exact_pf:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  {M.sel_usage(M.select_momentum(contracts, users, base_u, b))
   == M.usage_add(base_u, M.entries_usage(M.sel_entries(M.select_momentum(contracts, users, base_u, b)))) : M.Usage}

def selector_usage_exact_pf(contracts, users, base_u, b):
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  join_usage_exact(base_u, p1, p2, select_contracts_usage_exact(contracts, base_u, b, Nil{}), select_users_usage_exact(users, M.sel_usage(p1), b, M.sel_skipped(p1)))

# --- 1.7: Priority Strict Partial Order ---

law prio_asym_go:
  for cab: Cmp
  for +pa: Nat
  for +ha: Nat
  for +pb: Nat
  for +hb: Nat
  for hcab: {Nat.cmp(pa, pb) == cab : Cmp}
  for hab: {M.priority_by_cmp(cab, Nat.is_lt(hb, ha)) == True{} : Bool}
  {M.priority_by_cmp(Nat.cmp(pb, pa), Nat.is_lt(ha, hb)) == False{} : Bool}

def prio_asym_go(cab, pa, ha, pb, hb, hcab, hab):
  match cab:
    case LT{}:
      Arith.absurd({M.priority_by_cmp(Nat.cmp(pb, pa), Nat.is_lt(ha, hb)) == False{} : Bool}, Arith.bool_false_ne_true(hab))
    case GT{}:
      cong(Cmp, Bool, Nat.cmp(pb, pa), LT{}, c => M.priority_by_cmp(c, Nat.is_lt(ha, hb)), cmp_gt_to_lt_rev(pa, pb, hcab))
    case EQ{}:
      e_ab = Arith.nat_eq_to_equal(pa, pb, cong(Cmp, Bool, Nat.cmp(pa, pb), EQ{}, Cmp.is_eq, hcab))
      %e_ab : {M.priority_by_cmp(Nat.cmp(_, pa), Nat.is_lt(ha, hb)) == False{} : Bool}
      %Equal.sym(Cmp, Nat.cmp(pa, pa), EQ{}, Arith.cmp_refl(pa)) : {M.priority_by_cmp(_, Nat.is_lt(ha, hb)) == False{} : Bool}
      nat_lt_asym(hb, ha, hab)

law prio_trans_go:
  for cab: Cmp
  for cbc: Cmp
  for +pa: Nat
  for +ha: Nat
  for +pb: Nat
  for +hb: Nat
  for +pc: Nat
  for +hc: Nat
  for hcab: {Nat.cmp(pa, pb) == cab : Cmp}
  for hcbc: {Nat.cmp(pb, pc) == cbc : Cmp}
  for hab: {M.priority_by_cmp(cab, Nat.is_lt(hb, ha)) == True{} : Bool}
  for hbc: {M.priority_by_cmp(cbc, Nat.is_lt(hc, hb)) == True{} : Bool}
  {M.priority_by_cmp(Nat.cmp(pa, pc), Nat.is_lt(hc, ha)) == True{} : Bool}

def prio_trans_go(cab, cbc, pa, ha, pb, hb, pc, hc, hcab, hcbc, hab, hbc):
  match cab cbc:
    case LT{} _:
      Arith.absurd({M.priority_by_cmp(Nat.cmp(pa, pc), Nat.is_lt(hc, ha)) == True{} : Bool}, Arith.bool_false_ne_true(hab))
    case _ LT{}:
      Arith.absurd({M.priority_by_cmp(Nat.cmp(pa, pc), Nat.is_lt(hc, ha)) == True{} : Bool}, Arith.bool_false_ne_true(hbc))
    case GT{} GT{}:
      cong(Cmp, Bool, Nat.cmp(pa, pc), GT{}, c => M.priority_by_cmp(c, Nat.is_lt(hc, ha)), cmp_gt_trans(pa, pb, pc, hcab, hcbc))
    case GT{} EQ{}:
      e_bc = Arith.nat_eq_to_equal(pb, pc, cong(Cmp, Bool, Nat.cmp(pb, pc), EQ{}, Cmp.is_eq, hcbc))
      %e_bc : {M.priority_by_cmp(Nat.cmp(pa, _), Nat.is_lt(hc, ha)) == True{} : Bool}
      cong(Cmp, Bool, Nat.cmp(pa, pb), GT{}, c => M.priority_by_cmp(c, Nat.is_lt(hc, ha)), hcab)
    case EQ{} GT{}:
      e_ab = Arith.nat_eq_to_equal(pa, pb, cong(Cmp, Bool, Nat.cmp(pa, pb), EQ{}, Cmp.is_eq, hcab))
      %Equal.sym(Nat, pa, pb, e_ab) : {M.priority_by_cmp(Nat.cmp(_, pc), Nat.is_lt(hc, ha)) == True{} : Bool}
      cong(Cmp, Bool, Nat.cmp(pb, pc), GT{}, c => M.priority_by_cmp(c, Nat.is_lt(hc, ha)), hcbc)
    case EQ{} EQ{}:
      e_ab = Arith.nat_eq_to_equal(pa, pb, cong(Cmp, Bool, Nat.cmp(pa, pb), EQ{}, Cmp.is_eq, hcab))
      e_bc = Arith.nat_eq_to_equal(pb, pc, cong(Cmp, Bool, Nat.cmp(pb, pc), EQ{}, Cmp.is_eq, hcbc))
      e_ac = Equal.trans(Nat, pa, pb, pc, e_ab, e_bc)
      %e_ac : {M.priority_by_cmp(Nat.cmp(pa, _), Nat.is_lt(hc, ha)) == True{} : Bool}
      %Equal.sym(Cmp, Nat.cmp(pa, pa), EQ{}, Arith.cmp_refl(pa)) : {M.priority_by_cmp(_, Nat.is_lt(hc, ha)) == True{} : Bool}
      nat_lt_trans(hc, hb, ha, hbc, hab)

law prio_irrefl_pf:
  for +a: M.UserCand
  {M.selector_higher_priority(a, a) == False{} : Bool}

def prio_irrefl_pf(a):
  match a:
    case M.UCand{_, _, +pa, +ha, _, _, _, _}:
      Equal.trans(Bool, M.priority_by_cmp(Nat.cmp(pa, pa), Nat.is_lt(ha, ha)), Nat.is_lt(ha, ha), False{},
        cong(Cmp, Bool, Nat.cmp(pa, pa), EQ{}, x => M.priority_by_cmp(x, Nat.is_lt(ha, ha)), Arith.cmp_refl(pa)),
        Arith.nat_lt_irrefl(ha))

law prio_asym_pf:
  for +a: M.UserCand
  for +b: M.UserCand
  for hab: {M.selector_higher_priority(a, b) == True{} : Bool}
  {M.selector_higher_priority(b, a) == False{} : Bool}

def prio_asym_pf(a, b, hab):
  match a b:
    case M.UCand{_, _, +pa, +ha, _, _, _, _} M.UCand{_, _, +pb, +hb, _, _, _, _}:
      prio_asym_go(Nat.cmp(pa, pb), pa, ha, pb, hb, {==}, hab)

law prio_trans_pf:
  for +a: M.UserCand
  for +b: M.UserCand
  for +c: M.UserCand
  for hab: {M.selector_higher_priority(a, b) == True{} : Bool}
  for hbc: {M.selector_higher_priority(b, c) == True{} : Bool}
  {M.selector_higher_priority(a, c) == True{} : Bool}

def prio_trans_pf(a, b, c, hab, hbc):
  match a b c:
    case M.UCand{_, _, +pa, +ha, _, _, _, _} M.UCand{_, _, +pb, +hb, _, _, _, _} M.UCand{_, _, +pc, +hc, _, _, _, _}:
      prio_trans_go(Nat.cmp(pa, pb), Nat.cmp(pb, pc), pa, ha, pb, hb, pc, hc, {==}, {==}, hab, hbc)

# --- 1.8: Valid Fitting User Accepted ---

law selector_valid_fitting_user_pf:
  for +u1: M.UserCand
  for +base_u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for hv: {M.uc_valid(u1) == True{} : Bool}
  for h_not_sk: {M.nat_list_mem(sk, M.uc_addr(u1)) == False{} : Bool}
  for h_fits: {M.usage_fits(M.usage_add(base_u, M.uc_usage(u1)), b) == True{} : Bool}
  {M.apply_one_user(u1, base_u, b, sk)
   == M.SRes{[M.uc_to_entry(u1)], M.usage_add(base_u, M.uc_usage(u1)), sk} : M.SelectRes}

def selector_valid_fitting_user_pf(u1, base_u, b, sk, hv, h_not_sk, h_fits):
  match u1:
    case M.UCand{+addr, +height, +price, +hash, +wire, +proto, +plasma, False{}}:
      Arith.absurd(
        {M.apply_one_user(M.UCand{addr, height, price, hash, wire, proto, plasma, False{}}, base_u, b, sk)
         == M.SRes{[M.SEntry{M.KindUser{}, addr, height, 0n, wire, proto, plasma}], M.usage_add(base_u, M.Use{wire, proto, plasma, 0n, 1n}), sk} : M.SelectRes},
        Arith.bool_false_ne_true(hv))
    case M.UCand{+addr, +height, +price, +hash, +wire, +proto, +plasma, True{}}:
      %Equal.sym(Bool, M.nat_list_mem(sk, addr), False{}, h_not_sk) :
        {M.apply_one_user_step(_, M.usage_fits(M.usage_add(base_u, M.Use{wire, proto, plasma, 0n, 1n}), b), addr, height, wire, proto, plasma, base_u, sk)
         == M.SRes{[M.SEntry{M.KindUser{}, addr, height, 0n, wire, proto, plasma}], M.usage_add(base_u, M.Use{wire, proto, plasma, 0n, 1n}), sk} : M.SelectRes}
      %Equal.sym(Bool, M.usage_fits(M.usage_add(base_u, M.Use{wire, proto, plasma, 0n, 1n}), b), True{}, h_fits) :
        {M.apply_one_user_step(False{}, _, addr, height, wire, proto, plasma, base_u, sk)
         == M.SRes{[M.SEntry{M.KindUser{}, addr, height, 0n, wire, proto, plasma}], M.usage_add(base_u, M.Use{wire, proto, plasma, 0n, 1n}), sk} : M.SelectRes}
      {==}

# Law 1: Unified ContentSelector Momentum Selection Specification
def Laws.selector_momentum_spec(contracts, users, cb, u1, u2, u3, base_u, b, sk, target):
  (selector_contracts_precede_users_pf(contracts, users, base_u, b),
   (selector_contract_batch_atomic_len_pf(cb, base_u, b, sk),
    (selector_contract_batch_atomic_id_pf(cb, base_u, b, sk),
     (hm => select_users_skipped_no_emit(users, base_u, b, sk, target, hm),
      (hnil => select_users_nil_skips_tail_pf(u1, users, base_u, b, sk, hnil),
       (hv1 => hv2 => h_neq => h_not_sk => h_fits2 =>
          selector_skipped_continues_pf(u1, u2, base_u, b, sk, hv1, hv2, h_neq, h_not_sk, h_fits2),
        (hw => hp => hpl => hcb => hab =>
           selector_five_budgets_pf(contracts, users, base_u, b, (hw, (hp, (hpl, (hcb, hab))))),
         (selector_usage_exact_pf(contracts, users, base_u, b),
          (prio_irrefl_pf(u1),
           (hab => prio_asym_pf(u1, u2, hab),
            (hab => hbc => prio_trans_pf(u1, u2, u3, hab, hbc),
             hv => h_not_sk => h_fits =>
               selector_valid_fitting_user_pf(u1, base_u, b, sk, hv, h_not_sk, h_fits))))))))))))

# =============================================================================
# Section 2: Law 2 (`selector_tiebreak_prefers_larger_hash_vs_pool_smaller_hash`)
# =============================================================================

def Laws.selector_tiebreak_prefers_larger_hash_vs_pool_smaller_hash(a1, h1, a2, h2, price, hash1, hash2, w1, p1, pl1, v1, w2, p2, pl2, v2, h_lt):
  dup_k(Bool, Nat.is_lt(hash1, hash2), True{},
    {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
    & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool}
    & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
    & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool},
    h_lt,
    hlt1 => hlt2 => dup_k(Bool, Nat.is_lt(hash1, hash2), True{},
      {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
      & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool}
      & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
      & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool},
      hlt2,
      hlt2a => hlt2b => dup_k(Bool, Nat.is_lt(hash1, hash2), True{},
        {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
        & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool}
        & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash1, hash2)) == True{} : Bool}
        & {M.priority_by_cmp(Nat.cmp(price, price), Nat.is_lt(hash2, hash1)) == False{} : Bool},
        hlt2b,
        hlt3a => hlt3b =>
          %Equal.sym(Cmp, Nat.cmp(price, price), EQ{}, Arith.cmp_refl(price)) :
            {M.priority_by_cmp(_, Nat.is_lt(hash1, hash2)) == True{} : Bool}
            & {M.priority_by_cmp(_, Nat.is_lt(hash2, hash1)) == False{} : Bool}
            & {M.priority_by_cmp(_, Nat.is_lt(hash1, hash2)) == True{} : Bool}
            & {M.priority_by_cmp(_, Nat.is_lt(hash2, hash1)) == False{} : Bool}
          (hlt1, (nat_lt_asym(hash1, hash2, hlt2a), (hlt3a, nat_lt_asym(hash1, hash2, hlt3b)))))))

# =============================================================================
# Section 3: Law 3 (`selector_output_passes_verifier`)
# =============================================================================

law verifier_within_budgets_to_five:
  for +u: M.Usage
  for +b: M.Budgets
  for hv: {M.verifier_within_budgets(u, b) == True{} : Bool}
  FiveOk(u, b)

def verifier_within_budgets_to_five(u, b, hv):
  and_k(M.usage_within_wire(u, b),
    Bool.and(M.usage_within_proto(u, b), Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)))),
    FiveOk(u, b), hv,
    hw => hr1 => and_k(M.usage_within_proto(u, b),
      Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b))),
      FiveOk(u, b), hr1,
      hp => hr2 => and_k(M.usage_within_plasma(u, b),
        Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)),
        FiveOk(u, b), hr2,
        hpl => hr3 => and_k(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b),
          FiveOk(u, b), hr3,
          hcb => hab => (hw, (hp, (hpl, (hcb, hab))))))))

law five_to_verifier_within_budgets:
  for +u: M.Usage
  for +b: M.Budgets
  for h5: FiveOk(u, b)
  {M.verifier_within_budgets(u, b) == True{} : Bool}

def five_to_verifier_within_budgets(u, b, h5):
  (hw, (hp, (hpl, (hcb, hab)))) = h5
  Arith.bool_and_intro(
    M.usage_within_wire(u, b),
    Bool.and(M.usage_within_proto(u, b), Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)))),
    hw,
    Arith.bool_and_intro(
      M.usage_within_proto(u, b),
      Bool.and(M.usage_within_plasma(u, b), Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b))),
      hp,
      Arith.bool_and_intro(
        M.usage_within_plasma(u, b),
        Bool.and(M.usage_within_contract_cnt(u, b), M.usage_within_account_cnt(u, b)),
        hpl,
        Arith.bool_and_intro(
          M.usage_within_contract_cnt(u, b),
          M.usage_within_account_cnt(u, b),
          hcb, hab))))

law entries_kind_fields_valid_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  for hx: {M.entries_kind_fields_valid(xs) == True{} : Bool}
  for hy: {M.entries_kind_fields_valid(ys) == True{} : Bool}
  {M.entries_kind_fields_valid(M.entry_append(xs, ys)) == True{} : Bool}

def entries_kind_fields_valid_append(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      hy
    case M.SEntry{k, _, _, +bid, _, _, +pl} <> +rest:
      match k:
        case M.KindContract{}:
          and_k(Nat.is_eq(pl, 0n), M.entries_kind_fields_valid(rest),
            {Bool.and(Nat.is_eq(pl, 0n), M.entries_kind_fields_valid(M.entry_append(rest, ys))) == True{} : Bool},
            hx,
            hpl => hrest =>
              Arith.bool_and_intro(Nat.is_eq(pl, 0n), M.entries_kind_fields_valid(M.entry_append(rest, ys)),
                hpl, entries_kind_fields_valid_append(rest, ys, hrest, hy)))
        case M.KindUser{}:
          and_k(Nat.is_eq(bid, 0n), M.entries_kind_fields_valid(rest),
            {Bool.and(Nat.is_eq(bid, 0n), M.entries_kind_fields_valid(M.entry_append(rest, ys))) == True{} : Bool},
            hx,
            hbid => hrest =>
              Arith.bool_and_intro(Nat.is_eq(bid, 0n), M.entries_kind_fields_valid(M.entry_append(rest, ys)),
                hbid, entries_kind_fields_valid_append(rest, ys, hrest, hy)))

law descs_to_entries_kind_valid:
  for +ds: List<&2, M.DescSpec>
  for +bid: Nat
  {M.entries_kind_fields_valid(M.descs_to_entries(ds, bid)) == True{} : Bool}

def descs_to_entries_kind_valid(ds, bid):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, _, _} <> +rest:
      descs_to_entries_kind_valid(rest, bid)

law batch_to_entries_kind_valid:
  for +cb: M.ContractBatch
  {M.entries_kind_fields_valid(M.batch_to_entries(cb)) == True{} : Bool}

def batch_to_entries_kind_valid(cb):
  match cb:
    case M.CBatch{+bid, pa, ph, pw, pp, +ds, _}:
      entries_kind_fields_valid_append(
        M.descs_to_entries(ds, bid),
        [M.SEntry{M.KindContract{}, pa, ph, bid, pw, pp, 0n}],
        descs_to_entries_kind_valid(ds, bid),
        {==})

law apply_one_cb_step_kind_valid:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))) == True{} : Bool}

def apply_one_cb_step_kind_valid(already, fits, cb, u, b, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      batch_to_entries_kind_valid(cb)
    case False{} False{}:
      match cb:
        case M.CBatch{_, _, _, _, _, _, _}:
          {==}

law apply_one_cb_kind_valid:
  for +cb: M.ContractBatch
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.apply_one_contract_batch(cb, u, b, sk))) == True{} : Bool}

def apply_one_cb_kind_valid(cb, u, b, sk):
  match cb:
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      apply_one_cb_step_kind_valid(M.check_skipped_addr(sk, pa), Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b)), cb_val, u, b, sk)

law select_contracts_kind_valid:
  for +cbs: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.select_contracts(cbs, u, b, sk))) == True{} : Bool}

def select_contracts_kind_valid(cbs, u, b, sk):
  match cbs:
    case Nil{}:
      {==}
    case +cb <> +rest:
      +step = M.apply_one_contract_batch(cb, u, b, sk)
      +tail_res = M.select_contracts(rest, M.sel_usage(step), b, M.sel_skipped(step))
      Equal.trans(Bool,
        M.entries_kind_fields_valid(M.sel_entries(M.join_phases(step, tail_res))),
        M.entries_kind_fields_valid(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res))),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), M.entries_kind_fields_valid, join_phases_entries(step, tail_res)),
        entries_kind_fields_valid_append(M.sel_entries(step), M.sel_entries(tail_res), apply_one_cb_kind_valid(cb, u, b, sk), select_contracts_kind_valid(rest, M.sel_usage(step), b, M.sel_skipped(step))))

law apply_one_user_step_kind_valid:
  for already: Bool
  for fits: Bool
  for +addr: Nat
  for height: Nat
  for +wire: Nat
  for +proto: Nat
  for +plasma: Nat
  for +u: M.Usage
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.apply_one_user_step(already, fits, addr, height, wire, proto, plasma, u, sk))) == True{} : Bool}

def apply_one_user_step_kind_valid(already, fits, addr, height, wire, proto, plasma, u, sk):
  match already fits:
    case True{} _:
      {==}
    case False{} True{}:
      {==}
    case False{} False{}:
      {==}

law apply_one_user_kind_valid:
  for +uc: M.UserCand
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.apply_one_user(uc, u, b, sk))) == True{} : Bool}

def apply_one_user_kind_valid(uc, u, b, sk):
  match uc:
    case M.UCand{+addr, height, _, _, +wire, +proto, +plasma, valid}:
      apply_one_user_step_kind_valid(M.check_skipped_addr(sk, addr), Bool.and(valid, M.usage_fits(M.usage_add(u, M.Use{wire, proto, plasma, 0n, 1n}), b)), addr, height, wire, proto, plasma, u, sk)

law select_users_kind_valid:
  for +us: List<&2, M.UserCand>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.entries_kind_fields_valid(M.sel_entries(M.select_users(us, u, b, sk))) == True{} : Bool}

def select_users_kind_valid(us, u, b, sk):
  match us:
    case Nil{}:
      {==}
    case +uc <> +rest:
      +step = M.apply_one_user(uc, u, b, sk)
      +tail_res = M.select_users(rest, M.sel_usage(step), b, M.sel_skipped(step))
      Equal.trans(Bool,
        M.entries_kind_fields_valid(M.sel_entries(M.join_phases(step, tail_res))),
        M.entries_kind_fields_valid(M.entry_append(M.sel_entries(step), M.sel_entries(tail_res))),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.entry_append(M.sel_entries(step), M.sel_entries(tail_res)), M.entries_kind_fields_valid, join_phases_entries(step, tail_res)),
        entries_kind_fields_valid_append(M.sel_entries(step), M.sel_entries(tail_res), apply_one_user_kind_valid(uc, u, b, sk), select_users_kind_valid(rest, M.sel_usage(step), b, M.sel_skipped(step))))

law select_momentum_kind_valid:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  {M.entries_kind_fields_valid(M.sel_entries(M.select_momentum(contracts, users, base_u, b))) == True{} : Bool}

def select_momentum_kind_valid(contracts, users, base_u, b):
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  Equal.trans(Bool,
    M.entries_kind_fields_valid(M.sel_entries(M.join_phases(p1, p2))),
    M.entries_kind_fields_valid(M.entry_append(M.sel_entries(p1), M.sel_entries(p2))),
    True{},
    cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(p1, p2)), M.entry_append(M.sel_entries(p1), M.sel_entries(p2)), M.entries_kind_fields_valid, join_phases_entries(p1, p2)),
    entries_kind_fields_valid_append(M.sel_entries(p1), M.sel_entries(p2), select_contracts_kind_valid(contracts, base_u, b, Nil{}), select_users_kind_valid(users, M.sel_usage(p1), b, M.sel_skipped(p1))))

# --- Whole Contract Batch Subsequence Invariant ---

law kind_eq_refl:
  for k: M.BlockKind
  {M.kind_eq(k, k) == True{} : Bool}

def kind_eq_refl(k):
  match k:
    case M.KindContract{}:
      {==}
    case M.KindUser{}:
      {==}

law entry_eq_refl:
  for +e: M.SelectedEntry
  {M.entry_eq(e, e) == True{} : Bool}

def entry_eq_refl(e):
  match e:
    case M.SEntry{+k, +a, +h, +bid, +w, +p, +pl}:
      Arith.bool_and_intro(M.kind_eq(k, k),
        Bool.and(Nat.is_eq(a, a), Bool.and(Nat.is_eq(h, h), Bool.and(Nat.is_eq(bid, bid), Bool.and(Nat.is_eq(w, w), Bool.and(Nat.is_eq(p, p), Nat.is_eq(pl, pl)))))),
        kind_eq_refl(k),
        Arith.bool_and_intro(Nat.is_eq(a, a),
          Bool.and(Nat.is_eq(h, h), Bool.and(Nat.is_eq(bid, bid), Bool.and(Nat.is_eq(w, w), Bool.and(Nat.is_eq(p, p), Nat.is_eq(pl, pl))))),
          Arith.nat_eq_refl(a),
          Arith.bool_and_intro(Nat.is_eq(h, h),
            Bool.and(Nat.is_eq(bid, bid), Bool.and(Nat.is_eq(w, w), Bool.and(Nat.is_eq(p, p), Nat.is_eq(pl, pl)))),
            Arith.nat_eq_refl(h),
            Arith.bool_and_intro(Nat.is_eq(bid, bid),
              Bool.and(Nat.is_eq(w, w), Bool.and(Nat.is_eq(p, p), Nat.is_eq(pl, pl))),
              Arith.nat_eq_refl(bid),
              Arith.bool_and_intro(Nat.is_eq(w, w),
                Bool.and(Nat.is_eq(p, p), Nat.is_eq(pl, pl)),
                Arith.nat_eq_refl(w),
                Arith.bool_and_intro(Nat.is_eq(p, p), Nat.is_eq(pl, pl),
                  Arith.nat_eq_refl(p), Arith.nat_eq_refl(pl)))))))

law strip_entries_prefix_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  {M.strip_entries_prefix(xs, M.entry_append(xs, ys)) == Some{ys} : Maybe<&2, List<&2, M.SelectedEntry>>}

def strip_entries_prefix_append(xs, ys):
  match xs:
    case Nil{}:
      {==}
    case +x <> +rest:
      Equal.trans(Maybe<&2, List<&2, M.SelectedEntry>>,
        M.pick_maybe_entries(M.entry_eq(x, x), M.strip_entries_prefix(rest, M.entry_append(rest, ys)), None{}),
        M.strip_entries_prefix(rest, M.entry_append(rest, ys)),
        Some{ys},
        cong(Bool, Maybe<&2, List<&2, M.SelectedEntry>>, M.entry_eq(x, x), True{},
          c => M.pick_maybe_entries(c, M.strip_entries_prefix(rest, M.entry_append(rest, ys)), None{}),
          entry_eq_refl(x)),
        strip_entries_prefix_append(rest, ys))

law cb_dp_cons_eq:
  for cbs: List<&2, M.ContractBatch>
  for +e: M.SelectedEntry
  for +srest: List<&2, M.SelectedEntry>
  {M.cb_dp(cbs, e <> srest) == M.bool_list_head(M.cb_dp(cbs, e <> srest)) <> M.cb_dp(cbs, srest) : List<&2, Bool>}

def cb_dp_cons_eq(cbs, e, srest):
  match cbs:
    case Nil{}:
      {==}
    case +cb <> +rest:
      ih = cb_dp_cons_eq(rest, e, srest)
      +h = M.bool_list_head(M.cb_dp(rest, e <> srest))
      +t = M.cb_dp(rest, srest)
      +e1 = cong(List<&2, Bool>, List<&2, Bool>,
        M.cb_dp(rest, e <> srest), h <> t,
        nr => M.cb_dp_row(M.batch_to_entries(cb), e <> srest, nr),
        ih)
      e2 = cong(List<&2, Bool>, Bool,
        M.cb_dp(cb <> rest, e <> srest),
        Bool.or(M.cb_match_shift(M.batch_to_entries(cb), e <> srest, h <> t), h) <> M.cb_dp_row(M.batch_to_entries(cb), srest, t),
        M.bool_list_head,
        e1)
      Equal.trans(List<&2, Bool>,
        M.cb_dp(cb <> rest, e <> srest),
        Bool.or(M.cb_match_shift(M.batch_to_entries(cb), e <> srest, h <> t), h) <> M.cb_dp_row(M.batch_to_entries(cb), srest, t),
        M.bool_list_head(M.cb_dp(cb <> rest, e <> srest)) <> M.cb_dp(cb <> rest, srest),
        e1,
        cong(Bool, List<&2, Bool>,
          Bool.or(M.cb_match_shift(M.batch_to_entries(cb), e <> srest, h <> t), h),
          M.bool_list_head(M.cb_dp(cb <> rest, e <> srest)),
          b => b <> M.cb_dp(cb <> rest, srest),
          Equal.sym(Bool, M.bool_list_head(M.cb_dp(cb <> rest, e <> srest)),
            Bool.or(M.cb_match_shift(M.batch_to_entries(cb), e <> srest, h <> t), h), e2)))

law cb_dp_nonempty_nil:
  for cbs: List<&2, M.ContractBatch>
  {M.cb_dp(cbs, Nil{}) == M.bool_list_head(M.cb_dp(cbs, Nil{})) <> M.bool_list_tail(M.cb_dp(cbs, Nil{})) : List<&2, Bool>}

def cb_dp_nonempty_nil(cbs):
  match cbs:
    case Nil{}:
      {==}
    case +cb <> +rest:
      ih = cb_dp_nonempty_nil(rest)
      +h = M.bool_list_head(M.cb_dp(rest, Nil{}))
      +t = M.bool_list_tail(M.cb_dp(rest, Nil{}))
      +e1 = cong(List<&2, Bool>, List<&2, Bool>,
        M.cb_dp(rest, Nil{}), h <> t,
        nr => M.cb_dp_row(M.batch_to_entries(cb), Nil{}, nr),
        ih)
      e_head = cong(List<&2, Bool>, Bool,
        M.cb_dp(cb <> rest, Nil{}),
        [Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h)],
        M.bool_list_head, e1)
      e_tail = cong(List<&2, Bool>, List<&2, Bool>,
        M.cb_dp(cb <> rest, Nil{}),
        [Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h)],
        M.bool_list_tail, e1)
      Equal.trans(List<&2, Bool>,
        M.cb_dp(cb <> rest, Nil{}),
        [Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h)],
        M.bool_list_head(M.cb_dp(cb <> rest, Nil{})) <> M.bool_list_tail(M.cb_dp(cb <> rest, Nil{})),
        e1,
        Equal.trans(List<&2, Bool>,
          [Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h)],
          M.bool_list_head(M.cb_dp(cb <> rest, Nil{})) <> Nil{},
          M.bool_list_head(M.cb_dp(cb <> rest, Nil{})) <> M.bool_list_tail(M.cb_dp(cb <> rest, Nil{})),
          cong(Bool, List<&2, Bool>,
            Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h),
            M.bool_list_head(M.cb_dp(cb <> rest, Nil{})),
            b => [b],
            Equal.sym(Bool, M.bool_list_head(M.cb_dp(cb <> rest, Nil{})),
              Bool.or(M.cb_match_shift(M.batch_to_entries(cb), Nil{}, h <> t), h), e_head)),
          cong(List<&2, Bool>, List<&2, Bool>,
            Nil{}, M.bool_list_tail(M.cb_dp(cb <> rest, Nil{})),
            tl => M.bool_list_head(M.cb_dp(cb <> rest, Nil{})) <> tl,
            Equal.sym(List<&2, Bool>, M.bool_list_tail(M.cb_dp(cb <> rest, Nil{})), Nil{}, e_tail))))

law cb_dp_nonempty:
  for +cbs: List<&2, M.ContractBatch>
  for es: List<&2, M.SelectedEntry>
  {M.cb_dp(cbs, es) == M.bool_list_head(M.cb_dp(cbs, es)) <> M.bool_list_tail(M.cb_dp(cbs, es)) : List<&2, Bool>}

def cb_dp_nonempty(cbs, es):
  match es:
    case Nil{}:
      cb_dp_nonempty_nil(cbs)
    case +e <> +srest:
      +ec = cb_dp_cons_eq(cbs, e, srest)
      e_tail = cong(List<&2, Bool>, List<&2, Bool>,
        M.cb_dp(cbs, e <> srest),
        M.bool_list_head(M.cb_dp(cbs, e <> srest)) <> M.cb_dp(cbs, srest),
        M.bool_list_tail, ec)
      Equal.trans(List<&2, Bool>,
        M.cb_dp(cbs, e <> srest),
        M.bool_list_head(M.cb_dp(cbs, e <> srest)) <> M.cb_dp(cbs, srest),
        M.bool_list_head(M.cb_dp(cbs, e <> srest)) <> M.bool_list_tail(M.cb_dp(cbs, e <> srest)),
        ec,
        cong(List<&2, Bool>, List<&2, Bool>,
          M.cb_dp(cbs, srest), M.bool_list_tail(M.cb_dp(cbs, e <> srest)),
          tl => M.bool_list_head(M.cb_dp(cbs, e <> srest)) <> tl,
          Equal.sym(List<&2, Bool>, M.bool_list_tail(M.cb_dp(cbs, e <> srest)), M.cb_dp(cbs, srest), e_tail)))

law cb_dp_row_head_skip:
  for +cb_es: List<&2, M.SelectedEntry>
  for es: List<&2, M.SelectedEntry>
  for +b: Bool
  for +brest: List<&2, Bool>
  for hb: {b == True{} : Bool}
  {M.bool_list_head(M.cb_dp_row(cb_es, es, b <> brest)) == True{} : Bool}

def cb_dp_row_head_skip(cb_es, es, b, brest, hb):
  match es:
    case Nil{}:
      bool_or_true_r(M.cb_match_shift(cb_es, Nil{}, b <> brest), b, hb)
    case +e <> +srest:
      bool_or_true_r(M.cb_match_shift(cb_es, e <> srest, b <> brest), b, hb)

law cb_dp_skip_ok:
  for +cb: M.ContractBatch
  for +rest: List<&2, M.ContractBatch>
  for +es: List<&2, M.SelectedEntry>
  for h_skip: {M.contract_batches_whole(rest, es) == True{} : Bool}
  {M.contract_batches_whole(cb <> rest, es) == True{} : Bool}

def cb_dp_skip_ok(cb, rest, es, h_skip):
  +h = M.bool_list_head(M.cb_dp(rest, es))
  +t = M.bool_list_tail(M.cb_dp(rest, es))
  Equal.trans(Bool,
    M.bool_list_head(M.cb_dp_row(M.batch_to_entries(cb), es, M.cb_dp(rest, es))),
    M.bool_list_head(M.cb_dp_row(M.batch_to_entries(cb), es, h <> t)),
    True{},
    cong(List<&2, Bool>, Bool,
      M.cb_dp(rest, es), h <> t,
      nr => M.bool_list_head(M.cb_dp_row(M.batch_to_entries(cb), es, nr)),
      cb_dp_nonempty(rest, es)),
    cb_dp_row_head_skip(M.batch_to_entries(cb), es, h, t, h_skip))

law cb_match_shift_append:
  for p: List<&2, M.SelectedEntry>
  for +rest: List<&2, M.ContractBatch>
  for +ys: List<&2, M.SelectedEntry>
  for ih: {M.contract_batches_whole(rest, ys) == True{} : Bool}
  {M.cb_match_shift(p, M.entry_append(p, ys), M.cb_dp(rest, M.entry_append(p, ys))) == True{} : Bool}

def cb_match_shift_append(p, rest, ys, ih):
  match p:
    case Nil{}:
      ih
    case +x <> +pt:
      +suf = M.entry_append(pt, ys)
      +h = M.bool_list_head(M.cb_dp(rest, x <> suf))
      +t = M.cb_dp(rest, suf)
      Equal.trans(Bool,
        M.cb_match_shift(x <> pt, x <> suf, M.cb_dp(rest, x <> suf)),
        Bool.and(M.entry_eq(x, x), M.cb_match_shift(pt, suf, t)),
        True{},
        cong(List<&2, Bool>, Bool,
          M.cb_dp(rest, x <> suf), h <> t,
          nr => M.cb_match_shift(x <> pt, x <> suf, nr),
          cb_dp_cons_eq(rest, x, suf)),
        Arith.bool_and_intro(M.entry_eq(x, x), M.cb_match_shift(pt, suf, t),
          entry_eq_refl(x), cb_match_shift_append(pt, rest, ys, ih)))

law cb_dp_row_head_consume:
  for +cb_es: List<&2, M.SelectedEntry>
  for es: List<&2, M.SelectedEntry>
  for +b: Bool
  for +brest: List<&2, Bool>
  for hm: {M.cb_match_shift(cb_es, es, b <> brest) == True{} : Bool}
  {M.bool_list_head(M.cb_dp_row(cb_es, es, b <> brest)) == True{} : Bool}

def cb_dp_row_head_consume(cb_es, es, b, brest, hm):
  match es:
    case Nil{}:
      bool_or_true_l(M.cb_match_shift(cb_es, Nil{}, b <> brest), b, hm)
    case +e <> +srest:
      bool_or_true_l(M.cb_match_shift(cb_es, e <> srest, b <> brest), b, hm)

law cb_dp_consume_ok:
  for +cb: M.ContractBatch
  for +rest: List<&2, M.ContractBatch>
  for +ys: List<&2, M.SelectedEntry>
  for ih: {M.contract_batches_whole(rest, ys) == True{} : Bool}
  {M.contract_batches_whole(cb <> rest, M.entry_append(M.batch_to_entries(cb), ys)) == True{} : Bool}

def cb_dp_consume_ok(cb, rest, ys, ih):
  +p = M.batch_to_entries(cb)
  +es = M.entry_append(p, ys)
  +h = M.bool_list_head(M.cb_dp(rest, es))
  +t = M.bool_list_tail(M.cb_dp(rest, es))
  +ene = cb_dp_nonempty(rest, es)
  hm = Equal.trans(Bool,
    M.cb_match_shift(p, es, h <> t),
    M.cb_match_shift(p, es, M.cb_dp(rest, es)),
    True{},
    cong(List<&2, Bool>, Bool, h <> t, M.cb_dp(rest, es), nr => M.cb_match_shift(p, es, nr),
      Equal.sym(List<&2, Bool>, M.cb_dp(rest, es), h <> t, ene)),
    cb_match_shift_append(p, rest, ys, ih))
  Equal.trans(Bool,
    M.bool_list_head(M.cb_dp_row(p, es, M.cb_dp(rest, es))),
    M.bool_list_head(M.cb_dp_row(p, es, h <> t)),
    True{},
    cong(List<&2, Bool>, Bool, M.cb_dp(rest, es), h <> t, nr => M.bool_list_head(M.cb_dp_row(p, es, nr)), ene),
    cb_dp_row_head_consume(p, es, h, t, hm))

law select_contracts_whole_step:
  for already: Bool
  for fits: Bool
  for +cb: M.ContractBatch
  for +rest: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  for ih: {M.contract_batches_whole(
             rest,
             M.sel_entries(M.select_contracts(
               rest,
               M.sel_usage(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)),
               b,
               M.sel_skipped(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk))))) == True{} : Bool}
  {M.contract_batches_whole(
     cb <> rest,
     M.sel_entries(M.join_phases(
       M.apply_one_contract_batch_step(already, fits, cb, u, b, sk),
       M.select_contracts(
         rest,
         M.sel_usage(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)),
         b,
         M.sel_skipped(M.apply_one_contract_batch_step(already, fits, cb, u, b, sk)))))) == True{} : Bool}

def select_contracts_whole_step(already, fits, cb, rest, u, b, sk, ih):
  match already fits:
    case True{} _:
      +step = {M.SRes{Nil{}, u, sk} : M.SelectRes}
      +tail_res = M.select_contracts(rest, u, b, sk)
      Equal.trans(Bool,
        M.contract_batches_whole(cb <> rest, M.sel_entries(M.join_phases(step, tail_res))),
        M.contract_batches_whole(cb <> rest, M.sel_entries(tail_res)),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.sel_entries(tail_res), es => M.contract_batches_whole(cb <> rest, es), join_phases_entries(step, tail_res)),
        cb_dp_skip_ok(cb, rest, M.sel_entries(tail_res), ih))
    case False{} True{}:
      +step = {M.SRes{M.batch_to_entries(cb), M.usage_add(u, M.batch_usage(cb)), sk} : M.SelectRes}
      +tail_res = M.select_contracts(rest, M.usage_add(u, M.batch_usage(cb)), b, sk)
      +es = M.entry_append(M.batch_to_entries(cb), M.sel_entries(tail_res))
      Equal.trans(Bool,
        M.contract_batches_whole(cb <> rest, M.sel_entries(M.join_phases(step, tail_res))),
        M.contract_batches_whole(cb <> rest, es),
        True{},
        cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), es, xs => M.contract_batches_whole(cb <> rest, xs), join_phases_entries(step, tail_res)),
        cb_dp_consume_ok(cb, rest, M.sel_entries(tail_res), ih))
    case False{} False{}:
      match cb:
        case M.CBatch{bid, +pa, ph, pw, pp, ds, valid}:
          +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
          +step = {M.SRes{Nil{}, u, pa <> sk} : M.SelectRes}
          +tail_res = M.select_contracts(rest, u, b, pa <> sk)
          Equal.trans(Bool,
            M.contract_batches_whole(cb_val <> rest, M.sel_entries(M.join_phases(step, tail_res))),
            M.contract_batches_whole(cb_val <> rest, M.sel_entries(tail_res)),
            True{},
            cong(List<&2, M.SelectedEntry>, Bool, M.sel_entries(M.join_phases(step, tail_res)), M.sel_entries(tail_res), es => M.contract_batches_whole(cb_val <> rest, es), join_phases_entries(step, tail_res)),
            cb_dp_skip_ok(cb_val, rest, M.sel_entries(tail_res), ih))

law select_contracts_whole:
  for +cbs: List<&2, M.ContractBatch>
  for +u: M.Usage
  for +b: M.Budgets
  for +sk: List<&2, Nat>
  {M.contract_batches_whole(cbs, M.sel_entries(M.select_contracts(cbs, u, b, sk))) == True{} : Bool}

def select_contracts_whole(cbs, u, b, sk):
  match cbs:
    case Nil{}:
      {==}
    case M.CBatch{bid, +pa, ph, pw, pp, ds, valid} <> +rest:
      +cb_val = {M.CBatch{bid, pa, ph, pw, pp, ds, valid} : M.ContractBatch}
      +al = M.check_skipped_addr(sk, pa)
      +ft = Bool.and(valid, M.usage_fits(M.usage_add(u, M.batch_usage(cb_val)), b))
      +step = M.apply_one_contract_batch_step(al, ft, cb_val, u, b, sk)
      select_contracts_whole_step(al, ft, cb_val, rest, u, b, sk,
        select_contracts_whole(rest, M.sel_usage(step), b, M.sel_skipped(step)))

law take_contract_prefix_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  for hx: {M.all_contracts(xs) == True{} : Bool}
  for hy: {M.all_users(ys) == True{} : Bool}
  {M.take_contract_prefix(M.entry_append(xs, ys)) == xs : List<&2, M.SelectedEntry>}

def take_contract_prefix_append(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      match ys:
        case Nil{}:
          {==}
        case M.SEntry{k, a, h, bid, w, p, pl} <> yrest:
          match k:
            case M.KindUser{}:
              {==}
            case M.KindContract{}:
              Arith.absurd(
                {M.SEntry{M.KindContract{}, a, h, bid, w, p, pl} <> M.take_contract_prefix(yrest) == Nil{} : List<&2, M.SelectedEntry>},
                Arith.bool_false_ne_true(hy))
    case M.SEntry{k, a, h, bid, w, p, pl} <> +rest:
      match k:
        case M.KindContract{}:
          cong(List<&2, M.SelectedEntry>, List<&2, M.SelectedEntry>,
            M.take_contract_prefix(M.entry_append(rest, ys)), rest,
            t => M.SEntry{M.KindContract{}, a, h, bid, w, p, pl} <> t,
            take_contract_prefix_append(rest, ys, hx, hy))
        case M.KindUser{}:
          Arith.absurd(
            {Nil{} == M.SEntry{M.KindUser{}, a, h, bid, w, p, pl} <> rest : List<&2, M.SelectedEntry>},
            Arith.bool_false_ne_true(hx))

# Law 3: Selector-Verifier Alignment
def Laws.selector_output_passes_verifier(contracts, users, base_u, b, h_base):
  +r = M.select_momentum(contracts, users, base_u, b)
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  h_ord = selector_contracts_precede_users_pf(contracts, users, base_u, b)
  h_v_sel = five_to_verifier_within_budgets(M.sel_usage(r), b,
    selector_five_budgets_pf(contracts, users, base_u, b, verifier_within_budgets_to_five(base_u, b, h_base)))
  h_v_ent = Equal.trans(Bool,
    M.verifier_within_budgets(M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), b),
    M.verifier_within_budgets(M.sel_usage(r), b),
    True{},
    cong(M.Usage, Bool, M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), M.sel_usage(r), u => M.verifier_within_budgets(u, b),
      Equal.sym(M.Usage, M.sel_usage(r), M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), selector_usage_exact_pf(contracts, users, base_u, b))),
    h_v_sel)
  h_kf = select_momentum_kind_valid(contracts, users, base_u, b)
  h_ver = Arith.bool_and_intro(
    M.contracts_precede_users(M.sel_entries(r)),
    Bool.and(M.verifier_within_budgets(M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), b), M.entries_kind_fields_valid(M.sel_entries(r))),
    h_ord,
    Arith.bool_and_intro(
      M.verifier_within_budgets(M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), b),
      M.entries_kind_fields_valid(M.sel_entries(r)),
      h_v_ent, h_kf))
  e_pref = Equal.trans(List<&2, M.SelectedEntry>,
    M.take_contract_prefix(M.sel_entries(M.join_phases(p1, p2))),
    M.take_contract_prefix(M.entry_append(M.sel_entries(p1), M.sel_entries(p2))),
    M.sel_entries(p1),
    cong(List<&2, M.SelectedEntry>, List<&2, M.SelectedEntry>,
      M.sel_entries(M.join_phases(p1, p2)), M.entry_append(M.sel_entries(p1), M.sel_entries(p2)),
      M.take_contract_prefix, join_phases_entries(p1, p2)),
    take_contract_prefix_append(M.sel_entries(p1), M.sel_entries(p2),
      select_contracts_all_contracts(contracts, base_u, b, Nil{}),
      select_users_all_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))))
  h_whole = Equal.trans(Bool,
    M.contract_batches_whole(contracts, M.take_contract_prefix(M.sel_entries(M.join_phases(p1, p2)))),
    M.contract_batches_whole(contracts, M.sel_entries(p1)),
    True{},
    cong(List<&2, M.SelectedEntry>, Bool, M.take_contract_prefix(M.sel_entries(M.join_phases(p1, p2))), M.sel_entries(p1), es => M.contract_batches_whole(contracts, es), e_pref),
    select_contracts_whole(contracts, base_u, b, Nil{}))
  (h_ver, h_whole)

# =============================================================================
# Section 4: Law 4 (`momentum_work_bounded`)
# =============================================================================

law descs_usage_eq_work:
  for +ds: List<&2, M.DescSpec>
  {M.descs_usage(ds)
   == M.Use{M.descs_wire(ds), M.descs_proto(ds), 0n, List.length(&2, M.DescSpec, ds), List.length(&2, M.DescSpec, ds)} : M.Usage}

def descs_usage_eq_work(ds):
  match ds:
    case Nil{}:
      {==}
    case M.DSpec{_, _, w, p} <> +rest:
      cong(M.Usage, M.Usage,
        M.descs_usage(rest),
        M.Use{M.descs_wire(rest), M.descs_proto(rest), 0n, List.length(&2, M.DescSpec, rest), List.length(&2, M.DescSpec, rest)},
        u => M.usage_add(M.Use{w, p, 0n, 1n, 1n}, u),
        descs_usage_eq_work(rest))

law batch_usage_eq_work:
  for +cb: M.ContractBatch
  {M.batch_usage(cb) == M.batch_work_usage(cb) : M.Usage}

def batch_usage_eq_work(cb):
  match cb:
    case M.CBatch{_, _, _, +pw, +pp, +ds, _}:
      cong(M.Usage, M.Usage,
        M.descs_usage(ds),
        M.Use{M.descs_wire(ds), M.descs_proto(ds), 0n, List.length(&2, M.DescSpec, ds), List.length(&2, M.DescSpec, ds)},
        u => M.usage_add(u, M.Use{pw, pp, 0n, 1n, 1n}),
        descs_usage_eq_work(ds))

law drop_contract_prefix_append:
  for +xs: List<&2, M.SelectedEntry>
  for +ys: List<&2, M.SelectedEntry>
  for hx: {M.all_contracts(xs) == True{} : Bool}
  for hy: {M.all_users(ys) == True{} : Bool}
  {M.drop_contract_prefix(M.entry_append(xs, ys)) == ys : List<&2, M.SelectedEntry>}

def drop_contract_prefix_append(xs, ys, hx, hy):
  match xs:
    case Nil{}:
      match ys:
        case Nil{}:
          {==}
        case M.SEntry{k, a, h, bid, w, p, pl} <> yrest:
          match k:
            case M.KindUser{}:
              {==}
            case M.KindContract{}:
              Arith.absurd(
                {M.drop_contract_prefix(yrest) == M.SEntry{M.KindContract{}, a, h, bid, w, p, pl} <> yrest : List<&2, M.SelectedEntry>},
                Arith.bool_false_ne_true(hy))
    case M.SEntry{k, a, h, bid, w, p, pl} <> +rest:
      match k:
        case M.KindContract{}:
          drop_contract_prefix_append(rest, ys, hx, hy)
        case M.KindUser{}:
          Arith.absurd(
            {M.SEntry{M.KindUser{}, a, h, bid, w, p, pl} <> M.entry_append(rest, ys) == ys : List<&2, M.SelectedEntry>},
            Arith.bool_false_ne_true(hx))

law all_contracts_entries_usage:
  for +xs: List<&2, M.SelectedEntry>
  for hx: {M.all_contracts(xs) == True{} : Bool}
  {M.entries_usage(xs)
   == M.Use{M.entries_wire(xs), M.entries_proto(xs), 0n, List.length(&2, M.SelectedEntry, xs), List.length(&2, M.SelectedEntry, xs)} : M.Usage}

def all_contracts_entries_usage(xs, hx):
  match xs:
    case Nil{}:
      {==}
    case M.SEntry{k, _, _, _, w, p, pl} <> +rest:
      match k:
        case M.KindContract{}:
          cong(M.Usage, M.Usage,
            M.entries_usage(rest),
            M.Use{M.entries_wire(rest), M.entries_proto(rest), 0n, List.length(&2, M.SelectedEntry, rest), List.length(&2, M.SelectedEntry, rest)},
            u => M.usage_add(M.Use{w, p, 0n, 1n, 1n}, u),
            all_contracts_entries_usage(rest, hx))
        case M.KindUser{}:
          Arith.absurd(
            {M.usage_add(M.Use{w, p, pl, 0n, 1n}, M.entries_usage(rest))
             == M.Use{Nat.add(w, M.entries_wire(rest)), Nat.add(p, M.entries_proto(rest)), 0n, 1n+List.length(&2, M.SelectedEntry, rest), 1n+List.length(&2, M.SelectedEntry, rest)} : M.Usage},
            Arith.bool_false_ne_true(hx))

law all_users_entries_usage:
  for +xs: List<&2, M.SelectedEntry>
  for hx: {M.all_users(xs) == True{} : Bool}
  {M.entries_usage(xs)
   == M.Use{M.entries_wire(xs), M.entries_proto(xs), M.entries_user_plasma(xs), 0n, List.length(&2, M.SelectedEntry, xs)} : M.Usage}

def all_users_entries_usage(xs, hx):
  match xs:
    case Nil{}:
      {==}
    case M.SEntry{k, _, _, _, w, p, pl} <> +rest:
      match k:
        case M.KindUser{}:
          cong(M.Usage, M.Usage,
            M.entries_usage(rest),
            M.Use{M.entries_wire(rest), M.entries_proto(rest), M.entries_user_plasma(rest), 0n, List.length(&2, M.SelectedEntry, rest)},
            u => M.usage_add(M.Use{w, p, pl, 0n, 1n}, u),
            all_users_entries_usage(rest, hx))
        case M.KindContract{}:
          Arith.absurd(
            {M.usage_add(M.Use{w, p, 0n, 1n, 1n}, M.entries_usage(rest))
             == M.Use{Nat.add(w, M.entries_wire(rest)), Nat.add(p, M.entries_proto(rest)), M.entries_user_plasma(rest), 0n, 1n+List.length(&2, M.SelectedEntry, rest)} : M.Usage},
            Arith.bool_false_ne_true(hx))

law momentum_work_eq_usage_add_split:
  for +base_u: M.Usage
  for +c_es: List<&2, M.SelectedEntry>
  for +u_es: List<&2, M.SelectedEntry>
  for hc1: {M.all_contracts(c_es) == True{} : Bool}
  for hc2: {M.all_contracts(c_es) == True{} : Bool}
  for hc3: {M.all_contracts(c_es) == True{} : Bool}
  for hu1: {M.all_users(u_es) == True{} : Bool}
  for hu2: {M.all_users(u_es) == True{} : Bool}
  for hu3: {M.all_users(u_es) == True{} : Bool}
  {M.usage_add(base_u, M.entries_usage(M.entry_append(c_es, u_es)))
   == M.momentum_work_from_entries(base_u, M.entry_append(c_es, u_es)) : M.Usage}

def momentum_work_eq_usage_add_split(base_u, c_es, u_es, hc1, hc2, hc3, hu1, hu2, hu3):
  match base_u:
    case M.Use{+bw, +bp, +bpl, +bcb, +bab}:
      +bu = {M.Use{bw, bp, bpl, bcb, bab} : M.Usage}
      +es = M.entry_append(c_es, u_es)
      +cu = {M.Use{M.entries_wire(c_es), M.entries_proto(c_es), 0n, List.length(&2, M.SelectedEntry, c_es), List.length(&2, M.SelectedEntry, c_es)} : M.Usage}
      +uu = {M.Use{M.entries_wire(u_es), M.entries_proto(u_es), M.entries_user_plasma(u_es), 0n, List.length(&2, M.SelectedEntry, u_es)} : M.Usage}
      +target_u = {M.Use{
        Nat.add(bw, Nat.add(M.entries_wire(c_es), M.entries_wire(u_es))),
        Nat.add(bp, Nat.add(M.entries_proto(c_es), M.entries_proto(u_es))),
        Nat.add(bpl, M.entries_user_plasma(u_es)),
        Nat.add(bcb, List.length(&2, M.SelectedEntry, c_es)),
        Nat.add(bab, Nat.add(List.length(&2, M.SelectedEntry, c_es), List.length(&2, M.SelectedEntry, u_es)))} : M.Usage}
      e1 = cong(M.Usage, M.Usage, M.entries_usage(es), M.usage_add(M.entries_usage(c_es), M.entries_usage(u_es)), x => M.usage_add(bu, x), entries_usage_append_clean(c_es, u_es))
      e2 = cong(M.Usage, M.Usage, M.entries_usage(c_es), cu, x => M.usage_add(bu, M.usage_add(x, M.entries_usage(u_es))), all_contracts_entries_usage(c_es, hc1))
      e3 = cong(M.Usage, M.Usage, M.entries_usage(u_es), uu, x => M.usage_add(bu, M.usage_add(cu, x)), all_users_entries_usage(u_es, hu1))
      e4 = cong(Nat, M.Usage, Nat.add(List.length(&2, M.SelectedEntry, c_es), 0n), List.length(&2, M.SelectedEntry, c_es),
        n => M.Use{
          Nat.add(bw, Nat.add(M.entries_wire(c_es), M.entries_wire(u_es))),
          Nat.add(bp, Nat.add(M.entries_proto(c_es), M.entries_proto(u_es))),
          Nat.add(bpl, M.entries_user_plasma(u_es)),
          Nat.add(bcb, n),
          Nat.add(bab, Nat.add(List.length(&2, M.SelectedEntry, c_es), List.length(&2, M.SelectedEntry, u_es)))},
        Arith.add_zero_r(List.length(&2, M.SelectedEntry, c_es)))
      e_lhs = Equal.trans(M.Usage,
        M.usage_add(bu, M.entries_usage(es)),
        M.usage_add(bu, M.usage_add(cu, uu)),
        target_u,
        Equal.trans(M.Usage,
          M.usage_add(bu, M.entries_usage(es)),
          M.usage_add(bu, M.usage_add(cu, M.entries_usage(u_es))),
          M.usage_add(bu, M.usage_add(cu, uu)),
          Equal.trans(M.Usage,
            M.usage_add(bu, M.entries_usage(es)),
            M.usage_add(bu, M.usage_add(M.entries_usage(c_es), M.entries_usage(u_es))),
            M.usage_add(bu, M.usage_add(cu, M.entries_usage(u_es))),
            e1, e2),
          e3),
        e4)
      e_take = take_contract_prefix_append(c_es, u_es, hc2, hu2)
      e_drop = drop_contract_prefix_append(c_es, u_es, hc3, hu3)
      e_r1 = cong(List<&2, M.SelectedEntry>, M.Usage, M.take_contract_prefix(es), c_es,
        cs => M.Use{
          Nat.add(bw, Nat.add(M.entries_wire(cs), M.entries_wire(M.drop_contract_prefix(es)))),
          Nat.add(bp, Nat.add(M.entries_proto(cs), M.entries_proto(M.drop_contract_prefix(es)))),
          Nat.add(bpl, M.entries_user_plasma(M.drop_contract_prefix(es))),
          Nat.add(bcb, List.length(&2, M.SelectedEntry, cs)),
          Nat.add(bab, Nat.add(List.length(&2, M.SelectedEntry, cs), List.length(&2, M.SelectedEntry, M.drop_contract_prefix(es))))},
        e_take)
      e_r2 = cong(List<&2, M.SelectedEntry>, M.Usage, M.drop_contract_prefix(es), u_es,
        us => M.Use{
          Nat.add(bw, Nat.add(M.entries_wire(c_es), M.entries_wire(us))),
          Nat.add(bp, Nat.add(M.entries_proto(c_es), M.entries_proto(us))),
          Nat.add(bpl, M.entries_user_plasma(us)),
          Nat.add(bcb, List.length(&2, M.SelectedEntry, c_es)),
          Nat.add(bab, Nat.add(List.length(&2, M.SelectedEntry, c_es), List.length(&2, M.SelectedEntry, us)))},
        e_drop)
      e_rhs = Equal.trans(M.Usage, M.momentum_work_from_entries(bu, es),
        M.Use{
          Nat.add(bw, Nat.add(M.entries_wire(c_es), M.entries_wire(M.drop_contract_prefix(es)))),
          Nat.add(bp, Nat.add(M.entries_proto(c_es), M.entries_proto(M.drop_contract_prefix(es)))),
          Nat.add(bpl, M.entries_user_plasma(M.drop_contract_prefix(es))),
          Nat.add(bcb, List.length(&2, M.SelectedEntry, c_es)),
          Nat.add(bab, Nat.add(List.length(&2, M.SelectedEntry, c_es), List.length(&2, M.SelectedEntry, M.drop_contract_prefix(es))))},
        target_u,
        e_r1, e_r2)
      Equal.trans(M.Usage, M.usage_add(bu, M.entries_usage(es)), target_u, M.momentum_work_from_entries(bu, es),
        e_lhs, Equal.sym(M.Usage, M.momentum_work_from_entries(bu, es), target_u, e_rhs))

law selector_usage_eq_momentum_work_pf:
  for +contracts: List<&2, M.ContractBatch>
  for +users: List<&2, M.UserCand>
  for +base_u: M.Usage
  for +b: M.Budgets
  {M.sel_usage(M.select_momentum(contracts, users, base_u, b))
   == M.momentum_work_from_entries(base_u, M.sel_entries(M.select_momentum(contracts, users, base_u, b))) : M.Usage}

def selector_usage_eq_momentum_work_pf(contracts, users, base_u, b):
  +p1 = M.select_contracts(contracts, base_u, b, Nil{})
  +p2 = M.select_users(users, M.sel_usage(p1), b, M.sel_skipped(p1))
  +r = M.join_phases(p1, p2)
  +app = M.entry_append(M.sel_entries(p1), M.sel_entries(p2))
  e_exact = selector_usage_exact_pf(contracts, users, base_u, b)
  e_j1 = cong(List<&2, M.SelectedEntry>, M.Usage, M.sel_entries(r), app, es => M.usage_add(base_u, M.entries_usage(es)), join_phases_entries(p1, p2))
  e_mid = momentum_work_eq_usage_add_split(base_u, M.sel_entries(p1), M.sel_entries(p2),
    select_contracts_all_contracts(contracts, base_u, b, Nil{}),
    select_contracts_all_contracts(contracts, base_u, b, Nil{}),
    select_contracts_all_contracts(contracts, base_u, b, Nil{}),
    select_users_all_users(users, M.sel_usage(p1), b, M.sel_skipped(p1)),
    select_users_all_users(users, M.sel_usage(p1), b, M.sel_skipped(p1)),
    select_users_all_users(users, M.sel_usage(p1), b, M.sel_skipped(p1)))
  e_j2 = cong(List<&2, M.SelectedEntry>, M.Usage, app, M.sel_entries(r), es => M.momentum_work_from_entries(base_u, es),
    Equal.sym(List<&2, M.SelectedEntry>, M.sel_entries(r), app, join_phases_entries(p1, p2)))
  Equal.trans(M.Usage,
    M.sel_usage(r),
    M.usage_add(base_u, M.entries_usage(app)),
    M.momentum_work_from_entries(base_u, M.sel_entries(r)),
    Equal.trans(M.Usage, M.sel_usage(r), M.usage_add(base_u, M.entries_usage(M.sel_entries(r))), M.usage_add(base_u, M.entries_usage(app)), e_exact, e_j1),
    Equal.trans(M.Usage, M.usage_add(base_u, M.entries_usage(app)), M.momentum_work_from_entries(base_u, app), M.momentum_work_from_entries(base_u, M.sel_entries(r)), e_mid, e_j2))

# Law 4: Descendant-Inclusive Momentum Work Boundedness & Exact Accounting
def Laws.momentum_work_bounded(cb, contracts, users, base_u, b):
  (batch_usage_eq_work(cb),
   (Equal.trans(M.Usage, M.entries_usage(M.batch_to_entries(cb)), M.batch_usage(cb), M.batch_work_usage(cb),
      batch_entries_usage_eq(cb), batch_usage_eq_work(cb)),
    (selector_usage_eq_momentum_work_pf(contracts, users, base_u, b),
     h_base =>
       %selector_usage_eq_momentum_work_pf(contracts, users, base_u, b) : FiveOk(_, b)
       selector_five_budgets_pf(contracts, users, base_u, b, verifier_within_budgets_to_five(base_u, b, h_base)))))
