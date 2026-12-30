import Base
import ../common/arith.bend as Arith

# Phase 5B formal model (`bridge_swap`): SwapContract decay & claim-once,
# BridgeContract wrap/unwrap/redeem/halt/cooldown/TimeChallenge/guardians,
# and LiquidityContract post-DP bps tuples, linear 1x..12x weights, pool
# distribution, post-spork 1-epoch cap, and legacy 11th-epoch skip.
# Reference: spec/09 §3.6 #2 and spec/07 §2, §5, §6.
# Pure terminating Bend 2.0.40 (strict left-to-right structural termination).

# =============================================================================
# 0. Generic Choice & List Helpers
# =============================================================================

def pick_bool(c: Bool, t: Bool, f: Bool) -> Bool:
  match c:
    case True{}:
      t
    case False{}:
      f

def pick_nat(c: Bool, t: Nat, f: Nat) -> Nat:
  match c:
    case True{}:
      t
    case False{}:
      f

def nat_min(+a: Nat, +b: Nat) -> Nat:
  pick_nat(Nat.is_le(a, b), a, b)

def sum_list(xs: List<&2, Nat>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case x <> rest:
      Nat.add(x, sum_list(rest))

def all_le(xs: List<&2, Nat>, +bound: Nat) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case x <> rest:
      Bool.and(Nat.is_le(x, bound), all_le(rest, bound))

# =============================================================================
# 1. SwapContract Decay Schedule & Claim-Once (spec/07 §2)
# =============================================================================
# Bare 32B keyIdHash -> (znn, qsr), overwritten with (0, 0) on claim.
# Decay: e < 90 -> 100%; else numTicks = (e - 90 + 1) / 30, pct = max(0, 100 - 10*numTicks)
# Boundary check: 0..89 -> 100, 90..118 -> 100, 119..148 -> 90, ..., 388 -> 10, >= 389 -> 0.

def swap_decay_start_epoch() -> Nat:
  90n

def swap_decay_tick_offset() -> Nat:
  1n

def swap_zero_on_claim() -> Bool:
  True{}

def swap_decay_go(before_start: Bool, e: Nat) -> Nat:
  match before_start:
    case True{}:
      100n
    case False{}:
      num_ticks = Nat.div(Nat.add(swap_decay_tick_offset(), Nat.sub(e, swap_decay_start_epoch())), 30n)
      Nat.sub(100n, Nat.mul(10n, num_ticks))

def swap_decay_pct(+e: Nat) -> Nat:
  swap_decay_go(Nat.is_lt(e, swap_decay_start_epoch()), e)

def swap_apply_decay(amt: Nat, pct: Nat) -> Nat:
  Nat.div(Nat.mul(amt, pct), 100n)

type SwapEntry is Data:
  SEntry{key_id: Nat, znn: Nat, qsr: Nat}

type SwapStatus is Data:
  SwapOk{}
  SwapErrMissing{}

type SwapRes is Data:
  SRes{status: SwapStatus, out_znn: Nat, out_qsr: Nat, entries: List<&2, SwapEntry>}

def sres_status(r: SwapRes) -> SwapStatus:
  match r:
    case SRes{st, _, _, _}:
      st

def sres_znn(r: SwapRes) -> Nat:
  match r:
    case SRes{_, z, _, _}:
      z

def sres_qsr(r: SwapRes) -> Nat:
  match r:
    case SRes{_, _, q, _}:
      q

def sres_entries(r: SwapRes) -> List<&2, SwapEntry>:
  match r:
    case SRes{_, _, _, es}:
      es

def swap_status_ok(st: SwapStatus) -> Bool:
  match st:
    case SwapOk{}:
      True{}
    case SwapErrMissing{}:
      False{}

def swap_entry_positive(+z: Nat, +q: Nat) -> Bool:
  Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(q, 0n))

def pick_maybe_swap(c: Bool, t: Maybe<&2, SwapEntry>, f: Maybe<&2, SwapEntry>) -> Maybe<&2, SwapEntry>:
  match c:
    case True{}:
      t
    case False{}:
      f

def pick_swap_list(c: Bool, t: List<&2, SwapEntry>, f: List<&2, SwapEntry>) -> List<&2, SwapEntry>:
  match c:
    case True{}:
      t
    case False{}:
      f

def swap_find(es: List<&2, SwapEntry>, +kid: Nat) -> Maybe<&2, SwapEntry>:
  match es:
    case Nil{}:
      None{}
    case SEntry{+k, z, q} <> rest:
      pick_maybe_swap(Nat.is_eq(k, kid), Some{SEntry{k, z, q}}, swap_find(rest, kid))

