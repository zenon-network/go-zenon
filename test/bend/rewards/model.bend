import Base
import ../common/arith.bend as Arith

# Phase 4B Pure Bend 2.0.40 Formal Model: `test/bend/rewards/model.bend`
#
# Models all 8 reward & embedded-contract accounting subsystems from
# spec/09 §3.5 (`rewards`) and spec/06 (§1 ABICommon, §3 Pillar, §5 Sentinel, §6 Stake):
#   1. ZNN & QSR emission schedules (`NetworkZnnRewardConfig`, `NetworkQsrRewardConfig`)
#      and per-contract pool shares (50%+24%+13%+13% ZNN, 25%+25%+50% QSR).
#   2. Zero-lock delegation weight conservation & per-epoch 288-tick snapshot isolation.
#   3. `EpochRewardTermsSpork`: unsettled-epoch protection (`currentEpoch + 1`),
#      baseline at epoch 0, and strict-below-governing pruning.
#   4. Pillar two-pool (`BlockReward` + `DelegationReward`) split, `giveBlock`/`giveDelegate`,
#      and zero-backer fallback to `RewardWithdrawAddress`.
#   5. Sentinel strict `> 90%` uptime (`day_secs * 90 < (end - start) * 100`),
#      equal-share distribution, and revoked re-registration refusal.
#   6. Stake duration weighting `((9 + months) * Amount) / 10`, epoch share distribution,
#      and post-DP vs pre-DP zero-sum pruning.
#   7. `MaxRewardEpochsPerCall = 50` post-DP cap & update height/epoch delay guards.
#   8. Isolated per-contract `CollectReward` claim-once & `addReward(0,0)` persistence.
#
# Strict Bend 2.0.40 discipline:
#   - Zero escape hatches, zero holes, zero mutual recursion.
#   - Strict left-to-right structural termination.
#   - All 31 witnessed mutant hooks are isolated single-occurrence defs.

# =============================================================================
# Section 0: Basic Total Helpers
# =============================================================================

def nat_min_step(le: Bool, a: Nat, b: Nat) -> Nat:
  match le:
    case True{}:
      a
    case False{}:
      b

def nat_min(+a: Nat, +b: Nat) -> Nat:
  nat_min_step(Nat.is_le(a, b), a, b)

def nat_max_step(le: Bool, a: Nat, b: Nat) -> Nat:
  match le:
    case True{}:
      b
    case False{}:
      a

def nat_max(+a: Nat, +b: Nat) -> Nat:
  nat_max_step(Nat.is_le(a, b), a, b)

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

def sum_nats(xs: List<&2, Nat>) -> Nat:
  match xs:
    case Nil{}:
      0n
    case h <> t:
      Nat.add(h, sum_nats(t))

def all_le_nat(xs: List<&2, Nat>, +cap: Nat) -> Bool:
  match xs:
    case Nil{}:
      True{}
    case h <> t:
      Bool.and(Nat.is_le(h, cap), all_le_nat(t, cap))

# =============================================================================
# Section 1: ZNN & QSR Emission Schedule & Per-Contract Pool Shares
# =============================================================================
# NetworkZnnRewardConfig (11 entries, units of 1,440 ZNN = 144_000_000_000):
#   ticks 0..10+: [10, 6, 5, 7, 5, 4, 7, 4, 3, 7, 3]
#   (exact ZNN/epoch = units * 1,440 ZNN: 14400, 8640, 7200, 10080, ..., 4320)
# NetworkQsrRewardConfig (8 entries, units of 5,000 QSR = 500_000_000_000):
#   ticks 0..7+:  [4, 4, 4, 4, 3, 3, 3, 1]
#   (exact QSR/epoch = units * 5,000 QSR: 20000, ..., 15000, ..., 5000)

# Mutant 1 hook: znn-tail-emission-zeroed
def znn_tail_units() -> Nat:
  3n

# Mutant 2 hook: qsr-tail-emission-inflated
def qsr_tail_units() -> Nat:
  1n

# Mutant 3 hook: znn-shares-exceed-100pct
def znn_sentinel_pct() -> Nat:
  13n

# Mutant 4 hook: qsr-shares-exceed-100pct
def qsr_stake_pct() -> Nat:
  50n

# Mutant 5 hook: pillar-per-mom-uses-ceil-div
def per_mom_div(pool: Nat, +m: Nat) -> Nat:
  Nat.div(pool, m)

def epoch_to_reward_tick(e: Nat) -> Nat:
  Nat.div(e, 30n)

def znn_units_at_tick(t: Nat) -> Nat:
  match t:
    case 0n:
      10n
    case 1n:
      6n
    case 2n:
      5n
    case 3n:
      7n
    case 4n:
      5n
    case 5n:
      4n
    case 6n:
      7n
    case 7n:
      4n
    case 8n:
      3n
    case 9n:
      7n
    case 10n+_:
      znn_tail_units()

def znn_epoch_units(e: Nat) -> Nat:
  znn_units_at_tick(epoch_to_reward_tick(e))

def qsr_units_at_tick(t: Nat) -> Nat:
  match t:
    case 0n:
      4n
    case 1n:
      4n
    case 2n:
      4n
    case 3n:
      4n
    case 4n:
      3n
    case 5n:
      3n
    case 6n:
      3n
    case 7n+_:
      qsr_tail_units()

def qsr_epoch_units(e: Nat) -> Nat:
  qsr_units_at_tick(epoch_to_reward_tick(e))

def znn_pillar_prod_pool(z: Nat) -> Nat:
  Nat.div(Nat.mul(z, 50n), 100n)

def znn_pillar_deleg_pool(z: Nat) -> Nat:
  Nat.div(Nat.mul(z, 24n), 100n)

def znn_sentinel_pool(z: Nat) -> Nat:
  Nat.div(Nat.mul(z, znn_sentinel_pct()), 100n)

def znn_liquidity_pool(z: Nat) -> Nat:
  Nat.div(Nat.mul(z, 13n), 100n)

def pillar_prod_per_mom(z: Nat, +moms: Nat) -> Nat:
  per_mom_div(znn_pillar_prod_pool(z), moms)

