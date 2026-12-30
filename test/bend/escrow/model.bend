import Base
import ../common/arith.bend as Arith

# Phase 5A formal model (`escrow` — spec/09 §3.6 #1, spec/06 §2 & §6, spec/07 §3 & §4, spec/05 §4):
#   1. HTLC: 3-state proxy unlock (absent -> allowed, Deny -> False, Allow -> True),
#      hash-type/digest/expiry creation validation, post-DP <= 255B preimage send gate,
#      strict non-overlapping windows (now < expiry vs now >= expiry), pay-once & maker-only reclaim.
#   2. PTLC: ED25519 (0), BIP340 (1), Secp256k1Point (2) locks; secp256k1 forbidden as reclaim lock
#      and requires payable non-zero destination; Unlock vs ProxyUnlock payable destination & binding;
#      Reclaim vs ReclaimWithSignature; exact ErrInvalidPointScalar vs ErrInvalidPointSignature rules.
#   3. Stake: 1..12 month period bounds, weighted amount ((9 + months) * amount) / 10,
#      pre-DP zero-amount overwrite vs post-DP ErrStakeAlreadyRevoked, claim-once value safety.
#   4. Plasma.Fuse / CancelFuse: min amount & quantum step validation, [0x01] fusion & [0x02]
#      beneficiary total conservation, delete-on-zero [0x02] semantics, reclaim-once & expiry height.
#   5. VM Rollback + Refund Wrapper: Save/Reset rollback on contract or descendant failure
#      preserving state identically and refunding sent_amount with global vault conservation.
# Zero @unsafe, zero ?TODO, zero mutual recursion, strict left-to-right structural termination.

# =============================================================================
# 1. Shared Helpers & Error / Result Types
# =============================================================================

def bool_eq(a: Bool, b: Bool) -> Bool:
  match a b:
    case True{} True{}:
      True{}
    case False{} False{}:
      True{}
    case _ _:
      False{}

def pick_nat(hit: Bool, v: Nat, fallback: Nat) -> Nat:
  match hit:
    case True{}:
      v
    case False{}:
      fallback

def pick_bool(hit: Bool, v: Bool, fallback: Bool) -> Bool:
  match hit:
    case True{}:
      v
    case False{}:
      fallback

type EscrowErr is Data:
  EErrNone{}
  EErrInvalidHashType{}
  EErrInvalidHashDigest{}
  EErrInvalidTokenOrAmount{}
  EErrInvalidExpirationTime{}
  EErrDataNonExistent{}
  EErrNotUnique{}
  EErrPermissionDenied{}
  EErrExpired{}
  EErrReclaimNotDue{}
  EErrRevokeNotDue{}
  EErrInvalidPreimage{}
  EErrInvalidPointType{}
  EErrInvalidPointLock{}
  EErrInvalidDestination{}
  EErrInvalidPointSignature{}
  EErrInvalidPointScalar{}
  EErrReclaimSignatureRequired{}
  EErrNoReclaimLock{}
  EErrInvalidStakingPeriod{}
  EErrStakeAlreadyRevoked{}
  EErrDescendantFailed{}
  EErrMaxDescendantDepth{}

def escrow_err_eq(a: EscrowErr, b: EscrowErr) -> Bool:
  match a b:
    case EErrNone{} EErrNone{}:
      True{}
    case EErrInvalidHashType{} EErrInvalidHashType{}:
      True{}
    case EErrInvalidHashDigest{} EErrInvalidHashDigest{}:
      True{}
    case EErrInvalidTokenOrAmount{} EErrInvalidTokenOrAmount{}:
      True{}
    case EErrInvalidExpirationTime{} EErrInvalidExpirationTime{}:
      True{}
    case EErrDataNonExistent{} EErrDataNonExistent{}:
      True{}
    case EErrNotUnique{} EErrNotUnique{}:
      True{}
    case EErrPermissionDenied{} EErrPermissionDenied{}:
      True{}
    case EErrExpired{} EErrExpired{}:
      True{}
    case EErrReclaimNotDue{} EErrReclaimNotDue{}:
      True{}
    case EErrRevokeNotDue{} EErrRevokeNotDue{}:
      True{}
    case EErrInvalidPreimage{} EErrInvalidPreimage{}:
      True{}
    case EErrInvalidPointType{} EErrInvalidPointType{}:
      True{}
    case EErrInvalidPointLock{} EErrInvalidPointLock{}:
      True{}
    case EErrInvalidDestination{} EErrInvalidDestination{}:
      True{}
    case EErrInvalidPointSignature{} EErrInvalidPointSignature{}:
      True{}
    case EErrInvalidPointScalar{} EErrInvalidPointScalar{}:
      True{}
    case EErrReclaimSignatureRequired{} EErrReclaimSignatureRequired{}:
      True{}
    case EErrNoReclaimLock{} EErrNoReclaimLock{}:
      True{}
    case EErrInvalidStakingPeriod{} EErrInvalidStakingPeriod{}:
      True{}
    case EErrStakeAlreadyRevoked{} EErrStakeAlreadyRevoked{}:
      True{}
    case EErrDescendantFailed{} EErrDescendantFailed{}:
      True{}
    case EErrMaxDescendantDepth{} EErrMaxDescendantDepth{}:
      True{}
    case _ _:
      False{}

# =============================================================================
# 2. Core State Records (HTLC, PTLC, Stake, Plasma)
# =============================================================================

type HtlcEntry is Data:
  HtlcRec{
    id: Nat,
    maker: Nat,
    taker: Nat,
    amount: Nat,
    expiry: Nat,
    hash_type: Nat,
    key_max_size: Nat,
    hash_lock: Nat
  }

type ProxyRec is Data:
  PxyRec{addr: Nat, allowed: Bool}

type PtlcEntry is Data:
  PtlcRec{
    id: Nat,
    maker: Nat,
    amount: Nat,
    expiry: Nat,
    point_type: Nat,
    point_lock: Nat,
    destination: Nat,
    has_reclaim_lock: Bool,
    reclaim_pt: Nat,
    reclaim_lock: Nat
  }

type StakeEntry is Data:
  StkRec{
    id: Nat,
    owner: Nat,
    amount: Nat,
    weighted_amount: Nat,
    start_time: Nat,
    revoke_time: Nat,
    expiry: Nat
  }

type FusionEntry is Data:
  FusRec{
    id: Nat,
    owner: Nat,
    amount: Nat,
    expiry_h: Nat,
    beneficiary: Nat
  }

type BenTotal is Data:
  BenRec{beneficiary: Nat, total: Nat}

type EscrowState is Data:
  EState{
    htlc_vault: Nat,
    htlcs: List<&2, HtlcEntry>,
    proxies: List<&2, ProxyRec>,
    ptlc_vault: Nat,
    ptlcs: List<&2, PtlcEntry>,
    stake_vault: Nat,
    stakes: List<&2, StakeEntry>,
    plasma_vault: Nat,
    fusions: List<&2, FusionEntry>,
    ben_totals: List<&2, BenTotal>
  }

type EscrowRes is Data:
  EscOk{recipient: Nat, payout: Nat, state: EscrowState}
  EscErr{err: EscrowErr, state: EscrowState}

type VmExecRes is Data:
  VmRes{
    ok: Bool,
    err: EscrowErr,
    recipient: Nat,
    payout: Nat,
    refund: Nat,
    state: EscrowState
  }

type VmBatchRes is Data:
  VmBatch{
    state: EscrowState,
    total_in: Nat,
    total_paid: Nat,
    total_refunded: Nat
  }

type EscrowStep is Data:
  StepHtlcCreate{
    id: Nat, maker: Nat, taker: Nat, amount: Nat, now: Nat, expiry: Nat,
    hash_type: Nat, lock_len: Nat, key_max_size: Nat, hash_lock: Nat
  }
  StepHtlcUnlock{
    dp_active: Bool, sender: Nat, id: Nat, now: Nat, preimage_len: Nat, preimage_hash: Nat
  }
  StepHtlcReclaim{sender: Nat, id: Nat, now: Nat}
  StepHtlcSetProxy{sender: Nat, allow: Bool}
  StepPtlcCreate{
    id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
    pt: Nat, lock_len: Nat, point_lock: Nat, dest: Nat, dest_is_user: Bool,
    has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
  }
  StepPtlcUnlock{
    is_proxy: Bool, sender: Nat, id: Nat, dest: Nat, dest_is_user: Bool,
    now: Nat, sig_len: Nat, witness_ok: Bool
  }
  StepPtlcReclaim{
    with_sig: Bool, sender: Nat, id: Nat, now: Nat, sig_len: Nat, sig_ok: Bool
  }
  StepStakeCreate{
    id: Nat, owner: Nat, amount: Nat, min_stake: Nat, months: Nat, unit_secs: Nat, now: Nat
  }
  StepStakeCancel{dp_active: Bool, sender: Nat, id: Nat, now: Nat}
  StepPlasmaFuse{
    id: Nat, owner: Nat, beneficiary: Nat, amount: Nat,
    min_fuse: Nat, step_unit: Nat, frontier_h: Nat, lock_blocks: Nat
  }
  StepPlasmaCancel{sender: Nat, id: Nat, frontier_h: Nat}

