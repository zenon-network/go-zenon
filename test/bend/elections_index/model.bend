import Base
import ../common/arith.bend as Arith

# Phase 3 Bend Model (`test/bend/elections_index/model.bend`)
#
# Formally models Legacy DPoS v1 elections/points, go-zenon-v1's O(1)
# incremental DelegationIndex, and the Narwhal/Tusk FinalityWatermark seam
# from spec/04 §2.1-§2.4, spec/02 §4 & §5.3, and spec/09 §3.4:
#   1. Incremental DelegationIndex vs full-scan ComputePillarDelegations
#      (Register, Revoke, Delegate/re-delegate, Undelegate, ZNN credit/transfer,
#       Commit, Rollback; own pillar stake NEVER counted without delegation).
#   2. SortPDByWeight (Weight DESC, Name ASC) strict total order.
#   3. SelectProducers (P == 0 refused, P < 30 repeats cleanly, P >= 30 picks
#      top_k from groupA, appends unselected top to tail of groupB WITHOUT
#      re-sorting groupB, picks rand_k from groupB, shuffles order).
#   4. genProofTime (tick 0,1 -> T0+1; tick >= 2 -> T0 + (tick-1)*dur),
#      GetMomentumBeforeTime (strictly < t), on-grid slot timestamp check.
#   5. PeriodPoints & CompoundPoints (hash-chain contiguity, backwards
#      LeftAppend associativity, unfinished point never cached, TruncDiv
#      averaging over numPresent not hardcoded 288, reorg EndHash check).
#   6. FinalityWatermark: effectiveMaxReorg(max_reorg, frontier, finalized)
#      = min(max_reorg, frontier - finalized).
#
# Pure terminating Bend 2.0.40 model with strict left-to-right structural termination.

# =============================================================================
# 0. Shared Nat & List Helpers
# =============================================================================

def nat_min_step(le: Bool, a: Nat, b: Nat) -> Nat:
  match le:
    case True{}:
      a
    case False{}:
      b

def nat_min(+a: Nat, +b: Nat) -> Nat:
  nat_min_step(Nat.is_le(a, b), a, b)

def pick_nat(b: Bool, t: Nat, f: Nat) -> Nat:
  match b:
    case True{}:
      t
    case False{}:
      f

def pick_bool(b: Bool, t: Bool, f: Bool) -> Bool:
  match b:
    case True{}:
      t
    case False{}:
      f

def maybe_nat_eq(a: Maybe<&2, Nat>, b: Maybe<&2, Nat>) -> Bool:
  match a b:
    case None{} None{}:
      True{}
    case Some{x} Some{y}:
      Nat.is_eq(x, y)
    case _ _:
      False{}

# =============================================================================
# 1. Incremental DelegationIndex vs Full-Scan ComputePillarDelegations
# =============================================================================

type PillarRec is Data:
  PRec{name: Nat, stake: Nat, active: Bool}

type DelegRec is Data:
  DRec{backer: Nat, pillar: Nat}

type BalRec is Data:
  BRec{addr: Nat, znn: Nat}

type WeightEntry is Data:
  WEnt{name: Nat, weight: Nat}

type ChainState is Data:
  CState{
    pillars: List<&2, PillarRec>,
    delegs: List<&2, DelegRec>,
    bals: List<&2, BalRec>
  }

type IdxSnap is Data:
  ISnap{
    cs: ChainState,
    idx: List<&2, WeightEntry>
  }

type IdxSys is Data:
  Sys{
    cs: ChainState,
    idx: List<&2, WeightEntry>,
    hist: List<&2, IdxSnap>
  }

type ChainOp is Data:
  OpRegister{p: Nat, stake: Nat}
  OpRevoke{p: Nat}
  OpDelegate{backer: Nat, pillar: Nat}
  OpUndelegate{backer: Nat}
  OpCreditZnn{addr: Nat, amt: Nat}
  OpTransferZnn{from: Nat, to: Nat, amt: Nat}
  OpCommit{}
  OpRollback{}

def empty_chain_state() -> ChainState:
  CState{Nil{}, Nil{}, Nil{}}

def empty_sys() -> IdxSys:
  Sys{empty_chain_state(), Nil{}, Nil{}}

def sys_cs(s: IdxSys) -> ChainState:
  match s:
    case Sys{cs, _, _}:
      cs

def sys_idx(s: IdxSys) -> List<&2, WeightEntry>:
  match s:
    case Sys{_, idx, _}:
      idx

def sys_hist(s: IdxSys) -> List<&2, IdxSnap>:
  match s:
    case Sys{_, _, h}:
      h

def cs_pillars(cs: ChainState) -> List<&2, PillarRec>:
  match cs:
    case CState{ps, _, _}:
      ps

def cs_delegs(cs: ChainState) -> List<&2, DelegRec>:
  match cs:
    case CState{_, ds, _}:
      ds

def cs_bals(cs: ChainState) -> List<&2, BalRec>:
  match cs:
    case CState{_, _, bs}:
      bs

# --- Pillars map (unique names) ---

def pillars_has(ps: List<&2, PillarRec>, +p: Nat) -> Bool:
  match ps:
    case Nil{}:
      False{}
    case PRec{n, _, _} <> rest:
      Bool.or(Nat.is_eq(n, p), pillars_has(rest, p))

def pillars_no_dups(ps: List<&2, PillarRec>) -> Bool:
  match ps:
    case Nil{}:
      True{}
    case PRec{n, _, _} <> +rest:
      Bool.and(Bool.not(pillars_has(rest, n)), pillars_no_dups(rest))