def swap_put(es: List<&2, SwapEntry>, +kid: Nat, +z: Nat, +q: Nat) -> List<&2, SwapEntry>:
  match es:
    case Nil{}:
      [SEntry{kid, z, q}]
    case SEntry{+k, ez, eq} <> +rest:
      pick_swap_list(Nat.is_eq(k, kid), SEntry{kid, z, q} <> rest, SEntry{k, ez, eq} <> swap_put(rest, kid, z, q))

def swap_update_entry(should_zero: Bool, es: List<&2, SwapEntry>, kid: Nat) -> List<&2, SwapEntry>:
  match should_zero:
    case True{}:
      swap_put(es, kid, 0n, 0n)
    case False{}:
      es

def swap_retrieve_found(
  has_pos: Bool,
  es: List<&2, SwapEntry>,
  kid: Nat,
  z: Nat,
  q: Nat,
  +epoch: Nat
) -> SwapRes:
  match has_pos:
    case False{}:
      SRes{SwapErrMissing{}, 0n, 0n, es}
    case True{}:
      +pct = swap_decay_pct(epoch)
      out_z = swap_apply_decay(z, pct)
      out_q = swap_apply_decay(q, pct)
      es1 = swap_update_entry(swap_zero_on_claim(), es, kid)
      SRes{SwapOk{}, out_z, out_q, es1}

def swap_retrieve_step(
  found: Maybe<&2, SwapEntry>,
  es: List<&2, SwapEntry>,
  kid: Nat,
  epoch: Nat
) -> SwapRes:
  match found:
    case None{}:
      SRes{SwapErrMissing{}, 0n, 0n, es}
    case Some{SEntry{_, +z, +q}}:
      swap_retrieve_found(swap_entry_positive(z, q), es, kid, z, q, epoch)

def swap_retrieve(+es: List<&2, SwapEntry>, +kid: Nat, epoch: Nat) -> SwapRes:
  swap_retrieve_step(swap_find(es, kid), es, kid, epoch)

# =============================================================================
# 2. BridgeContract: Wrap, Unwrap, Redeem, Halt/Cooldown, TimeChallenge, Guardians
# =============================================================================

# --- 2A. WrapToken Accounting (fee + net == amount, owned burn vs unowned lock) ---

def wrap_calc_fee(amt: Nat, fee_pct: Nat, bps: Nat) -> Nat:
  Nat.div(Nat.mul(amt, fee_pct), bps)

def wrap_net_amount(amt: Nat, fee: Nat) -> Nat:
  Nat.sub(amt, fee)

def owned_wrap_burn_amt(amt: Nat, fee: Nat) -> Nat:
  wrap_net_amount(amt, fee)

def unowned_wrap_lock_amt(amt: Nat, fee: Nat) -> Nat:
  amt

type WrapVault is Data:
  WVault{locked: Nat, fees: Nat, burned: Nat}

type WrapResult is Data:
  WRes{fee: Nat, net: Nat, burn_delta: Nat, lock_delta: Nat, vault: WrapVault}

def wres_fee(r: WrapResult) -> Nat:
  match r:
    case WRes{f, _, _, _, _}:
      f

def wres_net(r: WrapResult) -> Nat:
  match r:
    case WRes{_, n, _, _, _}:
      n

def wres_burn_delta(r: WrapResult) -> Nat:
  match r:
    case WRes{_, _, bd, _, _}:
      bd

def wres_lock_delta(r: WrapResult) -> Nat:
  match r:
    case WRes{_, _, _, ld, _}:
      ld

def wres_vault(r: WrapResult) -> WrapVault:
  match r:
    case WRes{_, _, _, _, v}:
      v

def wvault_locked(v: WrapVault) -> Nat:
  match v:
    case WVault{l, _, _}:
      l

def wvault_fees(v: WrapVault) -> Nat:
  match v:
    case WVault{_, f, _}:
      f

def wvault_burned(v: WrapVault) -> Nat:
  match v:
    case WVault{_, _, b}:
      b

def bridge_wrap_apply(owned: Bool, +amt: Nat, +fee: Nat, v: WrapVault) -> WrapResult:
  match owned v:
    case True{} WVault{locked, fees, burned}:
      net = wrap_net_amount(amt, fee)
      +bd = owned_wrap_burn_amt(amt, fee)
      WRes{fee, net, bd, 0n, WVault{locked, Nat.add(fees, fee), Nat.add(burned, bd)}}
    case False{} WVault{locked, fees, burned}:
      net = wrap_net_amount(amt, fee)
      +ld = unowned_wrap_lock_amt(amt, fee)
      WRes{fee, net, 0n, ld, WVault{Nat.add(locked, ld), Nat.add(fees, fee), burned}}

def bridge_wrap(owned: Bool, +amt: Nat, fee_pct: Nat, bps: Nat, v: WrapVault) -> WrapResult:
  fee = wrap_calc_fee(amt, fee_pct, bps)
  bridge_wrap_apply(owned, amt, fee, v)

# --- 2B. CanPerformAction: Security, Halt, & Unhalt Cooldown (spec/07 §5.2) ---