def pillar_deleg_per_mom(z: Nat, +moms: Nat) -> Nat:
  per_mom_div(znn_pillar_deleg_pool(z), moms)

def qsr_sentinel_pool(q: Nat) -> Nat:
  Nat.div(Nat.mul(q, 25n), 100n)

def qsr_liquidity_pool(q: Nat) -> Nat:
  Nat.div(Nat.mul(q, 25n), 100n)

def qsr_stake_pool(q: Nat) -> Nat:
  Nat.div(Nat.mul(q, qsr_stake_pct()), 100n)

def znn_cum_units(+n: Nat) -> Nat:
  match n:
    case 0n:
      0n
    case 1n+np:
      Nat.add(znn_cum_units(np), znn_epoch_units(np))

def qsr_cum_units(+n: Nat) -> Nat:
  match n:
    case 0n:
      0n
    case 1n+np:
      Nat.add(qsr_cum_units(np), qsr_epoch_units(np))

# =============================================================================
# Section 2: Zero-Lock Delegation Weight & Per-Epoch 288-Tick Snapshot Isolation
# =============================================================================

type DelegAcct is Data:
  DAcct{addr: Nat, znn: Nat, deleg: Maybe<&2, Nat>}

type BackerEpochRow is Data:
  BRow{backer: Nat, tick_ws: List<&2, Nat>}

type DelegState is Data:
  DState{live: List<&2, DelegAcct>, snap: List<&2, BackerEpochRow>}

# Mutant 6 hook: delegation-locks-znn-balance
def delegate_keep_bal(b: Nat) -> Nat:
  b

# Mutant 7 hook: delegation-counts-undelegated-znn
def deleg_weight_when_none(b: Nat) -> Nat:
  0n

# Mutant 8 hook: undelegate-wipes-past-epoch-snapshot
def undelegate_preserves_snap() -> Bool:
  True{}

# Mutant 9 hook: epoch-backer-avg-uses-ceil
def backer_avg_div(s: Nat, +n: Nat) -> Nat:
  Nat.div(s, n)

def acct_has(accts: List<&2, DelegAcct>, +a: Nat) -> Bool:
  match accts:
    case Nil{}:
      False{}
    case DAcct{k, _, _} <> rest:
      Bool.or(Nat.is_eq(k, a), acct_has(rest, a))

def acct_bal(accts: List<&2, DelegAcct>, +a: Nat) -> Nat:
  match accts:
    case Nil{}:
      0n
    case DAcct{k, z, _} <> rest:
      pick_nat(Nat.is_eq(k, a), z, acct_bal(rest, a))

def total_znn_supply(accts: List<&2, DelegAcct>) -> Nat:
  match accts:
    case Nil{}:
      0n
    case DAcct{_, z, _} <> rest:
      Nat.add(z, total_znn_supply(rest))

def deleg_amt_if_some(d: Maybe<&2, Nat>, z: Nat) -> Nat:
  match d:
    case None{}:
      0n
    case Some{_}:
      z

def total_delegated_weight(accts: List<&2, DelegAcct>) -> Nat:
  match accts:
    case Nil{}:
      0n
    case DAcct{_, z, d} <> rest:
      Nat.add(deleg_amt_if_some(d, z), total_delegated_weight(rest))

def deleg_amt_for_pillar(d: Maybe<&2, Nat>, z: Nat, p: Nat) -> Nat:
  match d:
    case None{}:
      deleg_weight_when_none(z)
    case Some{dp}:
      pick_nat(Nat.is_eq(dp, p), z, 0n)

def pillar_deleg_weight(accts: List<&2, DelegAcct>, +p: Nat) -> Nat:
  match accts:
    case Nil{}:
      0n
    case DAcct{_, z, d} <> rest:
      Nat.add(deleg_amt_for_pillar(d, z, p), pillar_deleg_weight(rest, p))

def delegate_acct_step(hit: Bool, k: Nat, z: Nat, old_d: Maybe<&2, Nat>, p: Nat) -> DelegAcct:
  match hit:
    case True{}:
      DAcct{k, delegate_keep_bal(z), Some{p}}
    case False{}:
      DAcct{k, z, old_d}

def delegate_acct(accts: List<&2, DelegAcct>, +a: Nat, +p: Nat) -> List<&2, DelegAcct>:
  match accts:
    case Nil{}:
      Nil{}
    case DAcct{+k, z, d} <> rest:
      delegate_acct_step(Nat.is_eq(k, a), k, z, d, p) <> delegate_acct(rest, a, p)

def undelegate_acct_step(hit: Bool, k: Nat, z: Nat, old_d: Maybe<&2, Nat>) -> DelegAcct:
  match hit:
    case True{}:
      DAcct{k, z, None{}}
    case False{}:
      DAcct{k, z, old_d}

def undelegate_acct(accts: List<&2, DelegAcct>, +a: Nat) -> List<&2, DelegAcct>:
  match accts:
    case Nil{}:
      Nil{}
    case DAcct{+k, z, d} <> rest:
      undelegate_acct_step(Nat.is_eq(k, a), k, z, d) <> undelegate_acct(rest, a)

def snap_zero_backer_step(hit: Bool, bk: Nat, ws: List<&2, Nat>) -> BackerEpochRow:
  match hit:
    case True{}:
      BRow{bk, Nil{}}
    case False{}:
      BRow{bk, ws}

def snap_zero_backer(snap: List<&2, BackerEpochRow>, +a: Nat) -> List<&2, BackerEpochRow>:
  match snap:
    case Nil{}:
      Nil{}
    case BRow{+bk, ws} <> rest:
      snap_zero_backer_step(Nat.is_eq(bk, a), bk, ws) <> snap_zero_backer(rest, a)

def snap_on_undelegate(keep: Bool, snap: List<&2, BackerEpochRow>, a: Nat) -> List<&2, BackerEpochRow>:
  match keep:
    case True{}:
      snap
    case False{}:
      snap_zero_backer(snap, a)

def ds_undelegate(ds: DelegState, +a: Nat) -> DelegState:
  match ds:
    case DState{live, snap}:
      DState{undelegate_acct(live, a), snap_on_undelegate(undelegate_preserves_snap(), snap, a)}