def pillar_is_active(ps: List<&2, PillarRec>, +p: Nat) -> Bool:
  match ps:
    case Nil{}:
      False{}
    case PRec{n, _, act} <> rest:
      pick_bool(Nat.is_eq(n, p), act, pillar_is_active(rest, p))

def pillars_remove_keep(hit: Bool, e: PillarRec, rest: List<&2, PillarRec>) -> List<&2, PillarRec>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rest

def pillars_remove(ps: List<&2, PillarRec>, +p: Nat) -> List<&2, PillarRec>:
  match ps:
    case Nil{}:
      Nil{}
    case PRec{+n, st, act} <> rest:
      pillars_remove_keep(Nat.is_eq(n, p), PRec{n, st, act}, pillars_remove(rest, p))

def pillars_set(ps: List<&2, PillarRec>, +p: Nat, stake: Nat, act: Bool) -> List<&2, PillarRec>:
  PRec{p, stake, act} <> pillars_remove(ps, p)

# --- Delegations map (unique backers) ---

def delegs_has(ds: List<&2, DelegRec>, +b: Nat) -> Bool:
  match ds:
    case Nil{}:
      False{}
    case DRec{bk, _} <> rest:
      Bool.or(Nat.is_eq(bk, b), delegs_has(rest, b))

def delegs_no_dups(ds: List<&2, DelegRec>) -> Bool:
  match ds:
    case Nil{}:
      True{}
    case DRec{bk, _} <> +rest:
      Bool.and(Bool.not(delegs_has(rest, bk)), delegs_no_dups(rest))

def pick_maybe_nat(hit: Bool, v: Nat, rest: Maybe<&2, Nat>) -> Maybe<&2, Nat>:
  match hit:
    case True{}:
      Some{v}
    case False{}:
      rest

def deleg_get(ds: List<&2, DelegRec>, +b: Nat) -> Maybe<&2, Nat>:
  match ds:
    case Nil{}:
      None{}
    case DRec{bk, p} <> rest:
      pick_maybe_nat(Nat.is_eq(bk, b), p, deleg_get(rest, b))

def delegs_remove_keep(hit: Bool, e: DelegRec, rest: List<&2, DelegRec>) -> List<&2, DelegRec>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rest

def delegs_remove(ds: List<&2, DelegRec>, +b: Nat) -> List<&2, DelegRec>:
  match ds:
    case Nil{}:
      Nil{}
    case DRec{+bk, p} <> rest:
      delegs_remove_keep(Nat.is_eq(bk, b), DRec{bk, p}, delegs_remove(rest, b))

def delegs_set(ds: List<&2, DelegRec>, +b: Nat, p: Nat) -> List<&2, DelegRec>:
  DRec{b, p} <> delegs_remove(ds, b)

# --- ZNN Balances map (unique addresses) ---

def bals_has(bs: List<&2, BalRec>, +a: Nat) -> Bool:
  match bs:
    case Nil{}:
      False{}
    case BRec{ad, _} <> rest:
      Bool.or(Nat.is_eq(ad, a), bals_has(rest, a))

def bals_no_dups(bs: List<&2, BalRec>) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case BRec{ad, _} <> +rest:
      Bool.and(Bool.not(bals_has(rest, ad)), bals_no_dups(rest))

def bal_get(bs: List<&2, BalRec>, +a: Nat) -> Nat:
  match bs:
    case Nil{}:
      0n
    case BRec{ad, z} <> rest:
      pick_nat(Nat.is_eq(ad, a), z, bal_get(rest, a))

def bals_remove_keep(hit: Bool, e: BalRec, rest: List<&2, BalRec>) -> List<&2, BalRec>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rest

def bals_remove(bs: List<&2, BalRec>, +a: Nat) -> List<&2, BalRec>:
  match bs:
    case Nil{}:
      Nil{}
    case BRec{+ad, z} <> rest:
      bals_remove_keep(Nat.is_eq(ad, a), BRec{ad, z}, bals_remove(rest, a))

def bals_set(bs: List<&2, BalRec>, +a: Nat, z: Nat) -> List<&2, BalRec>:
  BRec{a, z} <> bals_remove(bs, a)

# --- Incremental Weight Index map ---

def idx_get_weight(idx: List<&2, WeightEntry>, +p: Nat) -> Nat:
  match idx:
    case Nil{}:
      0n
    case WEnt{n, w} <> rest:
      pick_nat(Nat.is_eq(n, p), w, idx_get_weight(rest, p))

def idx_remove_keep(hit: Bool, e: WeightEntry, rest: List<&2, WeightEntry>) -> List<&2, WeightEntry>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rest

def idx_remove(idx: List<&2, WeightEntry>, +p: Nat) -> List<&2, WeightEntry>:
  match idx:
    case Nil{}:
      Nil{}
    case WEnt{+n, w} <> rest:
      idx_remove_keep(Nat.is_eq(n, p), WEnt{n, w}, idx_remove(rest, p))

def idx_set(idx: List<&2, WeightEntry>, +p: Nat, w: Nat) -> List<&2, WeightEntry>:
  WEnt{p, w} <> idx_remove(idx, p)

# --- Full-Scan Reference ComputePillarDelegations (spec/04 §2.2) ---

def sum_add_if(hit: Bool, amt: Nat, rest: Nat) -> Nat:
  match hit:
    case True{}:
      Nat.add(amt, rest)
    case False{}:
      rest

def sum_delegated_znn(ds: List<&2, DelegRec>, +bs: List<&2, BalRec>, +p: Nat) -> Nat:
  match ds:
    case Nil{}:
      0n
    case DRec{bk, dp} <> rest:
      sum_add_if(Nat.is_eq(dp, p), bal_get(bs, bk), sum_delegated_znn(rest, bs, p))