def min_guardians() -> Nat:
  5n

def unhalt_cooldown_passed(unhalted_at: Nat, unhalt_dur: Nat, frontier_h: Nat) -> Bool:
  Nat.is_lt(Nat.add(unhalted_at, unhalt_dur), frontier_h)

def bridge_can_perform_action(
  initialized: Bool,
  num_guardians: Nat,
  halted: Bool,
  unhalted_at: Nat,
  unhalt_dur: Nat,
  frontier_h: Nat,
  orch_ok: Bool
) -> Bool:
  Bool.and(initialized,
    Bool.and(Nat.is_le(min_guardians(), num_guardians),
      Bool.and(Bool.not(halted),
        Bool.and(unhalt_cooldown_passed(unhalted_at, unhalt_dur, frontier_h), orch_ok))))

# --- 2C. Unwrap (txHash, logIndex) Uniqueness & Redeem Lifecycle ---

type UnwrapRec is Data:
  URec{
    tx_hash: Nat,
    log_idx: Nat,
    reg_h: Nat,
    amt: Nat,
    owned: Bool,
    redeemed: Bool,
    revoked: Bool,
    req_zts: Nat,
    req_addr: Nat
  }

type BridgeStatus is Data:
  BOk{}
  BErrHalted{}
  BErrDuplicate{}
  BErrMissing{}
  BErrInvalidAmount{}
  BErrAlreadyRedeemed{}
  BErrRevoked{}
  BErrPairRejected{}
  BErrDelayNotElapsed{}
  BErrInsufficientVault{}

type BridgeState is Data:
  BState{unwraps: List<&2, UnwrapRec>, locked: Nat}

type BridgeRes is Data:
  BRes{status: BridgeStatus, paid: Nat, state: BridgeState}

def bres_status(r: BridgeRes) -> BridgeStatus:
  match r:
    case BRes{st, _, _}:
      st

def bres_paid(r: BridgeRes) -> Nat:
  match r:
    case BRes{_, p, _}:
      p

def bres_state(r: BridgeRes) -> BridgeState:
  match r:
    case BRes{_, _, bs}:
      bs

def bstate_unwraps(bs: BridgeState) -> List<&2, UnwrapRec>:
  match bs:
    case BState{us, _}:
      us

def bstate_locked(bs: BridgeState) -> Nat:
  match bs:
    case BState{_, l}:
      l

def bstatus_ok(st: BridgeStatus) -> Bool:
  match st:
    case BOk{}:
      True{}
    case _:
      False{}

def unwrap_key_eq(tx1: Nat, li1: Nat, tx2: Nat, li2: Nat) -> Bool:
  Bool.and(Nat.is_eq(tx1, tx2), Nat.is_eq(li1, li2))

def pick_maybe_unwrap(c: Bool, t: Maybe<&2, UnwrapRec>, f: Maybe<&2, UnwrapRec>) -> Maybe<&2, UnwrapRec>:
  match c:
    case True{}:
      t
    case False{}:
      f

def pick_unwrap_list(c: Bool, t: List<&2, UnwrapRec>, f: List<&2, UnwrapRec>) -> List<&2, UnwrapRec>:
  match c:
    case True{}:
      t
    case False{}:
      f

def unwrap_find(us: List<&2, UnwrapRec>, +tx_h: Nat, +log_i: Nat) -> Maybe<&2, UnwrapRec>:
  match us:
    case Nil{}:
      None{}
    case URec{+th, +li, rh, amt, ow, red, rev, rz, ra} <> rest:
      pick_maybe_unwrap(unwrap_key_eq(th, li, tx_h, log_i), Some{URec{th, li, rh, amt, ow, red, rev, rz, ra}}, unwrap_find(rest, tx_h, log_i))

def unwrap_set_flags(
  us: List<&2, UnwrapRec>,
  +tx_h: Nat,
  +log_i: Nat,
  +new_red: Bool,
  +new_rev: Bool
) -> List<&2, UnwrapRec>:
  match us:
    case Nil{}:
      Nil{}
    case URec{+th, +li, +rh, +amt, +ow, red, rev, +rz, +ra} <> +rest:
      pick_unwrap_list(
        unwrap_key_eq(th, li, tx_h, log_i),
        URec{th, li, rh, amt, ow, new_red, new_rev, rz, ra} <> rest,
        URec{th, li, rh, amt, ow, red, rev, rz, ra} <> unwrap_set_flags(rest, tx_h, log_i, new_red, new_rev))

def bridge_unwrap_check_dup(
  found: Maybe<&2, UnwrapRec>,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool,
  req_zts: Nat,
  req_addr: Nat
) -> BridgeRes:
  match found:
    case Some{_}:
      BRes{BErrDuplicate{}, 0n, BState{us, locked}}
    case None{}:
      BRes{BOk{}, 0n, BState{URec{tx_h, log_i, reg_h, amt, owned, False{}, False{}, req_zts, req_addr} <> us, locked}}