def empty_escrow() -> EscrowState:
  EState{0n, Nil{}, Nil{}, 0n, Nil{}, 0n, Nil{}, 0n, Nil{}, Nil{}}

# Result projections
def esc_state(r: EscrowRes) -> EscrowState:
  match r:
    case EscOk{_, _, st}:
      st
    case EscErr{_, st}:
      st

def esc_payout(r: EscrowRes) -> Nat:
  match r:
    case EscOk{_, p, _}:
      p
    case EscErr{_, _}:
      0n

def esc_recipient(r: EscrowRes) -> Nat:
  match r:
    case EscOk{rcp, _, _}:
      rcp
    case EscErr{_, _}:
      0n

def esc_is_ok(r: EscrowRes) -> Bool:
  match r:
    case EscOk{_, _, _}:
      True{}
    case EscErr{_, _}:
      False{}

def esc_err(r: EscrowRes) -> EscrowErr:
  match r:
    case EscOk{_, _, _}:
      EErrNone{}
    case EscErr{e, _}:
      e

def vm_ok(r: VmExecRes) -> Bool:
  match r:
    case VmRes{ok, _, _, _, _, _}:
      ok

def vm_err(r: VmExecRes) -> EscrowErr:
  match r:
    case VmRes{_, e, _, _, _, _}:
      e

def vm_recipient(r: VmExecRes) -> Nat:
  match r:
    case VmRes{_, _, rcp, _, _, _}:
      rcp

def vm_payout(r: VmExecRes) -> Nat:
  match r:
    case VmRes{_, _, _, p, _, _}:
      p

def vm_refund(r: VmExecRes) -> Nat:
  match r:
    case VmRes{_, _, _, _, rf, _}:
      rf

def vm_state(r: VmExecRes) -> EscrowState:
  match r:
    case VmRes{_, _, _, _, _, st}:
      st

def vmb_state(b: VmBatchRes) -> EscrowState:
  match b:
    case VmBatch{st, _, _, _}:
      st

def vmb_in(b: VmBatchRes) -> Nat:
  match b:
    case VmBatch{_, i, _, _}:
      i

def vmb_paid(b: VmBatchRes) -> Nat:
  match b:
    case VmBatch{_, _, p, _}:
      p

def vmb_refunded(b: VmBatchRes) -> Nat:
  match b:
    case VmBatch{_, _, _, rf}:
      rf

# State projections
def st_htlc_vault(st: EscrowState) -> Nat:
  match st:
    case EState{hv, _, _, _, _, _, _, _, _, _}:
      hv

def st_htlcs(st: EscrowState) -> List<&2, HtlcEntry>:
  match st:
    case EState{_, hs, _, _, _, _, _, _, _, _}:
      hs

def st_proxies(st: EscrowState) -> List<&2, ProxyRec>:
  match st:
    case EState{_, _, ps, _, _, _, _, _, _, _}:
      ps

def st_ptlc_vault(st: EscrowState) -> Nat:
  match st:
    case EState{_, _, _, pv, _, _, _, _, _, _}:
      pv

def st_ptlcs(st: EscrowState) -> List<&2, PtlcEntry>:
  match st:
    case EState{_, _, _, _, ps, _, _, _, _, _}:
      ps

def st_stake_vault(st: EscrowState) -> Nat:
  match st:
    case EState{_, _, _, _, _, sv, _, _, _, _}:
      sv

def st_stakes(st: EscrowState) -> List<&2, StakeEntry>:
  match st:
    case EState{_, _, _, _, _, _, ss, _, _, _}:
      ss

def st_plasma_vault(st: EscrowState) -> Nat:
  match st:
    case EState{_, _, _, _, _, _, _, pv, _, _}:
      pv

def st_fusions(st: EscrowState) -> List<&2, FusionEntry>:
  match st:
    case EState{_, _, _, _, _, _, _, _, fs, _}:
      fs

def st_ben_totals(st: EscrowState) -> List<&2, BenTotal>:
  match st:
    case EState{_, _, _, _, _, _, _, _, _, bs}:
      bs

# =============================================================================
# 3. Sums, Lookups, First-Match Updates & No-Duplicate Predicates
# =============================================================================

# --- HTLC collections ---