def full_scan_weight_active(act: Bool, ds: List<&2, DelegRec>, bs: List<&2, BalRec>, p: Nat) -> Nat:
  match act:
    case True{}:
      sum_delegated_znn(ds, bs, p)
    case False{}:
      0n

def full_scan_weight(cs: ChainState, +p: Nat) -> Nat:
  match cs:
    case CState{ps, ds, bs}:
      full_scan_weight_active(pillar_is_active(ps, p), ds, bs, p)

# --- Incremental DelegationIndex Mutant Hooks & Transitions ---

# Mutant hook #13: pillar-own-stake-counted-without-delegation
def idx_register_own_stake(stake: Nat) -> Nat:
  0n

# Mutant hook #2: index-keeps-revoked-pillar-weight
def idx_revoke_remove_enabled() -> Bool:
  True{}

# Mutant hook #1: index-forgets-old-pillar-on-redelegate
def idx_redelegate_sub_old(w: Nat, bal: Nat) -> Nat:
  Nat.sub(w, bal)

# Mutant hook #3: index-misses-receiver-znn-credit
def idx_transfer_credit_to(w: Nat, amt: Nat) -> Nat:
  Nat.add(w, amt)

# Mutant hook #4: index-drifts-on-rollback
def idx_rollback_apply_enabled() -> Bool:
  True{}

def idx_sub_if_active(act: Bool, +idx: List<&2, WeightEntry>, +p: Nat, amt: Nat) -> List<&2, WeightEntry>:
  match act:
    case True{}:
      idx_set(idx, p, idx_redelegate_sub_old(idx_get_weight(idx, p), amt))
    case False{}:
      idx

def idx_debit_if_active(act: Bool, +idx: List<&2, WeightEntry>, +p: Nat, amt: Nat) -> List<&2, WeightEntry>:
  match act:
    case True{}:
      idx_set(idx, p, Nat.sub(idx_get_weight(idx, p), amt))
    case False{}:
      idx

def idx_add_if_active(act: Bool, +idx: List<&2, WeightEntry>, +p: Nat, amt: Nat) -> List<&2, WeightEntry>:
  match act:
    case True{}:
      idx_set(idx, p, Nat.add(idx_get_weight(idx, p), amt))
    case False{}:
      idx

def idx_credit_if_active(act: Bool, +idx: List<&2, WeightEntry>, +p: Nat, amt: Nat) -> List<&2, WeightEntry>:
  match act:
    case True{}:
      idx_set(idx, p, idx_transfer_credit_to(idx_get_weight(idx, p), amt))
    case False{}:
      idx

def idx_revoke_step(en: Bool, idx: List<&2, WeightEntry>, p: Nat) -> List<&2, WeightEntry>:
  match en:
    case True{}:
      idx_remove(idx, p)
    case False{}:
      idx

def idx_on_old_deleg(old_opt: Maybe<&2, Nat>, ps: List<&2, PillarRec>, idx: List<&2, WeightEntry>, amt: Nat) -> List<&2, WeightEntry>:
  match old_opt:
    case None{}:
      idx
    case Some{+old_p}:
      idx_sub_if_active(pillar_is_active(ps, old_p), idx, old_p, amt)

def idx_on_credit_deleg(d_opt: Maybe<&2, Nat>, ps: List<&2, PillarRec>, idx: List<&2, WeightEntry>, amt: Nat) -> List<&2, WeightEntry>:
  match d_opt:
    case None{}:
      idx
    case Some{+dp}:
      idx_credit_if_active(pillar_is_active(ps, dp), idx, dp, amt)

def idx_on_debit_deleg(d_opt: Maybe<&2, Nat>, ps: List<&2, PillarRec>, idx: List<&2, WeightEntry>, amt: Nat) -> List<&2, WeightEntry>:
  match d_opt:
    case None{}:
      idx
    case Some{+dp}:
      idx_debit_if_active(pillar_is_active(ps, dp), idx, dp, amt)

def apply_credit_znn(s: IdxSys, +addr: Nat, +amt: Nat) -> IdxSys:
  match s:
    case Sys{CState{+ps, +ds, +bs}, idx, hist}:
      bs1 = bals_set(bs, addr, Nat.add(bal_get(bs, addr), amt))
      idx1 = idx_on_credit_deleg(deleg_get(ds, addr), ps, idx, amt)
      Sys{CState{ps, ds, bs1}, idx1, hist}

def apply_debit_znn(s: IdxSys, +addr: Nat, +amt: Nat) -> IdxSys:
  match s:
    case Sys{CState{+ps, +ds, +bs}, idx, hist}:
      bs1 = bals_set(bs, addr, Nat.sub(bal_get(bs, addr), amt))
      idx1 = idx_on_debit_deleg(deleg_get(ds, addr), ps, idx, amt)
      Sys{CState{ps, ds, bs1}, idx1, hist}

def apply_transfer_step(ok: Bool, s: IdxSys, from: Nat, to: Nat, +amt: Nat) -> IdxSys:
  match ok:
    case True{}:
      apply_credit_znn(apply_debit_znn(s, from, amt), to, amt)
    case False{}:
      s

def idx_rollback_pick(en: Bool, pidx: List<&2, WeightEntry>, cur_idx: List<&2, WeightEntry>) -> List<&2, WeightEntry>:
  match en:
    case True{}:
      pidx
    case False{}:
      cur_idx