def ds_snap(ds: DelegState) -> List<&2, BackerEpochRow>:
  match ds:
    case DState{_, snap}:
      snap

def ds_live(ds: DelegState) -> List<&2, DelegAcct>:
  match ds:
    case DState{live, _}:
      live

def epoch_backer_avg_weight(ws: List<&2, Nat>, +num_ticks: Nat) -> Nat:
  backer_avg_div(sum_nats(ws), num_ticks)

def snap_backer_avg(snap: List<&2, BackerEpochRow>, +bk: Nat, +num_ticks: Nat) -> Nat:
  match snap:
    case Nil{}:
      0n
    case BRow{k, ws} <> rest:
      pick_nat(Nat.is_eq(k, bk), epoch_backer_avg_weight(ws, num_ticks), snap_backer_avg(rest, bk, num_ticks))

def sum_backer_avgs(rows: List<&2, List<&2, Nat>>, +num_ticks: Nat) -> Nat:
  match rows:
    case Nil{}:
      0n
    case ws <> rest:
      Nat.add(epoch_backer_avg_weight(ws, num_ticks), sum_backer_avgs(rest, num_ticks))

def sum_all_rows(rows: List<&2, List<&2, Nat>>) -> Nat:
  match rows:
    case Nil{}:
      0n
    case ws <> rest:
      Nat.add(sum_nats(ws), sum_all_rows(rest))

type LiveDelegOp is Data:
  OpLiveDelegate{addr: Nat, pillar: Nat}
  OpLiveUndelegate{addr: Nat}
  OpLiveCredit{addr: Nat, amt: Nat}
  OpLiveTransfer{from: Nat, to: Nat, amt: Nat}

def credit_acct_nil(a: Nat, amt: Nat) -> List<&2, DelegAcct>:
  match amt:
    case 0n:
      Nil{}
    case 1n+ap:
      [DAcct{a, 1n+ap, None{}}]

def credit_acct_step(hit: Bool, k: Nat, z: Nat, d: Maybe<&2, Nat>, rest: List<&2, DelegAcct>, rec_rest: List<&2, DelegAcct>, amt: Nat) -> List<&2, DelegAcct>:
  match hit:
    case True{}:
      DAcct{k, Nat.add(z, amt), d} <> rest
    case False{}:
      DAcct{k, z, d} <> rec_rest

def credit_acct(accts: List<&2, DelegAcct>, +a: Nat, +amt: Nat) -> List<&2, DelegAcct>:
  match accts:
    case Nil{}:
      credit_acct_nil(a, amt)
    case DAcct{+k, z, d} <> +rest:
      credit_acct_step(Nat.is_eq(k, a), k, z, d, rest, credit_acct(rest, a, amt), amt)

def debit_acct_step(hit: Bool, k: Nat, z: Nat, d: Maybe<&2, Nat>, rest: List<&2, DelegAcct>, rec_rest: List<&2, DelegAcct>, amt: Nat) -> List<&2, DelegAcct>:
  match hit:
    case True{}:
      DAcct{k, Nat.sub(z, amt), d} <> rest
    case False{}:
      DAcct{k, z, d} <> rec_rest

def debit_acct(accts: List<&2, DelegAcct>, +a: Nat, +amt: Nat) -> List<&2, DelegAcct>:
  match accts:
    case Nil{}:
      Nil{}
    case DAcct{+k, z, d} <> +rest:
      debit_acct_step(Nat.is_eq(k, a), k, z, d, rest, debit_acct(rest, a, amt), amt)

def transfer_acct_go(ok: Bool, accts: List<&2, DelegAcct>, +from: Nat, +to: Nat, +amt: Nat) -> List<&2, DelegAcct>:
  match ok:
    case False{}:
      accts
    case True{}:
      credit_acct(debit_acct(accts, from, amt), to, amt)

def transfer_acct(+accts: List<&2, DelegAcct>, +from: Nat, +to: Nat, +amt: Nat) -> List<&2, DelegAcct>:
  transfer_acct_go(Nat.is_le(amt, acct_bal(accts, from)), accts, from, to, amt)

def ds_apply_live_op(op: LiveDelegOp, ds: DelegState) -> DelegState:
  match op:
    case OpLiveDelegate{a, p}:
      match ds:
        case DState{live, snap}:
          DState{delegate_acct(live, a, p), snap}
    case OpLiveUndelegate{a}:
      ds_undelegate(ds, a)
    case OpLiveCredit{a, amt}:
      match ds:
        case DState{live, snap}:
          DState{credit_acct(live, a, amt), snap}
    case OpLiveTransfer{from, to, amt}:
      match ds:
        case DState{live, snap}:
          DState{transfer_acct(live, from, to, amt), snap}

def ds_apply_live_ops(ops: List<&2, LiveDelegOp>, ds: DelegState) -> DelegState:
  match ops:
    case Nil{}:
      ds
    case op <> rest:
      ds_apply_live_ops(rest, ds_apply_live_op(op, ds))

def live_op_credit_amt(op: LiveDelegOp) -> Nat:
  match op:
    case OpLiveDelegate{_, _}:
      0n
    case OpLiveUndelegate{_}:
      0n
    case OpLiveCredit{_, amt}:
      amt
    case OpLiveTransfer{_, _, _}:
      0n

def live_ops_total_credits(ops: List<&2, LiveDelegOp>) -> Nat:
  match ops:
    case Nil{}:
      0n
    case op <> rest:
      Nat.add(live_op_credit_amt(op), live_ops_total_credits(rest))

# =============================================================================
# Section 3: EpochRewardTermsSpork — Unsettled-Epoch Protection & Pruning
# =============================================================================

type TermsPair is Data:
  TPair{gb: Nat, gd: Nat}

type TermRec is Data:
  TRec{eff: Nat, terms: TermsPair}

# Mutant 10 hook: terms-effective-at-current-epoch
def terms_effective_epoch(cur_epoch: Nat) -> Nat:
  1n+cur_epoch

# Mutant 11 hook: terms-skips-baseline-at-zero
def terms_seed_baseline_enabled() -> Bool:
  True{}