def bridge_unwrap_check_amt(
  amt_ok: Bool,
  +us: List<&2, UnwrapRec>,
  locked: Nat,
  +tx_h: Nat,
  +log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool,
  req_zts: Nat,
  req_addr: Nat
) -> BridgeRes:
  match amt_ok:
    case False{}:
      BRes{BErrInvalidAmount{}, 0n, BState{us, locked}}
    case True{}:
      bridge_unwrap_check_dup(unwrap_find(us, tx_h, log_i), us, locked, tx_h, log_i, reg_h, amt, owned, req_zts, req_addr)

def bridge_unwrap_pair(
  can_act: Bool,
  bs: BridgeState,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  +amt: Nat,
  owned: Bool,
  req_zts: Nat,
  req_addr: Nat
) -> BridgeRes:
  match can_act:
    case False{}:
      BRes{BErrHalted{}, 0n, bs}
    case True{}:
      match bs:
        case BState{us, locked}:
          bridge_unwrap_check_amt(Nat.is_gt(amt, 0n), us, locked, tx_h, log_i, reg_h, amt, owned, req_zts, req_addr)

def bridge_unwrap(
  can_act: Bool,
  bs: BridgeState,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool
) -> BridgeRes:
  bridge_unwrap_pair(can_act, bs, tx_h, log_i, reg_h, amt, owned, 0n, 0n)

def bridge_revoke_step(
  found: Maybe<&2, UnwrapRec>,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat
) -> BridgeRes:
  match found:
    case None{}:
      BRes{BErrMissing{}, 0n, BState{us, locked}}
    case Some{URec{_, _, _, _, _, red, _, _, _}}:
      BRes{BOk{}, 0n, BState{unwrap_set_flags(us, tx_h, log_i, red, True{}), locked}}

def bridge_revoke_unwrap(bs: BridgeState, +tx_h: Nat, +log_i: Nat) -> BridgeRes:
  match bs:
    case BState{+us, locked}:
      bridge_revoke_step(unwrap_find(us, tx_h, log_i), us, locked, tx_h, log_i)