def apply_rollback(cs: ChainState, idx: List<&2, WeightEntry>, hist: List<&2, IdxSnap>) -> IdxSys:
  match hist:
    case Nil{}:
      Sys{cs, idx, Nil{}}
    case ISnap{pcs, pidx} <> rest:
      Sys{pcs, idx_rollback_pick(idx_rollback_apply_enabled(), pidx, idx), rest}

def apply_op(op: ChainOp, s: IdxSys) -> IdxSys:
  match op:
    case OpRegister{+p, +stake}:
      match s:
        case Sys{CState{ps, +ds, +bs}, idx, hist}:
          ps1 = pillars_set(ps, p, stake, True{})
          w0 = Nat.add(idx_register_own_stake(stake), sum_delegated_znn(ds, bs, p))
          idx1 = idx_set(idx, p, w0)
          Sys{CState{ps1, ds, bs}, idx1, hist}
    case OpRevoke{+p}:
      match s:
        case Sys{CState{ps, ds, bs}, idx, hist}:
          ps1 = pillars_set(ps, p, 0n, False{})
          idx1 = idx_revoke_step(idx_revoke_remove_enabled(), idx, p)
          Sys{CState{ps1, ds, bs}, idx1, hist}
    case OpDelegate{+bk, +np}:
      match s:
        case Sys{CState{+ps, +ds, +bs}, idx, hist}:
          +b = bal_get(bs, bk)
          idx1 = idx_on_old_deleg(deleg_get(ds, bk), ps, idx, b)
          idx2 = idx_add_if_active(pillar_is_active(ps, np), idx1, np, b)
          ds1 = delegs_set(ds, bk, np)
          Sys{CState{ps, ds1, bs}, idx2, hist}
    case OpUndelegate{+bk}:
      match s:
        case Sys{CState{+ps, +ds, +bs}, idx, hist}:
          b = bal_get(bs, bk)
          idx1 = idx_on_old_deleg(deleg_get(ds, bk), ps, idx, b)
          ds1 = delegs_remove(ds, bk)
          Sys{CState{ps, ds1, bs}, idx1, hist}
    case OpCreditZnn{addr, amt}:
      apply_credit_znn(s, addr, amt)
    case OpTransferZnn{+from, to, +amt}:
      match s:
        case Sys{CState{ps, ds, +bs}, idx, hist}:
          apply_transfer_step(Nat.is_le(amt, bal_get(bs, from)), Sys{CState{ps, ds, bs}, idx, hist}, from, to, amt)
    case OpCommit{}:
      match s:
        case Sys{+cs, +idx, hist}:
          Sys{cs, idx, ISnap{cs, idx} <> hist}
    case OpRollback{}:
      match s:
        case Sys{cs, idx, hist}:
          apply_rollback(cs, idx, hist)

def run_ops(ops: List<&2, ChainOp>, s: IdxSys) -> IdxSys:
  match ops:
    case Nil{}:
      s
    case op <> rest:
      run_ops(rest, apply_op(op, s))

# =============================================================================
# 2. SortPDByWeight (Weight DESC, Name ASC)
# =============================================================================

type PillarDeleg is Data:
  PD{name: Nat, weight: Nat}

def pd_name(x: PillarDeleg) -> Nat:
  match x:
    case PD{n, _}:
      n

def pd_weight(x: PillarDeleg) -> Nat:
  match x:
    case PD{_, w}:
      w

def pd_eq(a: PillarDeleg, b: PillarDeleg) -> Bool:
  match a b:
    case PD{na, wa} PD{nb, wb}:
      Bool.and(Nat.is_eq(na, nb), Nat.is_eq(wa, wb))

# Mutant hook #12: sort-pd-tiebreak-descending-name
def sort_pd_tie_lt(na: Nat, nb: Nat) -> Bool:
  Nat.is_lt(na, nb)

def pd_before(a: PillarDeleg, b: PillarDeleg) -> Bool:
  match a b:
    case PD{na, +wa} PD{nb, +wb}:
      Bool.or(Nat.is_gt(wa, wb), Bool.and(Nat.is_eq(wa, wb), sort_pd_tie_lt(na, nb)))