# Mutant 12 hook: terms-prune-deletes-governing-record
def terms_prune_keep(eff: Nat, gov_eff: Nat) -> Bool:
  Nat.is_le(gov_eff, eff)

# Mutant 13 hook: terms-resolve-ignores-spork-uses-live
def terms_spork_resolve_enabled() -> Bool:
  True{}

# Mutant 14 hook: terms-accepts-pct-over-100
def terms_max_pct() -> Nat:
  100n

def valid_terms(t: TermsPair) -> Bool:
  match t:
    case TPair{gb, gd}:
      Bool.and(Nat.is_le(gb, terms_max_pct()), Nat.is_le(gd, terms_max_pct()))

def terms_eq(a: TermsPair, b: TermsPair) -> Bool:
  match a b:
    case TPair{gb1, gd1} TPair{gb2, gd2}:
      Bool.and(Nat.is_eq(gb1, gb2), Nat.is_eq(gd1, gd2))

def terms_sorted_from(recs: List<&2, TermRec>, prev_eff: Nat) -> Bool:
  match recs:
    case Nil{}:
      True{}
    case TRec{+e, _} <> rest:
      Bool.and(Nat.is_lt(prev_eff, e), terms_sorted_from(rest, e))

def terms_strictly_sorted(recs: List<&2, TermRec>) -> Bool:
  match recs:
    case Nil{}:
      True{}
    case TRec{e, _} <> rest:
      terms_sorted_from(rest, e)

def terms_head_le(recs: List<&2, TermRec>, u: Nat) -> Bool:
  match recs:
    case Nil{}:
      True{}
    case TRec{e0, _} <> _:
      Nat.is_le(e0, u)

def terms_upsert_step(c: Cmp, e: Nat, t: TermsPair, re: Nat, rt: TermsPair, rest: List<&2, TermRec>, rec_rest: List<&2, TermRec>) -> List<&2, TermRec>:
  match c:
    case LT{}:
      TRec{e, t} <> TRec{re, rt} <> rest
    case EQ{}:
      TRec{e, t} <> rest
    case GT{}:
      TRec{re, rt} <> rec_rest

def terms_upsert(recs: List<&2, TermRec>, +e: Nat, +t: TermsPair) -> List<&2, TermRec>:
  match recs:
    case Nil{}:
      [TRec{e, t}]
    case TRec{+re, +rt} <> +rest:
      terms_upsert_step(Nat.cmp(e, re), e, t, re, rt, rest, terms_upsert(rest, e, t))

def pick_terms_step(le: Bool, found: TermsPair, best: TermsPair) -> TermsPair:
  match le:
    case True{}:
      found
    case False{}:
      best

def resolve_terms_scan(recs: List<&2, TermRec>, +target: Nat, best: TermsPair) -> TermsPair:
  match recs:
    case Nil{}:
      best
    case TRec{e, t} <> rest:
      resolve_terms_scan(rest, target, pick_terms_step(Nat.is_le(e, target), t, best))

def resolve_terms_step(use_spork: Bool, recs: List<&2, TermRec>, cur: TermsPair, target: Nat) -> TermsPair:
  match use_spork:
    case False{}:
      cur
    case True{}:
      resolve_terms_scan(recs, target, cur)

def resolve_terms(spork_active: Bool, recs: List<&2, TermRec>, cur: TermsPair, target: Nat) -> TermsPair:
  resolve_terms_step(Bool.and(spork_active, terms_spork_resolve_enabled()), recs, cur, target)

def pick_maybe_nat_step(le: Bool, e: Nat, best: Maybe<&2, Nat>) -> Maybe<&2, Nat>:
  match le:
    case True{}:
      Some{e}
    case False{}:
      best

def governing_eff_scan(recs: List<&2, TermRec>, +target: Nat, best: Maybe<&2, Nat>) -> Maybe<&2, Nat>:
  match recs:
    case Nil{}:
      best
    case TRec{+e, _} <> rest:
      governing_eff_scan(rest, target, pick_maybe_nat_step(Nat.is_le(e, target), e, best))

def keep_rec_if(keep: Bool, r: TermRec, rest: List<&2, TermRec>) -> List<&2, TermRec>:
  match keep:
    case True{}:
      r <> rest
    case False{}:
      rest

def prune_below_gov(recs: List<&2, TermRec>, +gov_eff: Nat) -> List<&2, TermRec>:
  match recs:
    case Nil{}:
      Nil{}
    case TRec{+e, t} <> rest:
      keep_rec_if(terms_prune_keep(e, gov_eff), TRec{e, t}, prune_below_gov(rest, gov_eff))

def prune_with_opt(gov_opt: Maybe<&2, Nat>, recs: List<&2, TermRec>) -> List<&2, TermRec>:
  match gov_opt:
    case None{}:
      recs
    case Some{gov_eff}:
      prune_below_gov(recs, gov_eff)

def prune_terms_for_epoch(+recs: List<&2, TermRec>, target: Nat) -> List<&2, TermRec>:
  prune_with_opt(governing_eff_scan(recs, target, None{}), recs)

def seed_baseline_if(en: Bool, old_t: TermsPair) -> List<&2, TermRec>:
  match en:
    case True{}:
      [TRec{0n, old_t}]
    case False{}:
      Nil{}

def update_terms_nonempty(recs: List<&2, TermRec>, old_t: TermsPair, new_t: TermsPair, cur_epoch: Nat, unset_epoch: Nat) -> List<&2, TermRec>:
  match recs:
    case Nil{}:
      terms_upsert(seed_baseline_if(terms_seed_baseline_enabled(), old_t), terms_effective_epoch(cur_epoch), new_t)
    case r <> rest:
      terms_upsert(prune_terms_for_epoch(r <> rest, unset_epoch), terms_effective_epoch(cur_epoch), new_t)

def update_pillar_terms(spork_active: Bool, recs: List<&2, TermRec>, old_t: TermsPair, new_t: TermsPair, cur_epoch: Nat, unset_epoch: Nat) -> List<&2, TermRec>:
  match spork_active:
    case False{}:
      recs
    case True{}:
      update_terms_nonempty(recs, old_t, new_t, cur_epoch, unset_epoch)