def sum_htlcs(xs: List<&2, HtlcEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case HtlcRec{_, _, _, amt, _, _, _, _} <> rest:
      Nat.add(amt, sum_htlcs(rest))

def pick_maybe_htlc(hit: Bool, e: HtlcEntry, fb: Maybe<&2, HtlcEntry>) -> Maybe<&2, HtlcEntry>:
  match hit:
    case True{}:
      Some{e}
    case False{}:
      fb

def htlcs_find(xs: List<&2, HtlcEntry>, +id: Nat) -> Maybe<&2, HtlcEntry>:
  match xs:
    case Nil{}:
      None{}
    case HtlcRec{+eid, mk, tk, amt, exp, ht, kms, hl} <> rest:
      pick_maybe_htlc(Nat.is_eq(eid, id), HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, htlcs_find(rest, id))

def htlcs_has(xs: List<&2, HtlcEntry>, +id: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case HtlcRec{eid, _, _, _, _, _, _, _} <> rest:
      pick_bool(Nat.is_eq(eid, id), True{}, htlcs_has(rest, id))

def htlcs_no_dup(xs: List<&2, HtlcEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case HtlcRec{eid, _, _, _, _, _, _, _} <> +rest:
      Bool.and(Bool.not(htlcs_has(rest, eid)), htlcs_no_dup(rest))

def htlcs_del_step(hit: Bool, e: HtlcEntry, rest: List<&2, HtlcEntry>, rec: List<&2, HtlcEntry>) -> List<&2, HtlcEntry>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rec

def htlcs_delete(xs: List<&2, HtlcEntry>, +id: Nat) -> List<&2, HtlcEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case HtlcRec{+eid, mk, tk, amt, exp, ht, kms, hl} <> +rest:
      htlcs_del_step(Nat.is_eq(eid, id), HtlcRec{eid, mk, tk, amt, exp, ht, kms, hl}, rest, htlcs_delete(rest, id))

# Mutation hook #4 (htlc-proxy-default-denied)
def htlc_proxy_default() -> Bool:
  True{}

def proxies_allowed(xs: List<&2, ProxyRec>, +addr: Nat) -> Bool:
  match xs:
    case Nil{}:
      htlc_proxy_default()
    case PxyRec{ea, al} <> rest:
      pick_bool(Nat.is_eq(ea, addr), al, proxies_allowed(rest, addr))

def proxies_set_step(hit: Bool, ea: Nat, old_al: Bool, new_al: Bool, rest: List<&2, ProxyRec>, rec: List<&2, ProxyRec>) -> List<&2, ProxyRec>:
  match hit:
    case True{}:
      PxyRec{ea, new_al} <> rest
    case False{}:
      PxyRec{ea, old_al} <> rec

def proxies_set(xs: List<&2, ProxyRec>, +addr: Nat, +allow: Bool) -> List<&2, ProxyRec>:
  match xs:
    case Nil{}:
      [PxyRec{addr, allow}]
    case PxyRec{+ea, old_al} <> +rest:
      proxies_set_step(Nat.is_eq(ea, addr), ea, old_al, allow, rest, proxies_set(rest, addr, allow))

# --- PTLC collections ---

def sum_ptlcs(xs: List<&2, PtlcEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case PtlcRec{_, _, amt, _, _, _, _, _, _, _} <> rest:
      Nat.add(amt, sum_ptlcs(rest))

def pick_maybe_ptlc(hit: Bool, e: PtlcEntry, fb: Maybe<&2, PtlcEntry>) -> Maybe<&2, PtlcEntry>:
  match hit:
    case True{}:
      Some{e}
    case False{}:
      fb

def ptlcs_find(xs: List<&2, PtlcEntry>, +id: Nat) -> Maybe<&2, PtlcEntry>:
  match xs:
    case Nil{}:
      None{}
    case PtlcRec{+eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl} <> rest:
      pick_maybe_ptlc(Nat.is_eq(eid, id), PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, ptlcs_find(rest, id))

def ptlcs_has(xs: List<&2, PtlcEntry>, +id: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case PtlcRec{eid, _, _, _, _, _, _, _, _, _} <> rest:
      pick_bool(Nat.is_eq(eid, id), True{}, ptlcs_has(rest, id))

def ptlcs_no_dup(xs: List<&2, PtlcEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case PtlcRec{eid, _, _, _, _, _, _, _, _, _} <> +rest:
      Bool.and(Bool.not(ptlcs_has(rest, eid)), ptlcs_no_dup(rest))

def ptlcs_del_step(hit: Bool, e: PtlcEntry, rest: List<&2, PtlcEntry>, rec: List<&2, PtlcEntry>) -> List<&2, PtlcEntry>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rec

def ptlcs_delete(xs: List<&2, PtlcEntry>, +id: Nat) -> List<&2, PtlcEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case PtlcRec{+eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl} <> +rest:
      ptlcs_del_step(Nat.is_eq(eid, id), PtlcRec{eid, mk, amt, exp, pt, pl, dst, hrl, rpt, rpl}, rest, ptlcs_delete(rest, id))

# --- Stake collections ---

def sum_stakes(xs: List<&2, StakeEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case StkRec{_, _, amt, _, _, _, _} <> rest:
      Nat.add(amt, sum_stakes(rest))

def pick_maybe_stake(hit: Bool, e: StakeEntry, fb: Maybe<&2, StakeEntry>) -> Maybe<&2, StakeEntry>:
  match hit:
    case True{}:
      Some{e}
    case False{}:
      fb

def stakes_find_by_id(xs: List<&2, StakeEntry>, +id: Nat) -> Maybe<&2, StakeEntry>:
  match xs:
    case Nil{}:
      None{}
    case StkRec{+eid, ow, amt, wa, stt, rvt, exp} <> rest:
      pick_maybe_stake(Nat.is_eq(eid, id), StkRec{eid, ow, amt, wa, stt, rvt, exp}, stakes_find_by_id(rest, id))

def stakes_find(xs: List<&2, StakeEntry>, +owner: Nat, +id: Nat) -> Maybe<&2, StakeEntry>:
  match xs:
    case Nil{}:
      None{}
    case StkRec{+eid, +ow, amt, wa, stt, rvt, exp} <> rest:
      hit = Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id))
      pick_maybe_stake(hit, StkRec{eid, ow, amt, wa, stt, rvt, exp}, stakes_find(rest, owner, id))

def stakes_has_id(xs: List<&2, StakeEntry>, +id: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case StkRec{eid, _, _, _, _, _, _} <> rest:
      pick_bool(Nat.is_eq(eid, id), True{}, stakes_has_id(rest, id))

def stakes_no_dup(xs: List<&2, StakeEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case StkRec{eid, _, _, _, _, _, _} <> +rest:
      Bool.and(Bool.not(stakes_has_id(rest, eid)), stakes_no_dup(rest))

# Mutation hook #14 (stake-cancel-keeps-amount-nonzero)
def stake_cancel_new_amount(old_amt: Nat) -> Nat:
  0n

def stakes_revoke_step(
  hit: Bool,
  eid: Nat,
  ow: Nat,
  amt: Nat,
  wa: Nat,
  stt: Nat,
  rvt: Nat,
  exp: Nat,
  new_rvt: Nat,
  rest: List<&2, StakeEntry>,
  rec: List<&2, StakeEntry>
) -> List<&2, StakeEntry>:
  match hit:
    case True{}:
      StkRec{eid, ow, stake_cancel_new_amount(amt), wa, stt, new_rvt, exp} <> rest
    case False{}:
      StkRec{eid, ow, amt, wa, stt, rvt, exp} <> rec

def stakes_revoke(xs: List<&2, StakeEntry>, +owner: Nat, +id: Nat, +new_rvt: Nat) -> List<&2, StakeEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case StkRec{+eid, +ow, amt, wa, stt, rvt, exp} <> +rest:
      hit = Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id))
      stakes_revoke_step(hit, eid, ow, amt, wa, stt, rvt, exp, new_rvt, rest, stakes_revoke(rest, owner, id, new_rvt))

# --- Plasma Fusion & Beneficiary Totals collections ---

def sum_fusions(xs: List<&2, FusionEntry>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case FusRec{_, _, amt, _, _} <> rest:
      Nat.add(amt, sum_fusions(rest))

def sum_fusions_for(xs: List<&2, FusionEntry>, +ben: Nat) -> Nat:
  match xs:
    case Nil{}:
      0n
    case FusRec{_, _, amt, _, eb} <> rest:
      Nat.add(pick_nat(Nat.is_eq(eb, ben), amt, 0n), sum_fusions_for(rest, ben))

def pick_maybe_fusion(hit: Bool, e: FusionEntry, fb: Maybe<&2, FusionEntry>) -> Maybe<&2, FusionEntry>:
  match hit:
    case True{}:
      Some{e}
    case False{}:
      fb

def fusions_find_by_id(xs: List<&2, FusionEntry>, +id: Nat) -> Maybe<&2, FusionEntry>:
  match xs:
    case Nil{}:
      None{}
    case FusRec{+eid, ow, amt, eh, ben} <> rest:
      pick_maybe_fusion(Nat.is_eq(eid, id), FusRec{eid, ow, amt, eh, ben}, fusions_find_by_id(rest, id))

def fusions_find(xs: List<&2, FusionEntry>, +owner: Nat, +id: Nat) -> Maybe<&2, FusionEntry>:
  match xs:
    case Nil{}:
      None{}
    case FusRec{+eid, +ow, amt, eh, ben} <> rest:
      hit = Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id))
      pick_maybe_fusion(hit, FusRec{eid, ow, amt, eh, ben}, fusions_find(rest, owner, id))

def fusions_has_id(xs: List<&2, FusionEntry>, +id: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case FusRec{eid, _, _, _, _} <> rest:
      pick_bool(Nat.is_eq(eid, id), True{}, fusions_has_id(rest, id))

def fusions_no_dup(xs: List<&2, FusionEntry>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case FusRec{eid, _, _, _, _} <> +rest:
      Bool.and(Bool.not(fusions_has_id(rest, eid)), fusions_no_dup(rest))

def fusions_del_step(hit: Bool, e: FusionEntry, rest: List<&2, FusionEntry>, rec: List<&2, FusionEntry>) -> List<&2, FusionEntry>:
  match hit:
    case True{}:
      rest
    case False{}:
      e <> rec

def fusions_delete(xs: List<&2, FusionEntry>, +owner: Nat, +id: Nat) -> List<&2, FusionEntry>:
  match xs:
    case Nil{}:
      Nil{}
    case FusRec{+eid, +ow, amt, eh, ben} <> +rest:
      hit = Bool.and(Nat.is_eq(ow, owner), Nat.is_eq(eid, id))
      fusions_del_step(hit, FusRec{eid, ow, amt, eh, ben}, rest, fusions_delete(rest, owner, id))

# Beneficiary [0x02] totals
def sum_ben_totals(xs: List<&2, BenTotal>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case BenRec{_, t} <> rest:
      Nat.add(t, sum_ben_totals(rest))

def ben_get(xs: List<&2, BenTotal>, +ben: Nat) -> Nat:
  match xs:
    case Nil{}:
      0n
    case BenRec{eb, t} <> rest:
      pick_nat(Nat.is_eq(eb, ben), t, ben_get(rest, ben))

def ben_key_present(xs: List<&2, BenTotal>, +ben: Nat) -> Bool:
  match xs:
    case Nil{}:
      False{}
    case BenRec{eb, _} <> rest:
      pick_bool(Nat.is_eq(eb, ben), True{}, ben_key_present(rest, ben))

def ben_no_dup(xs: List<&2, BenTotal>) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case BenRec{eb, _} <> +rest:
      Bool.and(Bool.not(ben_key_present(rest, eb)), ben_no_dup(rest))

def ben_add_step(hit: Bool, eb: Nat, et: Nat, amt: Nat, rest: List<&2, BenTotal>, rec: List<&2, BenTotal>) -> List<&2, BenTotal>:
  match hit:
    case True{}:
      BenRec{eb, Nat.add(et, amt)} <> rest
    case False{}:
      BenRec{eb, et} <> rec

def ben_add_pos(xs: List<&2, BenTotal>, +ben: Nat, +amt: Nat) -> List<&2, BenTotal>:
  match xs:
    case Nil{}:
      [BenRec{ben, amt}]
    case BenRec{+eb, et} <> +rest:
      ben_add_step(Nat.is_eq(eb, ben), eb, et, amt, rest, ben_add_pos(rest, ben, amt))

def ben_add(xs: List<&2, BenTotal>, ben: Nat, amt: Nat) -> List<&2, BenTotal>:
  match amt:
    case 0n:
      xs
    case 1n+ap:
      ben_add_pos(xs, ben, 1n+ap)

# Mutation hook #16 (plasma-cancel-keeps-zero-beneficiary)
def ben_delete_on_zero() -> Bool:
  True{}

def ben_sub_keep_or_del(is_zero: Bool, del_zero: Bool, eb: Nat, rem: Nat, rest: List<&2, BenTotal>) -> List<&2, BenTotal>:
  match is_zero del_zero:
    case True{} True{}:
      rest
    case _ _:
      BenRec{eb, rem} <> rest

def ben_sub_step(hit: Bool, eb: Nat, et: Nat, amt: Nat, rest: List<&2, BenTotal>, rec: List<&2, BenTotal>) -> List<&2, BenTotal>:
  match hit:
    case True{}:
      +rem = Nat.sub(et, amt)
      ben_sub_keep_or_del(Nat.is_eq(rem, 0n), ben_delete_on_zero(), eb, rem, rest)
    case False{}:
      BenRec{eb, et} <> rec

def ben_sub_del(xs: List<&2, BenTotal>, +ben: Nat, +amt: Nat) -> List<&2, BenTotal>:
  match xs:
    case Nil{}:
      Nil{}
    case BenRec{+eb, et} <> +rest:
      ben_sub_step(Nat.is_eq(eb, ben), eb, et, amt, rest, ben_sub_del(rest, ben, amt))

# Total locked value & vault consistency invariants
def total_locked_entries(st: EscrowState) -> Nat:
  match st:
    case EState{_, hs, _, _, ps, _, ss, _, fs, _}:
      Nat.add(sum_htlcs(hs), Nat.add(sum_ptlcs(ps), Nat.add(sum_stakes(ss), sum_fusions(fs))))

def total_vault_balances(st: EscrowState) -> Nat:
  match st:
    case EState{hv, _, _, pv, _, sv, _, plv, _, _}:
      Nat.add(hv, Nat.add(pv, Nat.add(sv, plv)))

def vaults_match_entries(st: EscrowState) -> Bool:
  match st:
    case EState{hv, hs, _, pv, ps, sv, ss, plv, fs, _}:
      Bool.and(Nat.is_eq(hv, sum_htlcs(hs)),
        Bool.and(Nat.is_eq(pv, sum_ptlcs(ps)),
          Bool.and(Nat.is_eq(sv, sum_stakes(ss)),
            Nat.is_eq(plv, sum_fusions(fs)))))

# =============================================================================
# 4. Subsystem A — HTLC (spec/07 §3)
# =============================================================================

# Mutation hook #1 (htlc-unlock-allows-at-expiry)
def htlc_unlock_window(now: Nat, expiry: Nat) -> Bool:
  Nat.is_lt(now, expiry)

def htlc_reclaim_window(now: Nat, expiry: Nat) -> Bool:
  Nat.is_le(expiry, now)

# Mutation hook #2 (htlc-unlock-keeps-entry)
def htlc_unlock_should_delete() -> Bool:
  True{}

# Mutation hook #3 (htlc-unlock-pays-sender)
def htlc_unlock_recipient(sender: Nat, taker: Nat) -> Nat:
  taker

# Mutation hook #5 (htlc-skips-post-dp-255-gate)
def htlc_post_dp_len_ok(dp_active: Bool, plen: Nat) -> Bool:
  Bool.or(Bool.not(dp_active), Nat.is_le(plen, 255n))

# Mutation hook #6 (htlc-reclaim-ignores-maker)
def htlc_reclaim_maker_ok(sender: Nat, maker: Nat) -> Bool:
  Nat.is_eq(sender, maker)

# Mutation hook #7 (htlc-skips-hashlock-check)
def htlc_hash_matches(preimage_hash: Nat, hash_lock: Nat) -> Bool:
  Nat.is_eq(preimage_hash, hash_lock)

def htlc_unlock_send_ok(dp_active: Bool, amount: Nat, preimage_len: Nat) -> Bool:
  Bool.and(Nat.is_eq(amount, 0n), htlc_post_dp_len_ok(dp_active, preimage_len))

def htlc_hash_type_ok(ht: Nat) -> Bool:
  Nat.is_le(ht, 1n)

def htlc_create_step5(
  fresh: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, taker: Nat, +amount: Nat, expiry: Nat, hash_type: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  match fresh st:
    case False{} s:
      EscErr{EErrNotUnique{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      e = {HtlcRec{id, maker, taker, amount, expiry, hash_type, key_max_size, hash_lock} : HtlcEntry}
      EscOk{0n, 0n, EState{Nat.add(hv, amount), e <> hs, pxy, pv, ps, sv, ss, plv, fs, bs}}

def htlc_create_step4(
  exp_ok: Bool,
  st: EscrowState,
  +id: Nat, maker: Nat, taker: Nat, amount: Nat, expiry: Nat, hash_type: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  match exp_ok:
    case False{}:
      EscErr{EErrInvalidExpirationTime{}, st}
    case True{}:
      match st:
        case EState{hv, +hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
          htlc_create_step5(Bool.not(htlcs_has(hs, id)), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            id, maker, taker, amount, expiry, hash_type, key_max_size, hash_lock)

def htlc_create_step3(
  amt_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, taker: Nat, amount: Nat, now: Nat, +expiry: Nat, hash_type: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  match amt_ok:
    case False{}:
      EscErr{EErrInvalidTokenOrAmount{}, st}
    case True{}:
      htlc_create_step4(Nat.is_lt(now, expiry), st, id, maker, taker, amount, expiry, hash_type, key_max_size, hash_lock)

def htlc_create_step2(
  len_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, taker: Nat, +amount: Nat, now: Nat, expiry: Nat, hash_type: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  match len_ok:
    case False{}:
      EscErr{EErrInvalidHashDigest{}, st}
    case True{}:
      htlc_create_step3(Nat.is_gt(amount, 0n), st, id, maker, taker, amount, now, expiry, hash_type, key_max_size, hash_lock)

def htlc_create_step1(
  ht_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, taker: Nat, amount: Nat, now: Nat, expiry: Nat, hash_type: Nat, lock_len: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  match ht_ok:
    case False{}:
      EscErr{EErrInvalidHashType{}, st}
    case True{}:
      htlc_create_step2(Nat.is_eq(lock_len, 32n), st, id, maker, taker, amount, now, expiry, hash_type, key_max_size, hash_lock)

def htlc_create(
  st: EscrowState,
  id: Nat, maker: Nat, taker: Nat, amount: Nat, now: Nat, expiry: Nat,
  +hash_type: Nat, lock_len: Nat, key_max_size: Nat, hash_lock: Nat
) -> EscrowRes:
  htlc_create_step1(htlc_hash_type_ok(hash_type), st, id, maker, taker, amount, now, expiry, hash_type, lock_len, key_max_size, hash_lock)

def htlc_unlock_apply_del(
  should_del: Bool,
  hv: Nat,
  hs: List<&2, HtlcEntry>,
  pxy: List<&2, ProxyRec>,
  pv: Nat, ps: List<&2, PtlcEntry>,
  sv: Nat, ss: List<&2, StakeEntry>,
  plv: Nat, fs: List<&2, FusionEntry>, bs: List<&2, BenTotal>,
  id: Nat,
  rcp: Nat,
  +amt: Nat
) -> EscrowRes:
  match should_del:
    case True{}:
      EscOk{rcp, amt, EState{Nat.sub(hv, amt), htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs}}
    case False{}:
      EscOk{rcp, amt, EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}}

def htlc_unlock_step5(
  hash_ok: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  taker: Nat,
  amt: Nat
) -> EscrowRes:
  match hash_ok st:
    case False{} s:
      EscErr{EErrInvalidPreimage{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      htlc_unlock_apply_del(htlc_unlock_should_delete(), hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs,
        id, htlc_unlock_recipient(sender, taker), amt)

def htlc_unlock_step4(
  size_ok: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  taker: Nat,
  amt: Nat,
  preimage_hash: Nat,
  hash_lock: Nat
) -> EscrowRes:
  match size_ok:
    case False{}:
      EscErr{EErrInvalidPreimage{}, st}
    case True{}:
      htlc_unlock_step5(htlc_hash_matches(preimage_hash, hash_lock), st, sender, id, taker, amt)

def htlc_unlock_step3(
  win_ok: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  taker: Nat,
  amt: Nat,
  key_max_size: Nat,
  hash_lock: Nat,
  preimage_len: Nat,
  preimage_hash: Nat
) -> EscrowRes:
  match win_ok:
    case False{}:
      EscErr{EErrExpired{}, st}
    case True{}:
      htlc_unlock_step4(Nat.is_le(preimage_len, key_max_size), st, sender, id, taker, amt, preimage_hash, hash_lock)

def htlc_unlock_step2(
  proxy_ok: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  taker: Nat,
  amt: Nat,
  expiry: Nat,
  key_max_size: Nat,
  hash_lock: Nat,
  now: Nat,
  preimage_len: Nat,
  preimage_hash: Nat
) -> EscrowRes:
  match proxy_ok:
    case False{}:
      EscErr{EErrPermissionDenied{}, st}
    case True{}:
      htlc_unlock_step3(htlc_unlock_window(now, expiry), st, sender, id, taker, amt, key_max_size, hash_lock, preimage_len, preimage_hash)

def htlc_unlock_step1(
  found: Maybe<&2, HtlcEntry>,
  st: EscrowState,
  +sender: Nat,
  id: Nat,
  now: Nat,
  preimage_len: Nat,
  preimage_hash: Nat
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{HtlcRec{_, _, +taker, amt, expiry, _, kms, hl}}:
      match st:
        case EState{hv, hs, +pxy, pv, ps, sv, ss, plv, fs, bs}:
          proxy_ok = Bool.or(proxies_allowed(pxy, taker), Nat.is_eq(sender, taker))
          htlc_unlock_step2(proxy_ok, EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            sender, id, taker, amt, expiry, kms, hl, now, preimage_len, preimage_hash)

def htlc_unlock_step0(
  send_ok: Bool,
  st: EscrowState,
  sender: Nat,
  +id: Nat,
  now: Nat,
  preimage_len: Nat,
  preimage_hash: Nat
) -> EscrowRes:
  match send_ok:
    case False{}:
      EscErr{EErrInvalidPreimage{}, st}
    case True{}:
      match st:
        case EState{hv, +hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
          htlc_unlock_step1(htlcs_find(hs, id), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            sender, id, now, preimage_len, preimage_hash)

def htlc_unlock(
  st: EscrowState,
  dp_active: Bool,
  sender: Nat,
  id: Nat,
  now: Nat,
  +preimage_len: Nat,
  preimage_hash: Nat
) -> EscrowRes:
  htlc_unlock_step0(htlc_post_dp_len_ok(dp_active, preimage_len), st, sender, id, now, preimage_len, preimage_hash)

def htlc_reclaim_step2(
  due: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  +amt: Nat
) -> EscrowRes:
  match due st:
    case False{} s:
      EscErr{EErrReclaimNotDue{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      EscOk{maker, amt, EState{Nat.sub(hv, amt), htlcs_delete(hs, id), pxy, pv, ps, sv, ss, plv, fs, bs}}

def htlc_reclaim_step1(
  maker_ok: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  amt: Nat,
  expiry: Nat,
  now: Nat
) -> EscrowRes:
  match maker_ok:
    case False{}:
      EscErr{EErrPermissionDenied{}, st}
    case True{}:
      htlc_reclaim_step2(htlc_reclaim_window(now, expiry), st, id, maker, amt)

def htlc_reclaim_step0(
  found: Maybe<&2, HtlcEntry>,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  now: Nat
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{HtlcRec{_, +maker, _, amt, expiry, _, _, _}}:
      htlc_reclaim_step1(htlc_reclaim_maker_ok(sender, maker), st, id, maker, amt, expiry, now)

def htlc_reclaim(st: EscrowState, sender: Nat, +id: Nat, now: Nat) -> EscrowRes:
  match st:
    case EState{hv, +hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      htlc_reclaim_step0(htlcs_find(hs, id), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, sender, id, now)

def htlc_set_proxy(st: EscrowState, sender: Nat, allow: Bool) -> EscrowRes:
  match st:
    case EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      EscOk{0n, 0n, EState{hv, hs, proxies_set(pxy, sender, allow), pv, ps, sv, ss, plv, fs, bs}}

# =============================================================================
# 5. Subsystem B — PTLC (spec/07 §4)
# =============================================================================

def ptlc_unlock_window(now: Nat, expiry: Nat) -> Bool:
  Nat.is_lt(now, expiry)

def ptlc_reclaim_window(now: Nat, expiry: Nat) -> Bool:
  Nat.is_le(expiry, now)

def ptlc_point_type_ok(pt: Nat) -> Bool:
  Nat.is_le(pt, 2n)

# Mutation hook #8 (ptlc-allows-secp256k1-reclaim-lock)
def ptlc_reclaim_point_type_ok(pt: Nat) -> Bool:
  Nat.is_le(pt, 1n)

def ptlc_lock_len_ok(pt: Nat, lock_len: Nat) -> Bool:
  match pt:
    case 0n:
      Nat.is_eq(lock_len, 32n)
    case 1n:
      Nat.is_eq(lock_len, 32n)
    case 2n:
      Nat.is_eq(lock_len, 33n)
    case _:
      False{}

def is_payable_dest(is_user: Bool, dest: Nat) -> Bool:
  Bool.and(is_user, Nat.is_gt(dest, 0n))

# Mutation hook #9 (ptlc-allows-zero-dest-for-secp256k1)
def ptlc_secp256k1_requires_dest() -> Bool:
  True{}

def ptlc_create_dest_secp(req_dest: Bool, +dest: Nat, dest_is_user: Bool) -> Bool:
  match req_dest:
    case True{}:
      is_payable_dest(dest_is_user, dest)
    case False{}:
      Bool.or(Nat.is_eq(dest, 0n), is_payable_dest(dest_is_user, dest))

def ptlc_create_dest_ok(pt: Nat, +dest: Nat, dest_is_user: Bool) -> Bool:
  match pt:
    case 2n:
      ptlc_create_dest_secp(ptlc_secp256k1_requires_dest(), dest, dest_is_user)
    case _:
      Bool.or(Nat.is_eq(dest, 0n), is_payable_dest(dest_is_user, dest))

# Mutation hook #10 (ptlc-proxy-unlock-pays-sender)
def ptlc_effective_dest(is_proxy: Bool, sender: Nat, dest: Nat) -> Nat:
  pick_nat(is_proxy, dest, sender)

# Mutation hook #11 (ptlc-reclaim-skips-lock-check)
def ptlc_reclaim_must_have_no_lock(has_lock: Bool) -> Bool:
  Bool.not(has_lock)

# Mutation hook #12 (ptlc-secp256k1-bad-scalar-wrong-err)
def ptlc_scalar_err() -> EscrowErr:
  EErrInvalidPointScalar{}

def ptlc_create_step7(
  fresh: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, +amount: Nat, expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  has_rl: Bool, rl_pt: Nat, rl_lock: Nat
) -> EscrowRes:
  match fresh st:
    case False{} s:
      EscErr{EErrNotUnique{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      e = {PtlcRec{id, maker, amount, expiry, pt, point_lock, dest, has_rl, rl_pt, rl_lock} : PtlcEntry}
      EscOk{0n, 0n, EState{hv, hs, pxy, Nat.add(pv, amount), e <> ps, sv, ss, plv, fs, bs}}

def ptlc_create_step6(
  exp_ok: Bool,
  st: EscrowState,
  +id: Nat, maker: Nat, amount: Nat, expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  has_rl: Bool, rl_pt: Nat, rl_lock: Nat
) -> EscrowRes:
  match exp_ok:
    case False{}:
      EscErr{EErrInvalidExpirationTime{}, st}
    case True{}:
      match st:
        case EState{hv, hs, pxy, pv, +ps, sv, ss, plv, fs, bs}:
          ptlc_create_step7(Bool.not(ptlcs_has(ps, id)), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            id, maker, amount, expiry, pt, point_lock, dest, has_rl, rl_pt, rl_lock)

def ptlc_create_step5b(
  rl_len_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, +expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  rl_pt: Nat, rl_lock: Nat
) -> EscrowRes:
  match rl_len_ok:
    case False{}:
      EscErr{EErrInvalidPointLock{}, st}
    case True{}:
      ptlc_create_step6(Nat.is_lt(now, expiry), st, id, maker, amount, expiry, pt, point_lock, dest, True{}, rl_pt, rl_lock)

def ptlc_create_step5a(
  rl_pt_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match rl_pt_ok:
    case False{}:
      EscErr{EErrInvalidPointType{}, st}
    case True{}:
      ptlc_create_step5b(Nat.is_eq(rl_len, 32n), st, id, maker, amount, now, expiry, pt, point_lock, dest, rl_pt, rl_lock)

def ptlc_create_step5(
  has_rl: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, +expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  +rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match has_rl:
    case False{}:
      ptlc_create_step6(Nat.is_lt(now, expiry), st, id, maker, amount, expiry, pt, point_lock, dest, False{}, 0n, 0n)
    case True{}:
      ptlc_create_step5a(ptlc_reclaim_point_type_ok(rl_pt), st, id, maker, amount, now, expiry, pt, point_lock, dest, rl_pt, rl_len, rl_lock)

def ptlc_create_step4(
  dst_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
  pt: Nat, point_lock: Nat, dest: Nat,
  has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match dst_ok:
    case False{}:
      EscErr{EErrInvalidDestination{}, st}
    case True{}:
      ptlc_create_step5(has_rl, st, id, maker, amount, now, expiry, pt, point_lock, dest, rl_pt, rl_len, rl_lock)

def ptlc_create_step3(
  len_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
  +pt: Nat, point_lock: Nat, +dest: Nat, dest_is_user: Bool,
  has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match len_ok:
    case False{}:
      EscErr{EErrInvalidPointLock{}, st}
    case True{}:
      ptlc_create_step4(ptlc_create_dest_ok(pt, dest, dest_is_user), st, id, maker, amount, now, expiry, pt, point_lock, dest, has_rl, rl_pt, rl_len, rl_lock)

def ptlc_create_step2(
  pt_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
  +pt: Nat, lock_len: Nat, point_lock: Nat, dest: Nat, dest_is_user: Bool,
  has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match pt_ok:
    case False{}:
      EscErr{EErrInvalidPointType{}, st}
    case True{}:
      ptlc_create_step3(ptlc_lock_len_ok(pt, lock_len), st, id, maker, amount, now, expiry, pt, point_lock, dest, dest_is_user, has_rl, rl_pt, rl_len, rl_lock)

def ptlc_create_step1(
  amt_ok: Bool,
  st: EscrowState,
  id: Nat, maker: Nat, amount: Nat, now: Nat, expiry: Nat,
  +pt: Nat, lock_len: Nat, point_lock: Nat, dest: Nat, dest_is_user: Bool,
  has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  match amt_ok:
    case False{}:
      EscErr{EErrInvalidTokenOrAmount{}, st}
    case True{}:
      ptlc_create_step2(ptlc_point_type_ok(pt), st, id, maker, amount, now, expiry, pt, lock_len, point_lock, dest, dest_is_user, has_rl, rl_pt, rl_len, rl_lock)

def ptlc_create(
  st: EscrowState,
  id: Nat, maker: Nat, +amount: Nat, now: Nat, expiry: Nat,
  pt: Nat, lock_len: Nat, point_lock: Nat, dest: Nat, dest_is_user: Bool,
  has_rl: Bool, rl_pt: Nat, rl_len: Nat, rl_lock: Nat
) -> EscrowRes:
  ptlc_create_step1(Nat.is_gt(amount, 0n), st, id, maker, amount, now, expiry, pt, lock_len, point_lock, dest, dest_is_user, has_rl, rl_pt, rl_len, rl_lock)

def ptlc_unlock_witness_res(
  ok: Bool,
  err_on_fail: EscrowErr,
  st: EscrowState,
  id: Nat,
  eff_dest: Nat,
  +amt: Nat
) -> EscrowRes:
  match ok st:
    case False{} s:
      EscErr{err_on_fail, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      EscOk{eff_dest, amt, EState{hv, hs, pxy, Nat.sub(pv, amt), ptlcs_delete(ps, id), sv, ss, plv, fs, bs}}

def ptlc_unlock_step5(
  pt: Nat,
  st: EscrowState,
  id: Nat,
  eff_dest: Nat,
  amt: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match pt:
    case 2n:
      ptlc_unlock_witness_res(Bool.and(Nat.is_eq(sig_len, 32n), witness_ok), ptlc_scalar_err(), st, id, eff_dest, amt)
    case _:
      ptlc_unlock_witness_res(Bool.and(Nat.is_eq(sig_len, 64n), witness_ok), EErrInvalidPointSignature{}, st, id, eff_dest, amt)

def ptlc_unlock_step4(
  win_ok: Bool,
  st: EscrowState,
  id: Nat,
  eff_dest: Nat,
  amt: Nat,
  pt: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match win_ok:
    case False{}:
      EscErr{EErrExpired{}, st}
    case True{}:
      ptlc_unlock_step5(pt, st, id, eff_dest, amt, sig_len, witness_ok)

def ptlc_unlock_step3(
  bind_ok: Bool,
  st: EscrowState,
  id: Nat,
  eff_dest: Nat,
  amt: Nat,
  expiry: Nat,
  pt: Nat,
  now: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match bind_ok:
    case False{}:
      EscErr{EErrPermissionDenied{}, st}
    case True{}:
      ptlc_unlock_step4(ptlc_unlock_window(now, expiry), st, id, eff_dest, amt, pt, sig_len, witness_ok)

def ptlc_unlock_step2(
  found: Maybe<&2, PtlcEntry>,
  st: EscrowState,
  id: Nat,
  +eff_dest: Nat,
  now: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{PtlcRec{_, _, amt, expiry, pt, _, +entry_dest, _, _, _}}:
      bind_ok = Bool.or(Nat.is_eq(entry_dest, 0n), Nat.is_eq(eff_dest, entry_dest))
      ptlc_unlock_step3(bind_ok, st, id, eff_dest, amt, expiry, pt, now, sig_len, witness_ok)

def ptlc_unlock_step1(
  pay_ok: Bool,
  st: EscrowState,
  +id: Nat,
  eff_dest: Nat,
  now: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match pay_ok:
    case False{}:
      EscErr{EErrInvalidDestination{}, st}
    case True{}:
      match st:
        case EState{hv, hs, pxy, pv, +ps, sv, ss, plv, fs, bs}:
          ptlc_unlock_step2(ptlcs_find(ps, id), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            id, eff_dest, now, sig_len, witness_ok)

def ptlc_unlock_step0(
  len_ok: Bool,
  st: EscrowState,
  id: Nat,
  +eff_dest: Nat,
  dest_is_user: Bool,
  now: Nat,
  sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  match len_ok:
    case False{}:
      EscErr{EErrInvalidPointSignature{}, st}
    case True{}:
      ptlc_unlock_step1(is_payable_dest(dest_is_user, eff_dest), st, id, eff_dest, now, sig_len, witness_ok)

def ptlc_unlock(
  st: EscrowState,
  is_proxy: Bool,
  sender: Nat,
  id: Nat,
  dest: Nat,
  dest_is_user: Bool,
  now: Nat,
  +sig_len: Nat,
  witness_ok: Bool
) -> EscrowRes:
  len_ok = Bool.or(Nat.is_eq(sig_len, 32n), Nat.is_eq(sig_len, 64n))
  eff_dest = ptlc_effective_dest(is_proxy, sender, dest)
  ptlc_unlock_step0(len_ok, st, id, eff_dest, dest_is_user, now, sig_len, witness_ok)

def ptlc_reclaim_finish(
  ok: Bool,
  err_on_fail: EscrowErr,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  +amt: Nat
) -> EscrowRes:
  match ok st:
    case False{} s:
      EscErr{err_on_fail, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      EscOk{maker, amt, EState{hv, hs, pxy, Nat.sub(pv, amt), ptlcs_delete(ps, id), sv, ss, plv, fs, bs}}

def ptlc_reclaim_step3(
  due: Bool,
  with_sig: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  amt: Nat,
  sig_len: Nat,
  sig_ok: Bool
) -> EscrowRes:
  match due:
    case False{}:
      EscErr{EErrReclaimNotDue{}, st}
    case True{}:
      match with_sig:
        case False{}:
          ptlc_reclaim_finish(True{}, EErrReclaimSignatureRequired{}, st, id, maker, amt)
        case True{}:
          ptlc_reclaim_finish(Bool.and(Nat.is_eq(sig_len, 64n), sig_ok), EErrInvalidPointSignature{}, st, id, maker, amt)

def ptlc_reclaim_step2_nolock(
  no_lock_ok: Bool,
  due: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  amt: Nat
) -> EscrowRes:
  match no_lock_ok:
    case False{}:
      EscErr{EErrReclaimSignatureRequired{}, st}
    case True{}:
      ptlc_reclaim_step3(due, False{}, st, id, maker, amt, 0n, False{})

def ptlc_reclaim_step2(
  with_sig: Bool,
  has_rl: Bool,
  due: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  amt: Nat,
  sig_len: Nat,
  sig_ok: Bool
) -> EscrowRes:
  match with_sig has_rl:
    case False{} False{}:
      ptlc_reclaim_step2_nolock(ptlc_reclaim_must_have_no_lock(False{}), due, st, id, maker, amt)
    case False{} True{}:
      ptlc_reclaim_step2_nolock(ptlc_reclaim_must_have_no_lock(True{}), due, st, id, maker, amt)
    case True{} False{}:
      EscErr{EErrNoReclaimLock{}, st}
    case True{} True{}:
      ptlc_reclaim_step3(due, True{}, st, id, maker, amt, sig_len, sig_ok)

def ptlc_reclaim_step1(
  maker_ok: Bool,
  with_sig: Bool,
  has_rl: Bool,
  st: EscrowState,
  id: Nat,
  maker: Nat,
  amt: Nat,
  expiry: Nat,
  now: Nat,
  sig_len: Nat,
  sig_ok: Bool
) -> EscrowRes:
  match maker_ok:
    case False{}:
      EscErr{EErrPermissionDenied{}, st}
    case True{}:
      ptlc_reclaim_step2(with_sig, has_rl, ptlc_reclaim_window(now, expiry), st, id, maker, amt, sig_len, sig_ok)

def ptlc_reclaim_step0(
  found: Maybe<&2, PtlcEntry>,
  with_sig: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  now: Nat,
  sig_len: Nat,
  sig_ok: Bool
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{PtlcRec{_, +maker, amt, expiry, _, _, _, has_rl, _, _}}:
      ptlc_reclaim_step1(Nat.is_eq(sender, maker), with_sig, has_rl, st, id, maker, amt, expiry, now, sig_len, sig_ok)

def ptlc_reclaim(
  st: EscrowState,
  with_sig: Bool,
  sender: Nat,
  +id: Nat,
  now: Nat,
  sig_len: Nat,
  sig_ok: Bool
) -> EscrowRes:
  match st:
    case EState{hv, hs, pxy, pv, +ps, sv, ss, plv, fs, bs}:
      ptlc_reclaim_step0(ptlcs_find(ps, id), with_sig, EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, sender, id, now, sig_len, sig_ok)

# =============================================================================
# 6. Subsystem C — Stake (spec/06 §6)
# =============================================================================

def stake_period_ok(+months: Nat) -> Bool:
  Bool.and(Nat.is_le(1n, months), Nat.is_le(months, 12n))

def stake_weight(months: Nat, amount: Nat) -> Nat:
  Nat.div(Nat.mul(Nat.add(9n, months), amount), 10n)

def stake_cancel_due(now: Nat, expiry: Nat) -> Bool:
  Nat.is_le(expiry, now)

# Mutation hook #13 (stake-cancel-post-dp-allows-second)
def stake_post_dp_reject_revoked(dp_active: Bool, revoke_time: Nat) -> Bool:
  Bool.and(dp_active, Nat.is_gt(revoke_time, 0n))

def stake_create_step3(
  fresh: Bool,
  st: EscrowState,
  id: Nat, owner: Nat, +amount: Nat, +months: Nat, unit_secs: Nat, +now: Nat
) -> EscrowRes:
  match fresh st:
    case False{} s:
      EscErr{EErrNotUnique{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      wa = stake_weight(months, amount)
      exp = Nat.add(now, Nat.mul(months, unit_secs))
      e = {StkRec{id, owner, amount, wa, now, 0n, exp} : StakeEntry}
      EscOk{0n, 0n, EState{hv, hs, pxy, pv, ps, Nat.add(sv, amount), e <> ss, plv, fs, bs}}

def stake_create_step2(
  per_ok: Bool,
  st: EscrowState,
  +id: Nat, owner: Nat, amount: Nat, months: Nat, unit_secs: Nat, now: Nat
) -> EscrowRes:
  match per_ok:
    case False{}:
      EscErr{EErrInvalidStakingPeriod{}, st}
    case True{}:
      match st:
        case EState{hv, hs, pxy, pv, ps, sv, +ss, plv, fs, bs}:
          stake_create_step3(Bool.not(stakes_has_id(ss, id)), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            id, owner, amount, months, unit_secs, now)

def stake_create_step1(
  amt_ok: Bool,
  st: EscrowState,
  id: Nat, owner: Nat, amount: Nat, +months: Nat, unit_secs: Nat, now: Nat
) -> EscrowRes:
  match amt_ok:
    case False{}:
      EscErr{EErrInvalidTokenOrAmount{}, st}
    case True{}:
      stake_create_step2(stake_period_ok(months), st, id, owner, amount, months, unit_secs, now)

def stake_create(
  st: EscrowState,
  id: Nat, owner: Nat, +amount: Nat, min_stake: Nat, months: Nat, unit_secs: Nat, now: Nat
) -> EscrowRes:
  amt_ok = Bool.and(Nat.is_gt(amount, 0n), Nat.is_le(min_stake, amount))
  stake_create_step1(amt_ok, st, id, owner, amount, months, unit_secs, now)

def stake_cancel_step2(
  due: Bool,
  st: EscrowState,
  +sender: Nat,
  id: Nat,
  +amt: Nat,
  now: Nat
) -> EscrowRes:
  match due st:
    case False{} s:
      EscErr{EErrRevokeNotDue{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      EscOk{sender, amt, EState{hv, hs, pxy, pv, ps, Nat.sub(sv, amt), stakes_revoke(ss, sender, id, now), plv, fs, bs}}

def stake_cancel_step1(
  rej_rev: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  amt: Nat,
  expiry: Nat,
  +now: Nat
) -> EscrowRes:
  match rej_rev:
    case True{}:
      EscErr{EErrStakeAlreadyRevoked{}, st}
    case False{}:
      stake_cancel_step2(stake_cancel_due(now, expiry), st, sender, id, amt, now)

def stake_cancel_step0(
  found: Maybe<&2, StakeEntry>,
  dp_active: Bool,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  now: Nat
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{StkRec{_, _, amt, _, _, rvt, exp}}:
      stake_cancel_step1(stake_post_dp_reject_revoked(dp_active, rvt), st, sender, id, amt, exp, now)

def stake_cancel(st: EscrowState, dp_active: Bool, +sender: Nat, +id: Nat, now: Nat) -> EscrowRes:
  match st:
    case EState{hv, hs, pxy, pv, ps, sv, +ss, plv, fs, bs}:
      stake_cancel_step0(stakes_find(ss, sender, id), dp_active, EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, sender, id, now)

# =============================================================================
# 7. Subsystem D — Plasma.Fuse / CancelFuse (spec/06 §2)
# =============================================================================

# Mutation hook #15 (plasma-cancel-early-before-expiry)
def plasma_cancel_due(frontier_h: Nat, exp_h: Nat) -> Bool:
  Nat.is_le(exp_h, frontier_h)

def plasma_amount_step_ok(amount: Nat, step_unit: Nat) -> Bool:
  match step_unit:
    case 0n:
      False{}
    case 1n+sp:
      Nat.is_eq(Nat.mod(amount, 1n+sp), 0n)

def plasma_fuse_step2(
  fresh: Bool,
  st: EscrowState,
  id: Nat, owner: Nat, +beneficiary: Nat, +amount: Nat, frontier_h: Nat, lock_blocks: Nat
) -> EscrowRes:
  match fresh st:
    case False{} s:
      EscErr{EErrNotUnique{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      e = {FusRec{id, owner, amount, Nat.add(frontier_h, lock_blocks), beneficiary} : FusionEntry}
      bs1 = ben_add(bs, beneficiary, amount)
      EscOk{0n, 0n, EState{hv, hs, pxy, pv, ps, sv, ss, Nat.add(plv, amount), e <> fs, bs1}}

def plasma_fuse_step1(
  amt_ok: Bool,
  st: EscrowState,
  +id: Nat, owner: Nat, beneficiary: Nat, amount: Nat, frontier_h: Nat, lock_blocks: Nat
) -> EscrowRes:
  match amt_ok:
    case False{}:
      EscErr{EErrInvalidTokenOrAmount{}, st}
    case True{}:
      match st:
        case EState{hv, hs, pxy, pv, ps, sv, ss, plv, +fs, bs}:
          plasma_fuse_step2(Bool.not(fusions_has_id(fs, id)), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs},
            id, owner, beneficiary, amount, frontier_h, lock_blocks)

def plasma_fuse(
  st: EscrowState,
  id: Nat, owner: Nat, beneficiary: Nat, +amount: Nat,
  min_fuse: Nat, step_unit: Nat, frontier_h: Nat, lock_blocks: Nat
) -> EscrowRes:
  amt_ok = Bool.and(Nat.is_gt(amount, 0n), Bool.and(Nat.is_le(min_fuse, amount), plasma_amount_step_ok(amount, step_unit)))
  plasma_fuse_step1(amt_ok, st, id, owner, beneficiary, amount, frontier_h, lock_blocks)

def plasma_cancel_step1(
  due: Bool,
  st: EscrowState,
  +sender: Nat,
  id: Nat,
  +amt: Nat,
  ben: Nat
) -> EscrowRes:
  match due st:
    case False{} s:
      EscErr{EErrRevokeNotDue{}, s}
    case True{} EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}:
      fs1 = fusions_delete(fs, sender, id)
      bs1 = ben_sub_del(bs, ben, amt)
      EscOk{sender, amt, EState{hv, hs, pxy, pv, ps, sv, ss, Nat.sub(plv, amt), fs1, bs1}}

def plasma_cancel_step0(
  found: Maybe<&2, FusionEntry>,
  st: EscrowState,
  sender: Nat,
  id: Nat,
  frontier_h: Nat
) -> EscrowRes:
  match found:
    case None{}:
      EscErr{EErrDataNonExistent{}, st}
    case Some{FusRec{_, _, amt, exp_h, ben}}:
      plasma_cancel_step1(plasma_cancel_due(frontier_h, exp_h), st, sender, id, amt, ben)

def plasma_cancel_fuse(st: EscrowState, +sender: Nat, +id: Nat, frontier_h: Nat) -> EscrowRes:
  match st:
    case EState{hv, hs, pxy, pv, ps, sv, ss, plv, +fs, bs}:
      plasma_cancel_step0(fusions_find(fs, sender, id), EState{hv, hs, pxy, pv, ps, sv, ss, plv, fs, bs}, sender, id, frontier_h)

# =============================================================================
# 8. Subsystem E — Unified Step Dispatch & VM Rollback/Refund Wrapper
# =============================================================================

def step_sent_amount(step: EscrowStep) -> Nat:
  match step:
    case StepHtlcCreate{_, _, _, amt, _, _, _, _, _, _}:
      amt
    case StepHtlcUnlock{_, _, _, _, _, _}:
      0n
    case StepHtlcReclaim{_, _, _}:
      0n
    case StepHtlcSetProxy{_, _}:
      0n
    case StepPtlcCreate{_, _, amt, _, _, _, _, _, _, _, _, _, _, _}:
      amt
    case StepPtlcUnlock{_, _, _, _, _, _, _, _}:
      0n
    case StepPtlcReclaim{_, _, _, _, _, _}:
      0n
    case StepStakeCreate{_, _, amt, _, _, _, _}:
      amt
    case StepStakeCancel{_, _, _, _}:
      0n
    case StepPlasmaFuse{_, _, _, amt, _, _, _, _}:
      amt
    case StepPlasmaCancel{_, _, _}:
      0n

def eval_escrow_step(st: EscrowState, step: EscrowStep) -> EscrowRes:
  match step:
    case StepHtlcCreate{id, mk, tk, amt, now, exp, ht, llen, kms, hl}:
      htlc_create(st, id, mk, tk, amt, now, exp, ht, llen, kms, hl)
    case StepHtlcUnlock{dp, snd, id, now, plen, ph}:
      htlc_unlock(st, dp, snd, id, now, plen, ph)
    case StepHtlcReclaim{snd, id, now}:
      htlc_reclaim(st, snd, id, now)
    case StepHtlcSetProxy{snd, al}:
      htlc_set_proxy(st, snd, al)
    case StepPtlcCreate{id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl}:
      ptlc_create(st, id, mk, amt, now, exp, pt, llen, pl, dst, du, hrl, rpt, rlen, rpl)
    case StepPtlcUnlock{ip, snd, id, dst, du, now, slen, wok}:
      ptlc_unlock(st, ip, snd, id, dst, du, now, slen, wok)
    case StepPtlcReclaim{ws, snd, id, now, slen, sok}:
      ptlc_reclaim(st, ws, snd, id, now, slen, sok)
    case StepStakeCreate{id, ow, amt, ms, mo, us, now}:
      stake_create(st, id, ow, amt, ms, mo, us, now)
    case StepStakeCancel{dp, snd, id, now}:
      stake_cancel(st, dp, snd, id, now)
    case StepPlasmaFuse{id, ow, ben, amt, mf, su, fh, lb}:
      plasma_fuse(st, id, ow, ben, amt, mf, su, fh, lb)
    case StepPlasmaCancel{snd, id, fh}:
      plasma_cancel_fuse(st, snd, id, fh)

# Mutation hook #17 (vm-failed-call-skips-refund)
def vm_rollback_refund_amount(sent_amt: Nat) -> Nat:
  sent_amt

def vm_wrap_desc(
  desc_ok: Bool,
  orig_st: EscrowState,
  sent_amt: Nat,
  rcp: Nat,
  pay: Nat,
  next_st: EscrowState
) -> VmExecRes:
  match desc_ok:
    case True{}:
      VmRes{True{}, EErrNone{}, rcp, pay, 0n, next_st}
    case False{}:
      VmRes{False{}, EErrDescendantFailed{}, 0n, 0n, vm_rollback_refund_amount(sent_amt), orig_st}

def vm_wrap_res(
  res: EscrowRes,
  orig_st: EscrowState,
  sent_amt: Nat,
  desc_ok: Bool
) -> VmExecRes:
  match res:
    case EscOk{rcp, pay, next_st}:
      vm_wrap_desc(desc_ok, orig_st, sent_amt, rcp, pay, next_st)
    case EscErr{err, _}:
      VmRes{False{}, err, 0n, 0n, vm_rollback_refund_amount(sent_amt), orig_st}

def vm_exec_with_desc(+st: EscrowState, +step: EscrowStep, desc_ok: Bool) -> VmExecRes:
  vm_wrap_res(eval_escrow_step(st, step), st, step_sent_amount(step), desc_ok)

def vm_exec_escrow(st: EscrowState, step: EscrowStep) -> VmExecRes:
  vm_exec_with_desc(st, step, True{})

def vm_exec_steps_go(
  steps: List<&2, EscrowStep>,
  st: EscrowState,
  acc_in: Nat,
  acc_paid: Nat,
  acc_ref: Nat
) -> VmBatchRes:
  match steps:
    case Nil{}:
      VmBatch{st, acc_in, acc_paid, acc_ref}
    case +s <> rest:
      +r = vm_exec_escrow(st, s)
      vm_exec_steps_go(rest, vm_state(r),
        Nat.add(acc_in, step_sent_amount(s)),
        Nat.add(acc_paid, vm_payout(r)),
        Nat.add(acc_ref, vm_refund(r)))

def vm_exec_steps(steps: List<&2, EscrowStep>, st: EscrowState) -> VmBatchRes:
  vm_exec_steps_go(steps, st, 0n, 0n, 0n)

# Mutation hook #18 (vm-descendant-depth-skips-limit)
def vm_desc_depth_ok(desc_depth: Nat, max_depth: Nat) -> Bool:
  Nat.is_le(desc_depth, max_depth)

# Models the VM's generic post-ReceiveBlock descendant-count gate
# (internal/vm/supervisor/vm.go:741-760): ReceiveBlock runs first; on receive
# failure the original error is preserved with rollback/refund regardless of
# desc_depth, and only after a succeeding receive is the abstract post-receive
# descendant count `desc_depth` checked against `max_depth`.
def vm_wrap_desc_depth(
  depth_ok: Bool,
  orig_st: EscrowState,
  sent_amt: Nat,
  rcp: Nat,
  pay: Nat,
  next_st: EscrowState
) -> VmExecRes:
  match depth_ok:
    case True{}:
      VmRes{True{}, EErrNone{}, rcp, pay, 0n, next_st}
    case False{}:
      VmRes{False{}, EErrMaxDescendantDepth{}, 0n, 0n, vm_rollback_refund_amount(sent_amt), orig_st}

def vm_wrap_res_bounded(
  res: EscrowRes,
  orig_st: EscrowState,
  sent_amt: Nat,
  depth_ok: Bool
) -> VmExecRes:
  match res:
    case EscOk{rcp, pay, next_st}:
      vm_wrap_desc_depth(depth_ok, orig_st, sent_amt, rcp, pay, next_st)
    case EscErr{err, _}:
      VmRes{False{}, err, 0n, 0n, vm_rollback_refund_amount(sent_amt), orig_st}

def vm_exec_bounded_desc(
  +st: EscrowState,
  +step: EscrowStep,
  desc_depth: Nat,
  max_depth: Nat
) -> VmExecRes:
  vm_wrap_res_bounded(
    eval_escrow_step(st, step),
    st,
    step_sent_amount(step),
    vm_desc_depth_ok(desc_depth, max_depth))

# =============================================================================
# 9. End-to-End Phase 5A (`escrow`) Concrete Story
# =============================================================================

def story_escrow_pipeline() -> Bool:
  +s0 = empty_escrow()
  # 1. HTLC create, proxy unlock (default allowed -> pays taker 2, not proxy 9), double-unlock fails
  +r_hc = vm_exec_escrow(s0, StepHtlcCreate{1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n})
  +s1 = vm_state(r_hc)
  +r_hu = vm_exec_escrow(s1, StepHtlcUnlock{True{}, 99n, 1n, 50n, 32n, 777n})
  +s2 = vm_state(r_hu)
  +r_hu2 = vm_exec_escrow(s2, StepHtlcUnlock{True{}, 20n, 1n, 55n, 32n, 777n})
  htlc_ok = Bool.and(
    vm_ok(r_hc),
    Bool.and(
      vm_ok(r_hu),
      Bool.and(
        Nat.is_eq(vm_recipient(r_hu), 20n),
        Bool.and(
          Nat.is_eq(vm_payout(r_hu), 50n),
          escrow_err_eq(vm_err(r_hu2), EErrDataNonExistent{})))))
  # 2. PTLC secp256k1 reject as reclaim lock, valid ED25519 create with reclaim lock, Reclaim rejected, ReclaimWithSignature ok
  +r_pbad = vm_exec_escrow(s2, StepPtlcCreate{2n, 10n, 40n, 10n, 100n, 0n, 32n, 111n, 20n, True{}, True{}, 2n, 33n, 222n})
  +r_pc = vm_exec_escrow(s2, StepPtlcCreate{2n, 10n, 40n, 10n, 100n, 0n, 32n, 111n, 20n, True{}, True{}, 1n, 32n, 222n})
  +s3 = vm_state(r_pc)
  +r_pr_nosig = vm_exec_escrow(s3, StepPtlcReclaim{False{}, 10n, 2n, 100n, 0n, False{}})
  +r_pr_sig = vm_exec_escrow(s3, StepPtlcReclaim{True{}, 10n, 2n, 100n, 64n, True{}})
  +s4 = vm_state(r_pr_sig)
  ptlc_ok = Bool.and(
    escrow_err_eq(vm_err(r_pbad), EErrInvalidPointType{}),
    Bool.and(
      Nat.is_eq(vm_refund(r_pbad), 40n),
      Bool.and(
        vm_ok(r_pc),
        Bool.and(
          escrow_err_eq(vm_err(r_pr_nosig), EErrReclaimSignatureRequired{}),
          Bool.and(vm_ok(r_pr_sig), Nat.is_eq(vm_payout(r_pr_sig), 40n))))))
  # 3. Stake create (6 months, amt=100 -> weight=150), cancel pre-DP twice (2nd pays 0), post-DP rejects
  +r_sc = vm_exec_escrow(s4, StepStakeCreate{3n, 10n, 100n, 1n, 6n, 10n, 5n})
  +s5 = vm_state(r_sc)
  +r_sk1 = vm_exec_escrow(s5, StepStakeCancel{False{}, 10n, 3n, 65n})
  +s6 = vm_state(r_sk1)
  +r_sk2_pre = vm_exec_escrow(s6, StepStakeCancel{False{}, 10n, 3n, 70n})
  +r_sk2_post = vm_exec_escrow(s6, StepStakeCancel{True{}, 10n, 3n, 70n})
  stake_ok = Bool.and(
    vm_ok(r_sc),
    Bool.and(
      Nat.is_eq(stake_weight(6n, 100n), 150n),
      Bool.and(
        Nat.is_eq(vm_payout(r_sk1), 100n),
        Bool.and(
          Bool.and(vm_ok(r_sk2_pre), Nat.is_eq(vm_payout(r_sk2_pre), 0n)),
          escrow_err_eq(vm_err(r_sk2_post), EErrStakeAlreadyRevoked{})))))
  # 4. Plasma fuse & cancel deletes [0x02] beneficiary entry on 0
  +r_pf = vm_exec_escrow(s6, StepPlasmaFuse{4n, 10n, 30n, 20n, 10n, 10n, 5n, 36n})
  +s7 = vm_state(r_pf)
  +r_pc_early = vm_exec_escrow(s7, StepPlasmaCancel{10n, 4n, 40n})
  +r_pc_ok = vm_exec_escrow(s7, StepPlasmaCancel{10n, 4n, 41n})
  +s8 = vm_state(r_pc_ok)
  plasma_ok = Bool.and(
    vm_ok(r_pf),
    Bool.and(
      escrow_err_eq(vm_err(r_pc_early), EErrRevokeNotDue{}),
      Bool.and(
        vm_ok(r_pc_ok),
        Bool.and(
          Nat.is_eq(vm_payout(r_pc_ok), 20n),
          Bool.and(
            Bool.not(ben_key_present(st_ben_totals(s8), 30n)),
            vaults_match_entries(s8))))))
  Bool.and(htlc_ok, Bool.and(ptlc_ok, Bool.and(stake_ok, plasma_ok)))