def redeem_delay_ok(reg_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:
  Nat.is_le(Nat.add(reg_h, delay), frontier_h)

def redeem_unrevoked_ok(revoked: Bool) -> Bool:
  Bool.not(revoked)

def redeem_mark_redeemed() -> Bool:
  True{}

# Bridge.Redeem token-pair matching and Redeemable gate (bridge/methods.go:541-559):
# requires exact (TokenStandard, TokenAddress) pair match AND pair.Redeemable == true.
def bridge_redeem_pair_match(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat) -> Bool:
  Bool.and(Nat.is_eq(req_zts, pair_zts), Nat.is_eq(req_addr, pair_addr))

def bridge_redeem_pair_check(req_zts: Nat, req_addr: Nat, pair_zts: Nat, pair_addr: Nat, redeemable: Bool) -> Bool:
  Bool.and(bridge_redeem_pair_match(req_zts, req_addr, pair_zts, pair_addr), redeemable)

def bridge_redeem_vault(
  has_bal: Bool,
  us: List<&2, UnwrapRec>,
  +locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  +amt: Nat,
  rev: Bool
) -> BridgeRes:
  match has_bal:
    case False{}:
      BRes{BErrInsufficientVault{}, 0n, BState{us, locked}}
    case True{}:
      us1 = unwrap_set_flags(us, tx_h, log_i, redeem_mark_redeemed(), rev)
      BRes{BOk{}, amt, BState{us1, Nat.sub(locked, amt)}}

def bridge_redeem_payout(
  owned: Bool,
  us: List<&2, UnwrapRec>,
  +locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  +amt: Nat,
  rev: Bool
) -> BridgeRes:
  match owned:
    case True{}:
      us1 = unwrap_set_flags(us, tx_h, log_i, redeem_mark_redeemed(), rev)
      BRes{BOk{}, amt, BState{us1, locked}}
    case False{}:
      bridge_redeem_vault(Nat.is_le(amt, locked), us, locked, tx_h, log_i, amt, rev)

def bridge_redeem_check_delay(
  delay_ok: Bool,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  amt: Nat,
  owned: Bool,
  rev: Bool
) -> BridgeRes:
  match delay_ok:
    case False{}:
      BRes{BErrDelayNotElapsed{}, 0n, BState{us, locked}}
    case True{}:
      bridge_redeem_payout(owned, us, locked, tx_h, log_i, amt, rev)

def bridge_redeem_check_pair(
  pair_ok: Bool,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool,
  rev: Bool,
  frontier_h: Nat,
  delay: Nat
) -> BridgeRes:
  match pair_ok:
    case False{}:
      BRes{BErrPairRejected{}, 0n, BState{us, locked}}
    case True{}:
      bridge_redeem_check_delay(redeem_delay_ok(reg_h, delay, frontier_h), us, locked, tx_h, log_i, amt, owned, rev)

def bridge_redeem_check_rev(
  unrev_ok: Bool,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool,
  rev: Bool,
  req_zts: Nat,
  req_addr: Nat,
  frontier_h: Nat,
  delay: Nat,
  pair_zts: Nat,
  pair_addr: Nat,
  pair_redeemable: Bool
) -> BridgeRes:
  match unrev_ok:
    case False{}:
      BRes{BErrRevoked{}, 0n, BState{us, locked}}
    case True{}:
      bridge_redeem_check_pair(
        bridge_redeem_pair_check(req_zts, req_addr, pair_zts, pair_addr, pair_redeemable),
        us, locked, tx_h, log_i, reg_h, amt, owned, rev, frontier_h, delay)

def bridge_redeem_check_red(
  red: Bool,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  reg_h: Nat,
  amt: Nat,
  owned: Bool,
  +rev: Bool,
  req_zts: Nat,
  req_addr: Nat,
  frontier_h: Nat,
  delay: Nat,
  pair_zts: Nat,
  pair_addr: Nat,
  pair_redeemable: Bool
) -> BridgeRes:
  match red:
    case True{}:
      BRes{BErrAlreadyRedeemed{}, 0n, BState{us, locked}}
    case False{}:
      bridge_redeem_check_rev(
        redeem_unrevoked_ok(rev),
        us, locked, tx_h, log_i, reg_h, amt, owned, rev, req_zts, req_addr,
        frontier_h, delay, pair_zts, pair_addr, pair_redeemable)

def bridge_redeem_found(
  found: Maybe<&2, UnwrapRec>,
  us: List<&2, UnwrapRec>,
  locked: Nat,
  tx_h: Nat,
  log_i: Nat,
  frontier_h: Nat,
  delay: Nat,
  pair_zts: Nat,
  pair_addr: Nat,
  pair_redeemable: Bool
) -> BridgeRes:
  match found:
    case None{}:
      BRes{BErrMissing{}, 0n, BState{us, locked}}
    case Some{URec{_, _, reg_h, amt, owned, red, rev, req_zts, req_addr}}:
      bridge_redeem_check_red(
        red, us, locked, tx_h, log_i, reg_h, amt, owned, rev, req_zts, req_addr,
        frontier_h, delay, pair_zts, pair_addr, pair_redeemable)

def bridge_redeem_with_pair(
  can_act: Bool,
  bs: BridgeState,
  +tx_h: Nat,
  +log_i: Nat,
  frontier_h: Nat,
  delay: Nat,
  pair_zts: Nat,
  pair_addr: Nat,
  pair_redeemable: Bool
) -> BridgeRes:
  match can_act:
    case False{}:
      BRes{BErrHalted{}, 0n, bs}
    case True{}:
      match bs:
        case BState{+us, locked}:
          bridge_redeem_found(unwrap_find(us, tx_h, log_i), us, locked, tx_h, log_i, frontier_h, delay, pair_zts, pair_addr, pair_redeemable)

def bridge_redeem(
  can_act: Bool,
  bs: BridgeState,
  tx_h: Nat,
  log_i: Nat,
  frontier_h: Nat,
  delay: Nat
) -> BridgeRes:
  bridge_redeem_with_pair(can_act, bs, tx_h, log_i, frontier_h, delay, 0n, 0n, True{})

# --- 2D. Two-Step Governance TimeChallenge (strict `<`, spec/07 §5.2) ---

type ChallengeState is Data:
  CState{active_hash: Nat, start_h: Nat}

type TCStatus is Data:
  TCStarted{}
  TCNotDue{}
  TCExecuted{}

type TCRes is Data:
  TCOk{status: TCStatus, state: ChallengeState}

def tcres_status(r: TCRes) -> TCStatus:
  match r:
    case TCOk{st, _}:
      st

def tcres_state(r: TCRes) -> ChallengeState:
  match r:
    case TCOk{_, cs}:
      cs

def cstate_hash(cs: ChallengeState) -> Nat:
  match cs:
    case CState{h, _}:
      h

def cstate_start(cs: ChallengeState) -> Nat:
  match cs:
    case CState{_, sh}:
      sh

def time_challenge_due(start_h: Nat, delay: Nat, frontier_h: Nat) -> Bool:
  Nat.is_lt(Nat.add(start_h, delay), frontier_h)

def time_challenge_check_due(due: Bool, active_h: Nat, +start_h: Nat) -> TCRes:
  match due:
    case False{}:
      TCOk{TCNotDue{}, CState{active_h, start_h}}
    case True{}:
      TCOk{TCExecuted{}, CState{0n, start_h}}

def time_challenge_match(
  same_hash: Bool,
  active_h: Nat,
  +start_h: Nat,
  params_hash: Nat,
  delay: Nat,
  +frontier_h: Nat
) -> TCRes:
  match same_hash:
    case False{}:
      TCOk{TCStarted{}, CState{params_hash, frontier_h}}
    case True{}:
      time_challenge_check_due(time_challenge_due(start_h, delay, frontier_h), active_h, start_h)

def time_challenge_step(
  cs: ChallengeState,
  +params_hash: Nat,
  delay: Nat,
  frontier_h: Nat
) -> TCRes:
  match cs:
    case CState{+ah, sh}:
      time_challenge_match(
        Bool.and(Nat.is_gt(ah, 0n), Nat.is_eq(ah, params_hash)),
        ah, sh, params_hash, delay, frontier_h)

# --- 2E. Guardian Emergency Strict Majority (votes > N/2, spec/07 §5.2 #13) ---

def guardian_votes_exceed_half(votes: Nat, num_guardians: Nat) -> Bool:
  Nat.is_lt(Nat.div(num_guardians, 2n), votes)

def guardian_majority_reached(votes: Nat, +num_guardians: Nat) -> Bool:
  Bool.and(Nat.is_le(min_guardians(), num_guardians), guardian_votes_exceed_half(votes, num_guardians))

# =============================================================================
# 3. LiquidityContract: Tuple BPS, 1x..12x Weights, Distribution, Legacy & Post-Spork Update
# =============================================================================

# --- 3A. SetTokenTuple BPS Validation (spec/07 §6) ---

def tuple_validate_pre_dp(pcts: List<&2, Nat>, bps: Nat, mod_cap: Nat) -> Bool:
  Nat.is_eq(Nat.mod(sum_list(pcts), mod_cap), bps)

def tuple_validate_post_dp(+pcts: List<&2, Nat>, +bps: Nat, mod_cap: Nat) -> Bool:
  Bool.and(all_le(pcts, bps), Nat.is_eq(sum_list(pcts), bps))

def tuple_validate_one(is_dp: Bool, pcts: List<&2, Nat>, bps: Nat, mod_cap: Nat) -> Bool:
  match is_dp pcts:
    case _ Nil{}:
      True{}
    case True{} h <> t:
      tuple_validate_post_dp(h <> t, bps, mod_cap)
    case False{} h <> t:
      tuple_validate_pre_dp(h <> t, bps, mod_cap)

def validate_liquidity_tuples(
  +is_dp: Bool,
  znn_pcts: List<&2, Nat>,
  qsr_pcts: List<&2, Nat>,
  +bps: Nat,
  +mod_cap: Nat
) -> Bool:
  Bool.and(
    tuple_validate_one(is_dp, znn_pcts, bps, mod_cap),
    tuple_validate_one(is_dp, qsr_pcts, bps, mod_cap))

# --- 3B. Linear 1x..12x Liquidity Stake Weights & Pro-Rata Distribution ---

def liq_months_valid(+months: Nat) -> Bool:
  Bool.and(Nat.is_le(1n, months), Nat.is_le(months, 12n))

def liq_weighted_amount(amt: Nat, months: Nat) -> Nat:
  Nat.mul(amt, months)

def liq_share_of(pool: Nat, w: Nat, total_w: Nat) -> Nat:
  match total_w:
    case 0n:
      0n
    case 1n+tp:
      Nat.div(Nat.mul(pool, w), 1n+tp)

def liq_distribute_go(+pool: Nat, +total_w: Nat, ws: List<&2, Nat>) -> List<&2, Nat>:
  match ws:
    case Nil{}:
      Nil{}
    case w <> rest:
      liq_share_of(pool, w, total_w) <> liq_distribute_go(pool, total_w, rest)

def liq_distribute(pool: Nat, +ws: List<&2, Nat>) -> List<&2, Nat>:
  liq_distribute_go(pool, sum_list(ws), ws)

def liq_unallocated_remainder(+pool: Nat, ws: List<&2, Nat>) -> Nat:
  Nat.sub(pool, sum_list(liq_distribute(pool, ws)))

# --- 3C. Legacy Liquidity.Update() 11th-Epoch Skip vs Post-Spork 1-Epoch Cap ---

type LegacyUpdateRes is Data:
  LURes{last_ep: Nat, emitted_blocks: Nat, paid_epochs: Nat, skipped_epochs: Nat}

def lures_last_ep(r: LegacyUpdateRes) -> Nat:
  match r:
    case LURes{le, _, _, _}:
      le

def lures_emitted_blocks(r: LegacyUpdateRes) -> Nat:
  match r:
    case LURes{_, eb, _, _}:
      eb

def lures_paid(r: LegacyUpdateRes) -> Nat:
  match r:
    case LURes{_, _, p, _}:
      p

def lures_skipped(r: LegacyUpdateRes) -> Nat:
  match r:
    case LURes{_, _, _, s}:
      s

def pick_lures(c: Bool, t: LegacyUpdateRes, f: LegacyUpdateRes) -> LegacyUpdateRes:
  match c:
    case True{}:
      t
    case False{}:
      f

def legacy_liq_check_before_advance() -> Bool:
  False{}

def legacy_liq_update_go(
  rem: Nat,
  +last_ep: Nat,
  +emitted_blocks: Nat,
  +paid: Nat,
  +skipped: Nat
) -> LegacyUpdateRes:
  match rem:
    case 0n:
      LURes{last_ep, emitted_blocks, paid, skipped}
    case 1n+rp:
      pick_lures(
        Nat.is_le(20n, emitted_blocks),
        pick_lures(
          legacy_liq_check_before_advance(),
          LURes{last_ep, emitted_blocks, paid, skipped},
          LURes{1n+last_ep, emitted_blocks, paid, 1n+skipped}),
        legacy_liq_update_go(rp, 1n+last_ep, Nat.add(2n, emitted_blocks), 1n+paid, skipped))

def legacy_liq_update(due_epochs: Nat, last_ep: Nat) -> LegacyUpdateRes:
  legacy_liq_update_go(due_epochs, last_ep, 0n, 0n, 0n)

type PostSporkLiqRes is Data:
  PSLRes{last_ep: Nat, paid_epochs: Nat, skipped_epochs: Nat, user_paid: Nat, contract_minted: Nat}

def psl_last_ep(r: PostSporkLiqRes) -> Nat:
  match r:
    case PSLRes{le, _, _, _, _}:
      le

def psl_paid(r: PostSporkLiqRes) -> Nat:
  match r:
    case PSLRes{_, p, _, _, _}:
      p

def psl_skipped(r: PostSporkLiqRes) -> Nat:
  match r:
    case PSLRes{_, _, s, _, _}:
      s

def psl_user_paid(r: PostSporkLiqRes) -> Nat:
  match r:
    case PSLRes{_, _, _, up, _}:
      up

def psl_contract_minted(r: PostSporkLiqRes) -> Nat:
  match r:
    case PSLRes{_, _, _, _, cm}:
      cm

def post_spork_liq_settle_one(is_halted: Bool, last_ep: Nat, +pool: Nat, ws: List<&2, Nat>) -> PostSporkLiqRes:
  match is_halted:
    case True{}:
      PSLRes{1n+last_ep, 1n, 0n, 0n, pool}
    case False{}:
      +up = sum_list(liq_distribute(pool, ws))
      PSLRes{1n+last_ep, 1n, 0n, up, Nat.sub(pool, up)}

def post_spork_liq_update(due_epochs: Nat, is_halted: Bool, last_ep: Nat, pool: Nat, ws: List<&2, Nat>) -> PostSporkLiqRes:
  match due_epochs:
    case 0n:
      PSLRes{last_ep, 0n, 0n, 0n, 0n}
    case 1n+_:
      post_spork_liq_settle_one(is_halted, last_ep, pool, ws)

# =============================================================================
# 4. End-to-End Concrete Verification Story
# =============================================================================

def story_bridge_swap() -> Bool:
  # 1. Swap claim-once & decay boundaries (118->100, 119->90, 388->10, 389->0)
  es0 = {[SEntry{1n, 200n, 100n}] : List<&2, SwapEntry>}
  +r1 = swap_retrieve(es0, 1n, 119n)
  +r2 = swap_retrieve(sres_entries(r1), 1n, 119n)
  s_ok = Bool.and(
    Bool.and(swap_status_ok(sres_status(r1)), Bool.and(Nat.is_eq(sres_znn(r1), 180n), Nat.is_eq(sres_qsr(r1), 90n))),
    Bool.and(Bool.not(swap_status_ok(sres_status(r2))),
      Bool.and(Nat.is_eq(swap_decay_pct(118n), 100n),
        Bool.and(Nat.is_eq(swap_decay_pct(388n), 10n), Nat.is_eq(swap_decay_pct(389n), 0n)))))

  # 2. Bridge wrap (owned vs unowned), unwrap uniqueness, redeem delay & once, cooldown, TimeChallenge, guardians
  +wo = bridge_wrap(True{}, 100n, 5n, 100n, WVault{0n, 0n, 0n})
  +wu = bridge_wrap(False{}, 100n, 5n, 100n, WVault{0n, 0n, 0n})
  w_ok = Bool.and(
    Bool.and(Nat.is_eq(wres_fee(wo), 5n), Bool.and(Nat.is_eq(wres_net(wo), 95n), Nat.is_eq(wvault_burned(wres_vault(wo)), 95n))),
    Bool.and(Nat.is_eq(wvault_locked(wres_vault(wu)), 100n), Nat.is_eq(wvault_burned(wres_vault(wu)), 0n)))

  bs0 = {BState{Nil{}, 100n} : BridgeState}
  +u1 = bridge_unwrap(True{}, bs0, 7n, 0n, 10n, 60n, False{})
  +u_dup = bridge_unwrap(True{}, bres_state(u1), 7n, 0n, 10n, 60n, False{})
  +u_diff = bridge_unwrap(True{}, bres_state(u1), 7n, 1n, 10n, 40n, False{})
  +rd_early = bridge_redeem(True{}, bres_state(u_diff), 7n, 0n, 14n, 5n)
  +rd_ok = bridge_redeem(True{}, bres_state(u_diff), 7n, 0n, 15n, 5n)
  +rd_twice = bridge_redeem(True{}, bres_state(rd_ok), 7n, 0n, 20n, 5n)
  br_ok = Bool.and(
    Bool.and(bstatus_ok(bres_status(u1)), Bool.not(bstatus_ok(bres_status(u_dup)))),
    Bool.and(bstatus_ok(bres_status(u_diff)),
      Bool.and(Bool.not(bstatus_ok(bres_status(rd_early))),
        Bool.and(Bool.and(bstatus_ok(bres_status(rd_ok)), Nat.is_eq(bstate_locked(bres_state(rd_ok)), 40n)),
          Bool.not(bstatus_ok(bres_status(rd_twice)))))))

  # 3. Cooldown, TimeChallenge strict <, Guardian strict majority
  g_ok = Bool.and(
    Bool.and(Bool.not(bridge_can_perform_action(True{}, 5n, False{}, 10n, 5n, 15n, True{})),
      bridge_can_perform_action(True{}, 5n, False{}, 10n, 5n, 16n, True{})),
    Bool.and(Bool.not(guardian_majority_reached(3n, 6n)), guardian_majority_reached(4n, 6n)))

  # 4. Liquidity post-DP bps, 1x..12x weights, legacy 11th-epoch skip
  +lu = legacy_liq_update(12n, 0n)
  l_ok = Bool.and(
    Bool.and(validate_liquidity_tuples(True{}, [60n, 40n], [50n, 50n], 100n, 256n),
      Bool.not(validate_liquidity_tuples(True{}, [200n, 156n], [100n], 100n, 256n))),
    Bool.and(Nat.is_eq(lures_last_ep(lu), 11n),
      Bool.and(Nat.is_eq(lures_paid(lu), 10n), Nat.is_eq(lures_skipped(lu), 1n))))

  Bool.and(s_ok, Bool.and(w_ok, Bool.and(br_ok, Bool.and(g_ok, l_ok))))

# =============================================================================
# 5. PR #359 Guards: Overflow-Safe TimeChallenge & Redeem Pair-Match
# =============================================================================

# Overflow-safe TimeChallenge not-due predicate matching abi_common/methods.go:178:
#   frontier.Height <= info.ChallengeStartHeight || frontier.Height-info.ChallengeStartHeight <= delay
def tc_not_due_safe(+fh: Nat, +start_h: Nat, delay: Nat) -> Bool:
  Bool.or(Nat.is_le(fh, start_h), Nat.is_le(Nat.sub(fh, start_h), delay))

# Naive uint64-wrapping addition comparison vulnerable when start_h + delay >= mod_w:
def tc_not_due_u64_wrap(mod_w: Nat, fh: Nat, start_h: Nat, delay: Nat) -> Bool:
  Nat.is_le(fh, Nat.mod(Nat.add(start_h, delay), mod_w))

# Guarded wrapper accepting mod_w so PR #359 wrap-regression mutants can swap in tc_not_due_u64_wrap.
def tc_not_due_guarded(mod_w: Nat, fh: Nat, start_h: Nat, delay: Nat) -> Bool:
  tc_not_due_safe(fh, start_h, delay)

# Bounded-width TimeChallenge state-machine transition wired directly to tc_not_due_guarded.
def time_challenge_match_bounded(
  same_hash: Bool,
  mod_w: Nat,
  active_h: Nat,
  +start_h: Nat,
  params_hash: Nat,
  delay: Nat,
  +frontier_h: Nat
) -> TCRes:
  match same_hash:
    case False{}:
      TCOk{TCStarted{}, CState{params_hash, frontier_h}}
    case True{}:
      time_challenge_check_due(Bool.not(tc_not_due_guarded(mod_w, frontier_h, start_h, delay)), active_h, start_h)

def time_challenge_step_bounded(
  mod_w: Nat,
  cs: ChallengeState,
  +params_hash: Nat,
  delay: Nat,
  frontier_h: Nat
) -> TCRes:
  match cs:
    case CState{+ah, sh}:
      time_challenge_match_bounded(
        Bool.and(Nat.is_gt(ah, 0n), Nat.is_eq(ah, params_hash)),
        mod_w, ah, sh, params_hash, delay, frontier_h)