# =============================================================================
# Section 4: Pillar Two-Pool Reward Split & Zero-Backer Fallback
# =============================================================================

type PillarSplitRes is Data:
  PSplit{owner_payout: Nat, backer_payouts: List<&2, Nat>}

# Mutant 15 hook: pillar-zero-expected-pays-block-reward
def pillar_zero_exp_guard() -> Bool:
  True{}

# Mutant 16 hook: pillar-zero-backer-burns-to-give
def zero_backer_fallback(tg: Nat) -> Nat:
  tg

# Mutant 17 hook: pillar-swaps-give-block-and-delegate
def pillar_to_give_num(br: Nat, dr: Nat, gb: Nat, gd: Nat) -> Nat:
  Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr))

# Mutant 18 hook: pillar-to-give-uses-ceil-div
def pillar_pct_div(num: Nat) -> Nat:
  Nat.div(num, 100n)

# Mutant 19 hook: pillar-backer-share-uses-ceil-div
def backer_share_div(num: Nat, +den: Nat) -> Nat:
  Nat.div(num, den)

# Mutant 20 hook: pillar-deleg-reward-skips-exp-division
def pillar_deleg_div_exp(num: Nat, exp_n: Nat) -> Nat:
  Nat.div(num, exp_n)

def pillar_block_reward_step(zero_exp: Bool, p_mom: Nat, prod: Nat) -> Nat:
  match zero_exp:
    case True{}:
      0n
    case False{}:
      Nat.mul(p_mom, prod)

def pillar_block_reward(p_mom: Nat, prod: Nat, exp_n: Nat) -> Nat:
  pillar_block_reward_step(Bool.and(pillar_zero_exp_guard(), Nat.is_eq(exp_n, 0n)), p_mom, prod)

def pillar_deleg_reward(d_mom: Nat, prod: Nat, exp_n: Nat, w_p: Nat, b_exp_tot: Nat, w_tot: Nat) -> Nat:
  match exp_n w_tot:
    case 0n _:
      0n
    case _ 0n:
      0n
    case 1n+ep 1n+wp:
      num = Nat.mul(d_mom, Nat.mul(prod, Nat.mul(w_p, b_exp_tot)))
      Nat.div(pillar_deleg_div_exp(num, 1n+ep), 1n+wp)

def pillar_to_give(br: Nat, dr: Nat, gb: Nat, gd: Nat) -> Nat:
  pillar_pct_div(pillar_to_give_num(br, dr, gb, gd))

def backer_payouts_go(ws: List<&2, Nat>, +to_give: Nat, +total_w: Nat) -> List<&2, Nat>:
  match ws:
    case Nil{}:
      Nil{}
    case w <> rest:
      backer_share_div(Nat.mul(to_give, w), total_w) <> backer_payouts_go(rest, to_give, total_w)

def pillar_split_by_total(total_w: Nat, owner_base: Nat, to_give: Nat, ws: List<&2, Nat>) -> PillarSplitRes:
  match total_w:
    case 0n:
      PSplit{Nat.add(owner_base, zero_backer_fallback(to_give)), Nil{}}
    case 1n+tw:
      PSplit{owner_base, backer_payouts_go(ws, to_give, 1n+tw)}

def pillar_split(+br: Nat, +dr: Nat, gb: Nat, gd: Nat, total_w: Nat, ws: List<&2, Nat>) -> PillarSplitRes:
  total_r = Nat.add(br, dr)
  +tg = pillar_to_give(br, dr, gb, gd)
  owner_base = Nat.sub(total_r, tg)
  pillar_split_by_total(total_w, owner_base, tg, ws)

def psplit_owner(r: PillarSplitRes) -> Nat:
  match r:
    case PSplit{o, _}:
      o

def psplit_backers(r: PillarSplitRes) -> List<&2, Nat>:
  match r:
    case PSplit{_, bs}:
      bs

# =============================================================================
# Section 5: Sentinel Strict `> 90%` Uptime & Equal-Share Distribution
# =============================================================================

type SentShare is Data:
  SShare{znn: Nat, qsr: Nat}

# Mutant 21 hook: sentinel-90pct-uses-ge-not-gt
def sentinel_gt90_cmp(lhs: Nat, rhs: Nat) -> Bool:
  Nat.is_lt(lhs, rhs)

# Mutant 22 hook: sentinel-ignores-start-lt-end
def sentinel_nonpos_result() -> Bool:
  False{}

# Mutant 23 hook: sentinel-share-uses-ceil-div
def sentinel_div(tot: Nat, +cnt: Nat) -> Nat:
  Nat.div(tot, cnt)

# Mutant 24 hook: sentinel-allows-reregister-after-revoke
def sentinel_reject_existing(already_exists: Bool) -> Bool:
  Bool.not(already_exists)

def sentinel_uptime_eligible(day_secs: Nat, +start_t: Nat, +end_t: Nat) -> Bool:
  pick_bool(
    Nat.is_lt(start_t, end_t),
    sentinel_gt90_cmp(Nat.mul(day_secs, 90n), Nat.mul(Nat.sub(end_t, start_t), 100n)),
    sentinel_nonpos_result())

def sentinel_distribute(z_tot: Nat, q_tot: Nat, +elig_count: Nat) -> SentShare:
  match elig_count:
    case 0n:
      SShare{0n, 0n}
    case 1n+cp:
      SShare{sentinel_div(z_tot, 1n+cp), sentinel_div(q_tot, 1n+cp)}

def sshare_znn(s: SentShare) -> Nat:
  match s:
    case SShare{z, _}:
      z

def sshare_qsr(s: SentShare) -> Nat:
  match s:
    case SShare{_, q}:
      q

def sentinel_register_allowed(already_exists: Bool, znn_amt: Nat, req_znn: Nat) -> Bool:
  Bool.and(sentinel_reject_existing(already_exists), Nat.is_eq(znn_amt, req_znn))

# =============================================================================
# Section 6: Stake Duration Weighting `((9 + months) * Amount) / 10` & Pruning
# =============================================================================

# Mutant 25 hook: stake-weight-offset-uses-10-not-9
def stake_base_offset() -> Nat:
  9n