def pd_insert_step(before: Bool, x: PillarDeleg, y: PillarDeleg, rest_ins: List<&2, PillarDeleg>, orig_rest: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  match before:
    case True{}:
      x <> y <> orig_rest
    case False{}:
      y <> rest_ins

def pd_insert(+x: PillarDeleg, ys: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  match ys:
    case Nil{}:
      [x]
    case +y <> +rest:
      pd_insert_step(pd_before(x, y), x, y, pd_insert(x, rest), rest)

def sort_pd_by_weight(xs: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  match xs:
    case Nil{}:
      Nil{}
    case x <> rest:
      pd_insert(x, sort_pd_by_weight(rest))

def pd_is_sorted(xs: List<&2, PillarDeleg>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case _ <> Nil{}:
      True{}
    case x <> +y <> rest:
      Bool.and(Bool.not(pd_before(y, x)), pd_is_sorted(y <> rest))

# =============================================================================
# 3. SelectProducers (P == 0, P < node_count, P >= node_count)
# =============================================================================

type SelectRes is Data:
  SelErrEmpty{}
  SelOk{producers: List<&2, PillarDeleg>}

def sres_is_empty_err(r: SelectRes) -> Bool:
  match r:
    case SelErrEmpty{}:
      True{}
    case SelOk{_}:
      False{}

def sres_producers(r: SelectRes) -> List<&2, PillarDeleg>:
  match r:
    case SelErrEmpty{}:
      Nil{}
    case SelOk{ps}:
      ps

def list_take_pd(n: Nat, xs: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  match n xs:
    case 0n _:
      Nil{}
    case 1n+_ Nil{}:
      Nil{}
    case 1n+np x <> rest:
      x <> list_take_pd(np, rest)

def list_drop_pd(n: Nat, xs: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  match n xs:
    case 0n ys:
      ys
    case 1n+_ Nil{}:
      Nil{}
    case 1n+np _ <> rest:
      list_drop_pd(np, rest)

def nat_mem(xs: List<&2, Nat>, +target: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case x <> rest:
      Bool.or(Nat.is_eq(x, target), nat_mem(rest, target))

def pd_mem(xs: List<&2, PillarDeleg>, +target: PillarDeleg) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case x <> rest:
      Bool.or(pd_eq(x, target), pd_mem(rest, target))

def all_in_pd(xs: List<&2, PillarDeleg>, +src: List<&2, PillarDeleg>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case x <> rest:
      Bool.and(pd_mem(src, x), all_in_pd(rest, src))

def nth_pd(idx: Nat, xs: List<&2, PillarDeleg>, fallback: PillarDeleg) -> PillarDeleg:
  match idx xs:
    case 0n Nil{}:
      fallback
    case 0n x <> _:
      x
    case 1n+_ Nil{}:
      fallback
    case 1n+ip _ <> rest:
      nth_pd(ip, rest, fallback)

def apply_perm_pd(idxs: List<&2, Nat>, +xs: List<&2, PillarDeleg>, +fallback: PillarDeleg) -> List<&2, PillarDeleg>:
  match idxs:
    case Nil{}:
      Nil{}
    case i <> rest:
      nth_pd(i, xs, fallback) <> apply_perm_pd(rest, xs, fallback)

# Repeat a non-empty list `unit` to exact length `target`
def repeat_fill_step(rem: Nat, cur: List<&2, PillarDeleg>, +unit: List<&2, PillarDeleg>, +fallback: PillarDeleg) -> List<&2, PillarDeleg>:
  match rem cur:
    case 0n _:
      Nil{}
    case 1n+rp Nil{}:
      match unit:
        case Nil{}:
          fallback <> repeat_fill_step(rp, Nil{}, Nil{}, fallback)
        case u <> urest:
          u <> repeat_fill_step(rp, urest, u <> urest, fallback)
    case 1n+rp x <> rest:
      x <> repeat_fill_step(rp, rest, unit, fallback)

def repeat_fill_pd(target: Nat, +unit: List<&2, PillarDeleg>, fallback: PillarDeleg) -> List<&2, PillarDeleg>:
  repeat_fill_step(target, unit, unit, fallback)

# Mutant hook #7: unselected-top15-dropped-from-groupB
def select_append_unselected(groupB0: List<&2, PillarDeleg>, unselected: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  List.append(&2, PillarDeleg, groupB0, unselected)

# Mutant hook #8: groupB-resorted-after-append
def select_maybe_resort_groupB(groupB: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  groupB

def select_build_groupB(groupB0: List<&2, PillarDeleg>, unselected: List<&2, PillarDeleg>) -> List<&2, PillarDeleg>:
  select_maybe_resort_groupB(select_append_unselected(groupB0, unselected))

def select_producers_full(
  +top_k: Nat,
  +rand_k: Nat,
  +sorted: List<&2, PillarDeleg>,
  +fb: PillarDeleg,
  perm_a: List<&2, Nat>,
  perm_b: List<&2, Nat>,
  perm_shuf: List<&2, Nat>
) -> SelectRes:
  +n_total = Nat.add(top_k, rand_k)
  +groupA = list_take_pd(n_total, sorted)
  groupB0 = list_drop_pd(n_total, sorted)
  +permA_elems = apply_perm_pd(perm_a, groupA, fb)
  picked_top = list_take_pd(top_k, permA_elems)
  unselected_top = list_drop_pd(top_k, permA_elems)
  +groupB = select_build_groupB(groupB0, unselected_top)
  picked_rand = list_take_pd(rand_k, apply_perm_pd(perm_b, groupB, fb))
  +combined = List.append(&2, PillarDeleg, picked_top, picked_rand)
  SelOk{apply_perm_pd(perm_shuf, combined, fb)}

def select_producers_small(
  +n_total: Nat,
  +sorted: List<&2, PillarDeleg>,
  +fb: PillarDeleg,
  perm_a: List<&2, Nat>,
  perm_shuf: List<&2, Nat>
) -> SelectRes:
  +permed = apply_perm_pd(perm_a, sorted, fb)
  +filled = repeat_fill_pd(n_total, permed, fb)
  SelOk{apply_perm_pd(perm_shuf, filled, fb)}

def select_producers_branch(
  is_full: Bool,
  +top_k: Nat,
  +rand_k: Nat,
  +sorted: List<&2, PillarDeleg>,
  +fb: PillarDeleg,
  perm_a: List<&2, Nat>,
  perm_b: List<&2, Nat>,
  perm_shuf: List<&2, Nat>
) -> SelectRes:
  match is_full:
    case True{}:
      select_producers_full(top_k, rand_k, sorted, fb, perm_a, perm_b, perm_shuf)
    case False{}:
      select_producers_small(Nat.add(top_k, rand_k), sorted, fb, perm_a, perm_shuf)

def select_producers_nonempty(
  +top_k: Nat,
  +rand_k: Nat,
  sorted: List<&2, PillarDeleg>,
  perm_a: List<&2, Nat>,
  perm_b: List<&2, Nat>,
  perm_shuf: List<&2, Nat>
) -> SelectRes:
  match sorted:
    case Nil{}:
      SelErrEmpty{}
    case +hd <> +tl:
      +all_s = {hd <> tl : List<&2, PillarDeleg>}
      select_producers_branch(
        Nat.is_le(Nat.add(top_k, rand_k), List.length(&2, PillarDeleg, all_s)),
        top_k, rand_k, all_s, hd, perm_a, perm_b, perm_shuf)

def select_producers(
  +top_k: Nat,
  +rand_k: Nat,
  ds: List<&2, PillarDeleg>,
  perm_a: List<&2, Nat>,
  perm_b: List<&2, Nat>,
  perm_shuf: List<&2, Nat>
) -> SelectRes:
  match ds:
    case Nil{}:
      SelErrEmpty{}
    case d <> rest:
      select_producers_nonempty(top_k, rand_k, sort_pd_by_weight(d <> rest), perm_a, perm_b, perm_shuf)

# =============================================================================
# 4. genProofTime, GetMomentumBeforeTime & On-Grid Slot Timestamp Verification
# =============================================================================

# Mutant hook #6: tick-1-uses-tick-formula
def proof_time_tick1(t0: Nat, tick_dur: Nat) -> Nat:
  Nat.add(t0, 1n)

def gen_proof_time(t0: Nat, tick_dur: Nat, tick: Nat) -> Nat:
  match tick:
    case 0n:
      Nat.add(t0, 1n)
    case 1n+0n:
      proof_time_tick1(t0, tick_dur)
    case 1n+1n+tp:
      Nat.add(t0, Nat.mul(1n+tp, tick_dur))

type MomStamp is Data:
  MStamp{height: Nat, ts: Nat, hash: Nat, prev_hash: Nat}

def ms_height(m: MomStamp) -> Nat:
  match m:
    case MStamp{h, _, _, _}:
      h

def ms_ts(m: MomStamp) -> Nat:
  match m:
    case MStamp{_, ts, _, _}:
      ts

def ms_hash(m: MomStamp) -> Nat:
  match m:
    case MStamp{_, _, h, _}:
      h

def ms_prev(m: MomStamp) -> Nat:
  match m:
    case MStamp{_, _, _, p}:
      p

def mstamp_eq(a: MomStamp, b: MomStamp) -> Bool:
  match a b:
    case MStamp{h1, t1, x1, p1} MStamp{h2, t2, x2, p2}:
      Bool.and(Nat.is_eq(h1, h2), Bool.and(Nat.is_eq(t1, t2), Bool.and(Nat.is_eq(x1, x2), Nat.is_eq(p1, p2))))

# Mutant hook #5: momentum-before-time-allows-equal
def before_time_cmp(m_ts: Nat, t: Nat) -> Bool:
  Nat.is_lt(m_ts, t)

def pick_higher_step(gt: Bool, m: MomStamp, c: MomStamp) -> Maybe<&2, MomStamp>:
  match gt:
    case True{}:
      Some{m}
    case False{}:
      Some{c}

def pick_higher_mom(m: MomStamp, cur: Maybe<&2, MomStamp>) -> Maybe<&2, MomStamp>:
  match m cur:
    case MStamp{hm, tm, xm, pm} None{}:
      Some{MStamp{hm, tm, xm, pm}}
    case MStamp{+hm, tm, xm, pm} Some{+c}:
      pick_higher_step(Nat.is_gt(hm, ms_height(c)), MStamp{hm, tm, xm, pm}, c)

def before_time_step(ok: Bool, m: MomStamp, best: Maybe<&2, MomStamp>) -> Maybe<&2, MomStamp>:
  match ok:
    case True{}:
      pick_higher_mom(m, best)
    case False{}:
      best

def get_momentum_before_time_go(ms: List<&2, MomStamp>, +t: Nat, best: Maybe<&2, MomStamp>) -> Maybe<&2, MomStamp>:
  match ms:
    case Nil{}:
      best
    case MStamp{h, +ts, x, p} <> rest:
      get_momentum_before_time_go(rest, t, before_time_step(before_time_cmp(ts, t), MStamp{h, ts, x, p}, best))

def get_momentum_before_time(ms: List<&2, MomStamp>, +t: Nat) -> Maybe<&2, MomStamp>:
  get_momentum_before_time_go(ms, t, None{})

def all_ge_time(ms: List<&2, MomStamp>, +t: Nat) -> Bool:
  match ms:
    case Nil{}:
      True{}
    case MStamp{_, ts, _, _} <> rest:
      Bool.and(Nat.is_le(t, ts), all_ge_time(rest, t))

# On-grid slot timestamp check (spec/04 §2.1 & §2.4)

# Mutant hook #15: off-grid-timestamp-accepted
def slot_on_grid_check(rem: Nat) -> Bool:
  Nat.is_eq(rem, 0n)

def nth_nat_opt(idx: Nat, xs: List<&2, Nat>) -> Maybe<&2, Nat>:
  match idx xs:
    case _ Nil{}:
      None{}
    case 0n x <> _:
      Some{x}
    case 1n+ip _ <> rest:
      nth_nat_opt(ip, rest)

def verify_slot_timestamp(
  +t0: Nat,
  +slot_dur: Nat,
  node_count: Nat,
  producers: List<&2, Nat>,
  +ts: Nat,
  producer: Nat
) -> Bool:
  ge_t0 = Nat.is_le(t0, ts)
  +off = Nat.sub(ts, t0)
  on_grid = slot_on_grid_check(Nat.mod(off, slot_dur))
  slot_idx = Nat.mod(Nat.div(off, slot_dur), node_count)
  prod_ok = maybe_nat_eq(nth_nat_opt(slot_idx, producers), Some{producer})
  Bool.and(ge_t0, Bool.and(on_grid, prod_ok))

# =============================================================================
# 5. PeriodPoints, CompoundPoints & Reorg Invalidation
# =============================================================================

type Point is Data:
  Pt{
    prev_hash: Nat,
    end_hash: Nat,
    exp_num: Nat,
    fact_num: Nat,
    weight_sum: Nat,
    num_present: Nat
  }

def pt_prev(p: Point) -> Nat:
  match p:
    case Pt{ph, _, _, _, _, _}:
      ph

def pt_end(p: Point) -> Nat:
  match p:
    case Pt{_, eh, _, _, _, _}:
      eh

def pt_exp(p: Point) -> Nat:
  match p:
    case Pt{_, _, e, _, _, _}:
      e

def pt_fact(p: Point) -> Nat:
  match p:
    case Pt{_, _, _, f, _, _}:
      f

def pt_weight_sum(p: Point) -> Nat:
  match p:
    case Pt{_, _, _, _, w, _}:
      w

def pt_num_present(p: Point) -> Nat:
  match p:
    case Pt{_, _, _, _, _, np}:
      np

def pt_eq(a: Point, b: Point) -> Bool:
  match a b:
    case Pt{p1, e1, ex1, f1, w1, n1} Pt{p2, e2, ex2, f2, w2, n2}:
      Bool.and(Nat.is_eq(p1, p2),
        Bool.and(Nat.is_eq(e1, e2),
          Bool.and(Nat.is_eq(ex1, ex2),
            Bool.and(Nat.is_eq(f1, f2),
              Bool.and(Nat.is_eq(w1, w2), Nat.is_eq(n1, n2))))))

def chain_contiguous_from(bs: List<&2, MomStamp>, prev_h: Nat) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case MStamp{_, _, h, ph} <> rest:
      Bool.and(Nat.is_eq(ph, prev_h), chain_contiguous_from(rest, h))

def chain_is_contiguous(bs: List<&2, MomStamp>) -> Bool:
  match bs:
    case Nil{}:
      True{}
    case MStamp{_, _, h, _} <> rest:
      chain_contiguous_from(rest, h)

def last_mom_hash(bs: List<&2, MomStamp>, fallback: Nat) -> Nat:
  match bs:
    case Nil{}:
      fallback
    case MStamp{_, _, h, _} <> Nil{}:
      h
    case _ <> b2 <> rest:
      last_mom_hash(b2 <> rest, fallback)

def build_period_point(+end_block_hash: Nat, bs: List<&2, MomStamp>, exp_num: Nat, weight: Nat) -> Point:
  match bs:
    case Nil{}:
      Pt{end_block_hash, end_block_hash, exp_num, 0n, weight, 1n}
    case MStamp{_, _, h, ph} <> +rest:
      eh = last_mom_hash(rest, h)
      Pt{ph, eh, exp_num, 1n+List.length(&2, MomStamp, rest), weight, 1n}

# CompoundPoint backwards LeftAppend combination
def compound_combine_step(ok: Bool, left: Point, right: Point) -> Maybe<&2, Point>:
  match ok:
    case False{}:
      None{}
    case True{}:
      match left right:
        case Pt{lph, _, lex, lf, lw, lnp} Pt{_, reh, rex, rf, rw, rnp}:
          Some{Pt{lph, reh, Nat.add(lex, rex), Nat.add(lf, rf), Nat.add(lw, rw), Nat.add(lnp, rnp)}}

def compound_combine(+left: Point, +right: Point) -> Maybe<&2, Point>:
  compound_combine_step(Nat.is_eq(pt_end(left), pt_prev(right)), left, right)

def compound_bind_r(ml: Maybe<&2, Point>, r: Point) -> Maybe<&2, Point>:
  match ml:
    case None{}:
      None{}
    case Some{l}:
      compound_combine(l, r)

def compound_bind_l(l: Point, mr: Maybe<&2, Point>) -> Maybe<&2, Point>:
  match mr:
    case None{}:
      None{}
    case Some{r}:
      compound_combine(l, r)

# Backwards walk over reversed-tick list [p_last, ..., p_first] (skipping None tail while empty)
def compound_fold_step(acc: Maybe<&2, Point>, p: Point) -> Maybe<&2, Point>:
  match acc:
    case None{}:
      Some{p}
    case Some{cur}:
      compound_combine(p, cur)

def compound_fold_backwards(rev_pts: List<&2, Maybe<&2, Point>>, acc: Maybe<&2, Point>) -> Maybe<&2, Point>:
  match rev_pts:
    case Nil{}:
      acc
    case None{} <> rest:
      compound_fold_backwards(rest, acc)
    case Some{p} <> rest:
      compound_fold_backwards(rest, compound_fold_step(acc, p))

# Mutant hook #9: compound-caches-unfinished-epoch
def should_cache_point(frontier_ts: Nat, end_ts: Nat) -> Bool:
  Nat.is_le(end_ts, frontier_ts)

type PointCacheEntry is Data:
  PCEnt{key: Nat, pt: Point}

def cache_put_if(en: Bool, cache: List<&2, PointCacheEntry>, k: Nat, pt: Point) -> List<&2, PointCacheEntry>:
  match en:
    case True{}:
      PCEnt{k, pt} <> cache
    case False{}:
      cache

def maybe_cache_point(frontier_ts: Nat, end_ts: Nat, cache: List<&2, PointCacheEntry>, k: Nat, pt: Point) -> List<&2, PointCacheEntry>:
  cache_put_if(should_cache_point(frontier_ts, end_ts), cache, k, pt)

# Mutant hook #10: compound-divides-by-288-when-partial
def compound_avg_weight(weight_sum: Nat, num_present: Nat, max_ticks: Nat) -> Nat:
  Nat.div(weight_sum, num_present)

# Mutant hook #11: reorg-keeps-stale-period-point
def db_end_hash_matches(db_end: Nat, canon_end: Nat) -> Bool:
  Nat.is_eq(db_end, canon_end)

def db_point_valid(finished: Bool, db_end: Nat, canon_end: Nat) -> Bool:
  Bool.and(finished, db_end_hash_matches(db_end, canon_end))

def resolve_point_step(valid: Bool, db_pt: Point, fresh_pt: Point) -> Point:
  match valid:
    case True{}:
      db_pt
    case False{}:
      fresh_pt

def resolve_cached_point(finished: Bool, +db_pt: Point, canon_end: Nat, fresh_pt: Point) -> Point:
  resolve_point_step(db_point_valid(finished, pt_end(db_pt), canon_end), db_pt, fresh_pt)

# =============================================================================
# 6. FinalityWatermark & Concrete End-to-End Verification Story
# =============================================================================

# Mutant hook #14: finality-watermark-ignored
def effective_max_reorg(max_reorg: Nat, frontier: Nat, finalized: Nat) -> Nat:
  nat_min(max_reorg, Nat.sub(frontier, finalized))

def story_bt_ok(res: Maybe<&2, MomStamp>) -> Bool:
  match res:
    case None{}:
      False{}
    case Some{m}:
      Nat.is_eq(ms_height(m), 1n)

def story_elections_index() -> Bool:
  # 1. DelegationIndex matches full scan across register, credit, delegate, redelegate, transfer, commit, revoke, rollback
  +s0 = run_ops([
    OpRegister{1n, 150n},
    OpRegister{2n, 150n},
    OpCreditZnn{10n, 40n},
    OpCreditZnn{20n, 25n},
    OpDelegate{10n, 1n},
    OpDelegate{20n, 2n},
    OpCommit{},
    OpDelegate{10n, 2n},
    OpTransferZnn{10n, 20n, 15n},
    OpRevoke{1n}
  ], empty_sys())
  +s_rb = apply_op(OpRollback{}, s0)
  idx_ok = Bool.and(
    Nat.is_eq(idx_get_weight(sys_idx(s0), 1n), 0n),
    Bool.and(
      Nat.is_eq(idx_get_weight(sys_idx(s0), 2n), 65n),
      Bool.and(
        Nat.is_eq(idx_get_weight(sys_idx(s_rb), 1n), 40n),
        Nat.is_eq(idx_get_weight(sys_idx(s_rb), 2n), 25n))))
  # 2. SortPDByWeight (Weight DESC, Name ASC) + SelectProducers groupB non-resort
  +sorted = sort_pd_by_weight([PD{3n, 50n}, PD{1n, 50n}, PD{2n, 100n}])
  sort_ok = Bool.and(
    pd_is_sorted(sorted),
    pd_before(PD{1n, 50n}, PD{3n, 50n}))
  +gb = select_build_groupB([PD{4n, 10n}], [PD{1n, 90n}])
  gb_ok = pd_eq(nth_pd(0n, gb, PD{0n, 0n}), PD{4n, 10n})
  # 3. ProofTime, BeforeTime (strict <), on-grid slot timestamp
  pt_ok = Bool.and(
    Nat.is_eq(gen_proof_time(100n, 300n, 1n), 101n),
    Nat.is_eq(gen_proof_time(100n, 300n, 3n), 700n))
  bt_ok = story_bt_ok(get_momentum_before_time([MStamp{1n, 100n, 11n, 0n}, MStamp{2n, 110n, 22n, 11n}], 110n))
  slot_ok = Bool.and(
    verify_slot_timestamp(100n, 10n, 2n, [1n, 2n], 110n, 2n),
    Bool.not(verify_slot_timestamp(100n, 10n, 2n, [1n, 2n], 115n, 2n)))
  # 4. CompoundPoints: unfinished not cached, trunc avg over numPresent, reorg invalidation
  cp_ok = Bool.and(
    Bool.not(should_cache_point(200n, 300n)),
    Bool.and(
      Nat.is_eq(compound_avg_weight(100n, 2n, 288n), 50n),
      Bool.not(db_point_valid(True{}, 99n, 100n))))
  # 5. FinalityWatermark clamping
  fin_ok = Bool.and(
    Nat.is_eq(effective_max_reorg(30n, 50n, 45n), 5n),
    Nat.is_eq(effective_max_reorg(30n, 50n, 50n), 0n))
  Bool.and(idx_ok, Bool.and(sort_ok, Bool.and(gb_ok, Bool.and(pt_ok, Bool.and(bt_ok, Bool.and(slot_ok, Bool.and(cp_ok, fin_ok)))))))

# =============================================================================
# 7. Flat Mutation Predicate (for arbitrary-sequence rollback verification)
# =============================================================================

def is_flat_op(op: ChainOp) -> Bool:
  match op:
    case OpRegister{_, _}:
      True{}
    case OpRevoke{_}:
      True{}
    case OpDelegate{_, _}:
      True{}
    case OpUndelegate{_}:
      True{}
    case OpCreditZnn{_, _}:
      True{}
    case OpTransferZnn{_, _, _}:
      True{}
    case OpCommit{}:
      False{}
    case OpRollback{}:
      False{}

def is_flat_muts(ops: List<&2, ChainOp>) -> Bool:
  match ops:
    case Nil{}:
      True{}
    case op <> rest:
      Bool.and(is_flat_op(op), is_flat_muts(rest))