# Mutant 26 hook: stake-share-uses-ceil-div
def stake_share_div(num: Nat, +den: Nat) -> Nat:
  Nat.div(num, den)

# Mutant 27 hook: stake-pre-dp-prunes-when-zero-sum
def stake_zero_sum_prune_gate(is_dp: Bool) -> Bool:
  is_dp

def stake_valid_months(+months: Nat) -> Bool:
  Bool.and(Nat.is_le(1n, months), Nat.is_le(months, 12n))

def stake_weighted_amount(amt: Nat, months: Nat) -> Nat:
  Nat.div(Nat.mul(Nat.add(stake_base_offset(), months), amt), 10n)

def stake_effective_end(rev_t: Nat, e_epoch: Nat) -> Nat:
  match rev_t:
    case 0n:
      e_epoch
    case 1n+rp:
      nat_min(e_epoch, 1n+rp)

def stake_entry_epoch_weight(weighted_amt: Nat, start_t: Nat, rev_t: Nat, s_epoch: Nat, e_epoch: Nat) -> Nat:
  lo = nat_max(s_epoch, start_t)
  hi = stake_effective_end(rev_t, e_epoch)
  Nat.mul(Nat.sub(hi, lo), weighted_amt)

def stake_payouts_go(ws: List<&2, Nat>, +q_tot: Nat, +sum_w: Nat) -> List<&2, Nat>:
  match ws:
    case Nil{}:
      Nil{}
    case w <> rest:
      stake_share_div(Nat.mul(q_tot, w), sum_w) <> stake_payouts_go(rest, q_tot, sum_w)

def stake_distribute(q_tot: Nat, ws: List<&2, Nat>, sum_w: Nat) -> List<&2, Nat>:
  match sum_w:
    case 0n:
      Nil{}
    case 1n+sp:
      stake_payouts_go(ws, q_tot, 1n+sp)

def stake_should_prune_rev(rev_t: Nat, e_epoch: Nat, is_dp: Bool, sum_w_zero: Bool) -> Bool:
  match rev_t:
    case 0n:
      False{}
    case 1n+rp:
      Bool.and(Nat.is_lt(1n+rp, e_epoch), pick_bool(sum_w_zero, stake_zero_sum_prune_gate(is_dp), True{}))

# =============================================================================
# Section 7: MaxRewardEpochsPerCall = 50 Cap & Update Delay Guards
# =============================================================================

# Mutant 28 hook: update-post-dp-ignores-50-cap
def dp_max_epochs_cap() -> Nat:
  50n

# Mutant 29 hook: update-epoch-skips-settle-delay
def epoch_due_cutoff(epoch_end_ts: Nat, settle_delay: Nat) -> Nat:
  Nat.add(epoch_end_ts, settle_delay)

def update_height_due(last_h: Nat, frontier_h: Nat, min_gap: Nat) -> Bool:
  Nat.is_le(Nat.add(last_h, min_gap), frontier_h)

def epoch_due(frontier_ts: Nat, epoch_end_ts: Nat, settle_delay: Nat) -> Bool:
  Nat.is_le(epoch_due_cutoff(epoch_end_ts, settle_delay), frontier_ts)

def max_epochs_per_call(is_dp: Bool, pre_dp_limit: Nat) -> Nat:
  match is_dp:
    case True{}:
      dp_max_epochs_cap()
    case False{}:
      pre_dp_limit

def epochs_settled_in_call(is_dp: Bool, pre_dp_limit: Nat, due_epochs: Nat) -> Nat:
  nat_min(due_epochs, max_epochs_per_call(is_dp, pre_dp_limit))

def next_last_epoch_after_call(last_ep_plus1: Nat, is_dp: Bool, pre_dp_limit: Nat, due_epochs: Nat) -> Nat:
  Nat.add(last_ep_plus1, epochs_settled_in_call(is_dp, pre_dp_limit, due_epochs))

# =============================================================================
# Section 8: Isolated Per-Contract CollectReward Claim-Once & History
# =============================================================================

type ContractId is Data:
  CPillar{}
  CSentinel{}
  CStake{}

type DepRec is Data:
  DRec{addr: Nat, znn: Nat, qsr: Nat}

type HistRec is Data:
  HRec{addr: Nat, epoch: Nat, znn: Nat, qsr: Nat}

type ContractLedger is Data:
  CLed{deps: List<&2, DepRec>, hist: List<&2, HistRec>}

type RewardsSys is Data:
  RSys{pillar: ContractLedger, sentinel: ContractLedger, stake: ContractLedger}

type CollectRes is Data:
  CRes{ok: Bool, paid_znn: Nat, paid_qsr: Nat, next_sys: RewardsSys}

# Mutant 30 hook: collect-reward-allows-double-claim
def collect_deletes_deposit() -> Bool:
  True{}

# Mutant 31 hook: add-reward-skips-zero-write
def add_reward_writes_zero_entry() -> Bool:
  True{}

def empty_ledger() -> ContractLedger:
  CLed{Nil{}, Nil{}}

def empty_rewards_sys() -> RewardsSys:
  RSys{empty_ledger(), empty_ledger(), empty_ledger()}

def cid_eq(a: ContractId, b: ContractId) -> Bool:
  match a b:
    case CPillar{} CPillar{}:
      True{}
    case CSentinel{} CSentinel{}:
      True{}
    case CStake{} CStake{}:
      True{}
    case _ _:
      False{}

def get_ledger(sys: RewardsSys, cid: ContractId) -> ContractLedger:
  match sys cid:
    case RSys{p, _, _} CPillar{}:
      p
    case RSys{_, s, _} CSentinel{}:
      s
    case RSys{_, _, k} CStake{}:
      k

def set_ledger(sys: RewardsSys, cid: ContractId, led: ContractLedger) -> RewardsSys:
  match sys cid:
    case RSys{_, s, k} CPillar{}:
      RSys{led, s, k}
    case RSys{p, _, k} CSentinel{}:
      RSys{p, led, k}
    case RSys{p, s, _} CStake{}:
      RSys{p, s, led}

def dep_has(deps: List<&2, DepRec>, +a: Nat) -> Bool:
  match deps:
    case Nil{}:
      False{}
    case DRec{k, _, _} <> rest:
      Bool.or(Nat.is_eq(k, a), dep_has(rest, a))

def dep_get_znn(deps: List<&2, DepRec>, +a: Nat) -> Nat:
  match deps:
    case Nil{}:
      0n
    case DRec{k, z, _} <> rest:
      pick_nat(Nat.is_eq(k, a), z, dep_get_znn(rest, a))

def dep_get_qsr(deps: List<&2, DepRec>, +a: Nat) -> Nat:
  match deps:
    case Nil{}:
      0n
    case DRec{k, _, q} <> rest:
      pick_nat(Nat.is_eq(k, a), q, dep_get_qsr(rest, a))

def dep_remove_keep(hit: Bool, r: DepRec, rest: List<&2, DepRec>) -> List<&2, DepRec>:
  match hit:
    case True{}:
      rest
    case False{}:
      r <> rest

def dep_remove(deps: List<&2, DepRec>, +a: Nat) -> List<&2, DepRec>:
  match deps:
    case Nil{}:
      Nil{}
    case DRec{+k, z, q} <> rest:
      dep_remove_keep(Nat.is_eq(k, a), DRec{k, z, q}, dep_remove(rest, a))

def dep_set(deps: List<&2, DepRec>, +a: Nat, z: Nat, q: Nat) -> List<&2, DepRec>:
  DRec{a, z, q} <> dep_remove(deps, a)

def dep_total_znn(deps: List<&2, DepRec>) -> Nat:
  match deps:
    case Nil{}:
      0n
    case DRec{_, z, _} <> rest:
      Nat.add(z, dep_total_znn(rest))

def dep_total_qsr(deps: List<&2, DepRec>) -> Nat:
  match deps:
    case Nil{}:
      0n
    case DRec{_, _, q} <> rest:
      Nat.add(q, dep_total_qsr(rest))

def deps_no_dups(deps: List<&2, DepRec>) -> Bool:
  match deps:
    case Nil{}:
      True{}
    case DRec{k, _, _} <> +rest:
      Bool.and(Bool.not(dep_has(rest, k)), deps_no_dups(rest))

def hist_key_eq(k1: Nat, e1: Nat, k2: Nat, e2: Nat) -> Bool:
  Bool.and(Nat.is_eq(k1, k2), Nat.is_eq(e1, e2))

def hist_get_znn(hs: List<&2, HistRec>, +a: Nat, +e: Nat) -> Nat:
  match hs:
    case Nil{}:
      0n
    case HRec{k, ep, z, _} <> rest:
      pick_nat(hist_key_eq(k, ep, a, e), z, hist_get_znn(rest, a, e))

def hist_get_qsr(hs: List<&2, HistRec>, +a: Nat, +e: Nat) -> Nat:
  match hs:
    case Nil{}:
      0n
    case HRec{k, ep, _, q} <> rest:
      pick_nat(hist_key_eq(k, ep, a, e), q, hist_get_qsr(rest, a, e))

def hist_remove_keep(hit: Bool, r: HistRec, rest: List<&2, HistRec>) -> List<&2, HistRec>:
  match hit:
    case True{}:
      rest
    case False{}:
      r <> rest

def hist_remove(hs: List<&2, HistRec>, +a: Nat, +e: Nat) -> List<&2, HistRec>:
  match hs:
    case Nil{}:
      Nil{}
    case HRec{+k, +ep, z, q} <> rest:
      hist_remove_keep(hist_key_eq(k, ep, a, e), HRec{k, ep, z, q}, hist_remove(rest, a, e))

def hist_set(hs: List<&2, HistRec>, +a: Nat, +e: Nat, z: Nat, q: Nat) -> List<&2, HistRec>:
  HRec{a, e, z, q} <> hist_remove(hs, a, e)

def led_deps(l: ContractLedger) -> List<&2, DepRec>:
  match l:
    case CLed{d, _}:
      d

def led_hist(l: ContractLedger) -> List<&2, HistRec>:
  match l:
    case CLed{_, h}:
      h

def dep_add_step(do_write: Bool, deps: List<&2, DepRec>, a: Nat, nz: Nat, nq: Nat) -> List<&2, DepRec>:
  match do_write:
    case True{}:
      dep_set(deps, a, nz, nq)
    case False{}:
      deps

def ledger_add_reward(led: ContractLedger, +ep: Nat, +a: Nat, +z: Nat, +q: Nat) -> ContractLedger:
  match led:
    case CLed{+ds, +hs}:
      nz = Nat.add(dep_get_znn(ds, a), z)
      nq = Nat.add(dep_get_qsr(ds, a), q)
      is_zero = Bool.and(Nat.is_eq(z, 0n), Nat.is_eq(q, 0n))
      do_write = pick_bool(is_zero, add_reward_writes_zero_entry(), True{})
      ds1 = dep_add_step(do_write, ds, a, nz, nq)
      hz = Nat.add(hist_get_znn(hs, a, ep), z)
      hq = Nat.add(hist_get_qsr(hs, a, ep), q)
      hs1 = hist_set(hs, a, ep, hz, hq)
      CLed{ds1, hs1}

def add_reward(+sys: RewardsSys, +cid: ContractId, ep: Nat, a: Nat, z: Nat, q: Nat) -> RewardsSys:
  set_ledger(sys, cid, ledger_add_reward(get_ledger(sys, cid), ep, a, z, q))

def collect_remove_if(del_en: Bool, deps: List<&2, DepRec>, a: Nat) -> List<&2, DepRec>:
  match del_en:
    case True{}:
      dep_remove(deps, a)
    case False{}:
      deps

def collect_step(has_any: Bool, sys: RewardsSys, cid: ContractId, ds: List<&2, DepRec>, hs: List<&2, HistRec>, a: Nat, z: Nat, q: Nat) -> CollectRes:
  match has_any:
    case False{}:
      CRes{False{}, 0n, 0n, sys}
    case True{}:
      ds1 = collect_remove_if(collect_deletes_deposit(), ds, a)
      CRes{True{}, z, q, set_ledger(sys, cid, CLed{ds1, hs})}

def collect_reward(+sys: RewardsSys, +cid: ContractId, +a: Nat) -> CollectRes:
  +led = get_ledger(sys, cid)
  +ds = led_deps(led)
  hs = led_hist(led)
  +z = dep_get_znn(ds, a)
  +q = dep_get_qsr(ds, a)
  has_any = Bool.or(Nat.is_gt(z, 0n), Nat.is_gt(q, 0n))
  collect_step(has_any, sys, cid, ds, hs, a, z, q)

def cres_ok(r: CollectRes) -> Bool:
  match r:
    case CRes{ok, _, _, _}:
      ok

def cres_znn(r: CollectRes) -> Nat:
  match r:
    case CRes{_, z, _, _}:
      z

def cres_qsr(r: CollectRes) -> Nat:
  match r:
    case CRes{_, _, q, _}:
      q

def cres_sys(r: CollectRes) -> RewardsSys:
  match r:
    case CRes{_, _, _, s}:
      s

type AddRewardRes is Data:
  ARes{ok: Bool, next_sys: RewardsSys}

def ares_ok(r: AddRewardRes) -> Bool:
  match r:
    case ARes{ok, _}:
      ok

def ares_sys(r: AddRewardRes) -> RewardsSys:
  match r:
    case ARes{_, s}:
      s

# PR #359 uint256 overflow guard hook (suggested mutant: add-reward-ignores-u256-overflow)
def add_reward_u256_fits(+max_u256: Nat, dz: Nat, dq: Nat, hz: Nat, hq: Nat) -> Bool:
  Bool.and(
    Bool.and(Nat.is_le(dz, max_u256), Nat.is_le(dq, max_u256)),
    Bool.and(Nat.is_le(hz, max_u256), Nat.is_le(hq, max_u256)))

def add_reward_checked_step(fits: Bool, sys: RewardsSys, cid: ContractId, ep: Nat, a: Nat, z: Nat, q: Nat) -> AddRewardRes:
  match fits:
    case False{}:
      ARes{False{}, sys}
    case True{}:
      ARes{True{}, add_reward(sys, cid, ep, a, z, q)}

def add_reward_checked(+max_u256: Nat, +sys: RewardsSys, +cid: ContractId, +ep: Nat, +a: Nat, +z: Nat, +q: Nat) -> AddRewardRes:
  +led = get_ledger(sys, cid)
  +ds = led_deps(led)
  +hs = led_hist(led)
  dz = Nat.add(dep_get_znn(ds, a), z)
  dq = Nat.add(dep_get_qsr(ds, a), q)
  hz = Nat.add(hist_get_znn(hs, a, ep), z)
  hq = Nat.add(hist_get_qsr(hs, a, ep), q)
  add_reward_checked_step(add_reward_u256_fits(max_u256, dz, dq, hz, hq), sys, cid, ep, a, z, q)

# =============================================================================
# Section 9: Concrete End-to-End Verification Story
# =============================================================================

def story_rewards() -> Bool:
  # 1. Emission schedule & pool shares on 1000 units
  ok1 = Bool.and(
    Nat.is_eq(znn_epoch_units(0n), 10n),
    Bool.and(
      Nat.is_eq(znn_epoch_units(300n), 3n),
      Bool.and(
        Nat.is_eq(qsr_epoch_units(0n), 4n),
        Nat.is_eq(qsr_epoch_units(210n), 1n))))
  # 2. Delegation zero-lock & snapshot isolation
  ds0 = {DState{[DAcct{1n, 50n, Some{10n}}], [BRow{1n, [50n, 50n]}]} : DelegState}
  +ds1 = ds_undelegate(ds0, 1n)
  ok2 = Bool.and(
    Nat.is_eq(acct_bal(ds_live(ds1), 1n), 50n),
    Nat.is_eq(snap_backer_avg(ds_snap(ds1), 1n, 2n), 50n))
  # 3. EpochRewardTermsSpork protects epoch 5 when updated at epoch 5
  +recs1 = update_pillar_terms(True{}, Nil{}, TPair{0n, 50n}, TPair{0n, 0n}, 5n, 5n)
  ok3 = Bool.and(
    terms_eq(resolve_terms(True{}, recs1, TPair{0n, 0n}, 5n), TPair{0n, 50n}),
    terms_eq(resolve_terms(True{}, recs1, TPair{0n, 0n}, 6n), TPair{0n, 0n}))
  # 4. Pillar split + zero-backer fallback
  r_fb = pillar_split(100n, 100n, 50n, 50n, 0n, Nil{})
  ok4 = Nat.is_eq(psplit_owner(r_fb), 200n)
  # 5. Sentinel strict > 90% (90/100 rejected, 91/100 accepted)
  ok5 = Bool.and(
    Bool.not(sentinel_uptime_eligible(100n, 0n, 90n)),
    sentinel_uptime_eligible(100n, 0n, 91n))
  # 6. Stake duration weight & 50-epoch cap
  ok6 = Bool.and(
    Nat.is_eq(stake_weighted_amount(100n, 1n), 100n),
    Bool.and(
      Nat.is_eq(stake_weighted_amount(100n, 12n), 210n),
      Nat.is_eq(epochs_settled_in_call(True{}, 1000n, 80n), 50n)))
  # 7. CollectReward claim-once & cross-contract isolation
  s0 = add_reward(empty_rewards_sys(), CPillar{}, 0n, 1n, 40n, 10n)
  s1 = add_reward(s0, CSentinel{}, 0n, 1n, 15n, 25n)
  +c1 = collect_reward(s1, CPillar{}, 1n)
  +c2 = collect_reward(cres_sys(c1), CPillar{}, 1n)
  ok7 = Bool.and(
    cres_ok(c1),
    Bool.and(
      Nat.is_eq(cres_znn(c1), 40n),
      Bool.and(
        Bool.not(cres_ok(c2)),
        Nat.is_eq(dep_get_znn(led_deps(get_ledger(cres_sys(c1), CSentinel{})), 1n), 15n))))
  Bool.and(ok1, Bool.and(ok2, Bool.and(ok3, Bool.and(ok4, Bool.and(ok5, Bool.and(ok6, ok7))))))
