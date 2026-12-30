import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Phase 4B Universal Laws (`test/bend/rewards/LAWS.bend`)
#
# 29 open universal non-vacuous `law` theorems covering every subsystem
# of spec/09 §3.5 (`rewards`) and spec/06 (§1 ABICommon, §3 Pillar, §5 Sentinel, §6 Stake),
# plus the PR #359 uint256 overflow guard in `AddReward`.
# Proven constructively in PROOF.bend with strict structural termination.

# =============================================================================
# Section 1: ZNN & QSR Emission Schedules & Pool Share Conservation (Laws 1-4)
# =============================================================================

# Law 1: NetworkZnnRewardConfig per-epoch bounds (3 <= units <= 10), tick 0 (e < 30) = 10,
# tail clamp (e >= 300) = 3, cumulative bounds (3*e <= znn_cum_units(e) <= 840 + 3*e),
# and exact tail cumulative sum (e >= 300 -> znn_cum_units(e) == 840 + 3*e).
law znn_emission_schedule_bounds:
  for +e: Nat
  for +k: Nat
  {Nat.is_le(3n, M.znn_epoch_units(e)) == True{} : Bool}
  & {Nat.is_le(M.znn_epoch_units(e), 10n) == True{} : Bool}
  & {M.znn_epoch_units(300n+k) == 3n : Nat}
  & ({Nat.is_lt(e, 30n) == True{} : Bool} -> {M.znn_epoch_units(e) == 10n : Nat})
  & {Nat.is_le(Nat.mul(3n, e), M.znn_cum_units(e)) == True{} : Bool}
  & {Nat.is_le(M.znn_cum_units(e), Nat.add(840n, Nat.mul(3n, e))) == True{} : Bool}
  & ({Nat.is_le(300n, e) == True{} : Bool} ->
       {M.znn_cum_units(e) == Nat.add(840n, Nat.mul(3n, e)) : Nat})

# Law 2: NetworkQsrRewardConfig per-epoch bounds (1 <= units <= 4), ticks 0..3 (e < 120) = 4,
# tail clamp (e >= 210) = 1, cumulative bounds (e <= qsr_cum_units(e) <= 540 + e),
# and exact tail cumulative sum (e >= 210 -> qsr_cum_units(e) == 540 + e).
law qsr_emission_schedule_bounds:
  for +e: Nat
  for +k: Nat
  {Nat.is_le(1n, M.qsr_epoch_units(e)) == True{} : Bool}
  & {Nat.is_le(M.qsr_epoch_units(e), 4n) == True{} : Bool}
  & {M.qsr_epoch_units(210n+k) == 1n : Nat}
  & ({Nat.is_lt(e, 120n) == True{} : Bool} -> {M.qsr_epoch_units(e) == 4n : Nat})
  & {Nat.is_le(e, M.qsr_cum_units(e)) == True{} : Bool}
  & {Nat.is_le(M.qsr_cum_units(e), Nat.add(540n, e)) == True{} : Bool}
  & ({Nat.is_le(210n, e) == True{} : Bool} ->
       {M.qsr_cum_units(e) == Nat.add(540n, e) : Nat})

# Law 3: Parametric percentage-table pool conservation (sum(pcts) <= 100 -> sum(shares) <= budget),
# instantiated for BOTH ZNN contract pools (50%+24%+13%+13%) and QSR contract pools (25%+25%+50%).
law pool_shares_conserve_budget:
  for +budget: Nat
  for +pcts: List<&2, Nat>
  for +z: Nat
  for +q: Nat
  ({Nat.is_le(Arith.nat_list_sum(pcts), 100n) == True{} : Bool} ->
     {Nat.is_le(Arith.nat_list_sum(Arith.pro_rata_shares(budget, pcts, 100n)), budget) == True{} : Bool})
  & {Nat.is_le(
       Nat.add(M.znn_pillar_prod_pool(z),
         Nat.add(M.znn_pillar_deleg_pool(z),
           Nat.add(M.znn_sentinel_pool(z), M.znn_liquidity_pool(z)))),
       z) == True{} : Bool}
  & {Nat.is_le(
       Nat.add(M.qsr_sentinel_pool(q),
         Nat.add(M.qsr_liquidity_pool(q), M.qsr_stake_pool(q))),
       q) == True{} : Bool}

# Law 4: Pillar per-momentum reward uses floor division so (1+mp) momentums never over-emit.
law pillar_per_momentum_pool_bounded:
  for +z: Nat
  for +mp: Nat
  {Nat.is_le(Nat.mul(M.pillar_prod_per_mom(z, 1n+mp), 1n+mp), M.znn_pillar_prod_pool(z)) == True{} : Bool}
  & {Nat.is_le(Nat.mul(M.pillar_deleg_per_mom(z, 1n+mp), 1n+mp), M.znn_pillar_deleg_pool(z)) == True{} : Bool}

# =============================================================================
# Section 2: Zero-Lock Delegation & 288-Tick Epoch Snapshot Isolation (Laws 5-8)
# =============================================================================

# Law 5: Delegation & Undelegation are strictly zero-lock: every account balance and
# total ZNN supply remain identically unchanged.
law delegation_zero_lock_preserves_balance:
  for +accts: List<&2, M.DelegAcct>
  for +a: Nat
  for +p: Nat
  for +q: Nat
  {M.acct_bal(M.delegate_acct(accts, a, p), q) == M.acct_bal(accts, q) : Nat}
  & {M.acct_bal(M.undelegate_acct(accts, a), q) == M.acct_bal(accts, q) : Nat}
  & {M.total_znn_supply(M.delegate_acct(accts, a, p)) == M.total_znn_supply(accts) : Nat}
  & {M.total_znn_supply(M.undelegate_acct(accts, a)) == M.total_znn_supply(accts) : Nat}

# Law 6: Total delegated weight never exceeds total ZNN supply, and any two distinct pillars
# have disjoint backer weights summing to <= total delegated weight.
law delegation_weights_bounded_by_supply:
  for +accts: List<&2, M.DelegAcct>
  for +p1: Nat
  for +p2: Nat
  {Nat.is_le(M.total_delegated_weight(accts), M.total_znn_supply(accts)) == True{} : Bool}
  & ({Nat.is_eq(p1, p2) == False{} : Bool} ->
       {Nat.is_le(Nat.add(M.pillar_deleg_weight(accts, p1), M.pillar_deleg_weight(accts, p2)),
          M.total_delegated_weight(accts)) == True{} : Bool})

# Law 7: Any arbitrary sequence of live delegation/balance operations
# (Delegate, Undelegate, Credit, Transfer) NEVER alters any captured epoch 288-tick snapshot,
# conserves live ZNN supply (changing by exact total OpLiveCredit amount, including credits
# and transfers to recipients without an existing live row), credits every recipient by amt
# (inserting an undelegated row for positive credits to missing accounts), and preserves
# recipient accounting on distinct-party transfers.
law epoch_snapshot_isolated_across_live_ops:
  for +ops: List<&2, M.LiveDelegOp>
  for +ds: M.DelegState
  for +bk: Nat
  for +nt: Nat
  for +to: Nat
  for +amt: Nat
  {M.ds_snap(M.ds_apply_live_ops(ops, ds)) == M.ds_snap(ds) : List<&2, M.BackerEpochRow>}
  & {M.snap_backer_avg(M.ds_snap(M.ds_apply_live_ops(ops, ds)), bk, nt) ==
     M.snap_backer_avg(M.ds_snap(ds), bk, nt) : Nat}
  & {M.total_znn_supply(M.ds_live(M.ds_apply_live_ops(ops, ds))) ==
     Nat.add(M.total_znn_supply(M.ds_live(ds)), M.live_ops_total_credits(ops)) : Nat}
  & {M.total_znn_supply(M.transfer_acct(M.ds_live(ds), bk, to, amt)) ==
     M.total_znn_supply(M.ds_live(ds)) : Nat}
  & {M.acct_bal(M.credit_acct(M.ds_live(ds), to, amt), to) ==
     Nat.add(M.acct_bal(M.ds_live(ds), to), amt) : Nat}
  & ({M.acct_has(M.ds_live(ds), to) == False{} : Bool} ->
       {M.total_delegated_weight(M.credit_acct(M.ds_live(ds), to, amt)) ==
        M.total_delegated_weight(M.ds_live(ds)) : Nat})
  & ({Nat.is_eq(bk, to) == False{} : Bool} ->
     {Nat.is_le(amt, M.acct_bal(M.ds_live(ds), bk)) == True{} : Bool} ->
       {M.acct_bal(M.transfer_acct(M.ds_live(ds), bk, to, amt), to) ==
        Nat.add(M.acct_bal(M.ds_live(ds), to), amt) : Nat})

# Law 8: A backer's averaged epoch weight over (1+ntp) ticks never exceeds its per-tick balance cap.
law epoch_backer_avg_bounded_by_max_tick:
  for +ws: List<&2, Nat>
  for +cap: Nat
  for +ntp: Nat
  for hall: {M.all_le_nat(ws, cap) == True{} : Bool}
  for hlen: {Nat.is_le(List.length(&2, Nat, ws), 1n+ntp) == True{} : Bool}
  {Nat.is_le(M.epoch_backer_avg_weight(ws, 1n+ntp), cap) == True{} : Bool}

# =============================================================================
# Section 3: EpochRewardTermsSpork — Unsettled Protection & Pruning (Laws 9-12)
# =============================================================================

# Law 9: When EpochRewardTermsSpork is inactive, resolve_terms always returns live cur_terms.
law terms_spork_inactive_uses_live_terms:
  for +recs: List<&2, M.TermRec>
  for +cur: M.TermsPair
  for +e: Nat
  {M.resolve_terms(False{}, recs, cur, e) == cur : M.TermsPair}

# Law 10: Updating terms under EpochRewardTermsSpork takes effect at exact epoch (1 + cur_e),
# preserves strict ascending sort, and consecutive updates in cur_e cleanly overwrite (1 + cur_e)
# while preserving old_t at cur_e.
law terms_update_effective_next_epoch_spec:
  for +recs: List<&2, M.TermRec>
  for +old_t: M.TermsPair
  for +mid_t: M.TermsPair
  for +new_t: M.TermsPair
  for +cur_e: Nat
  for +u: Nat
  {M.resolve_terms(True{}, M.update_pillar_terms(True{}, Nil{}, old_t, new_t, cur_e, u), old_t, 1n+cur_e) == new_t : M.TermsPair}
  & ({M.terms_strictly_sorted(recs) == True{} : Bool} ->
       {M.terms_strictly_sorted(M.update_pillar_terms(True{}, recs, old_t, new_t, cur_e, u)) == True{} : Bool})
  & ({Nat.is_le(u, cur_e) == True{} : Bool} ->
       {M.resolve_terms(True{},
          M.update_pillar_terms(True{},
            M.update_pillar_terms(True{}, Nil{}, old_t, mid_t, cur_e, u),
            mid_t, new_t, cur_e, u),
          new_t, 1n+cur_e) == new_t : M.TermsPair})
  & ({Nat.is_le(u, cur_e) == True{} : Bool} ->
       {M.resolve_terms(True{},
          M.update_pillar_terms(True{},
            M.update_pillar_terms(True{}, Nil{}, old_t, mid_t, cur_e, u),
            mid_t, new_t, cur_e, u),
          new_t, cur_e) == old_t : M.TermsPair})

# Law 11: Unsettled-epoch protection and governing-record pruning under EpochRewardTermsSpork:
#   (1) First update at cur_e seeds baseline old_t at epoch 0 protecting every e <= cur_e.
#   (2) General update at cur_e preserves resolve_terms for every unsettled epoch e in [u .. cur_e].
#   (3) Pruning strictly below target's governing record preserves resolve_terms at every e >= target
#       and keeps the record list strictly sorted.
law terms_unsettled_epochs_preserved:
  for +recs: List<&2, M.TermRec>
  for +old_t: M.TermsPair
  for +new_t: M.TermsPair
  for +cur_e: Nat
  for +u: Nat
  for +e: Nat
  ({Nat.is_le(e, cur_e) == True{} : Bool} ->
     {M.resolve_terms(True{}, M.update_pillar_terms(True{}, Nil{}, old_t, new_t, cur_e, u), new_t, e) == old_t : M.TermsPair})
  & ({M.terms_strictly_sorted(recs) == True{} : Bool} ->
     {M.terms_head_le(recs, u) == True{} : Bool} ->
     {Nat.is_le(u, e) == True{} : Bool} ->
     {Nat.is_le(e, cur_e) == True{} : Bool} ->
     {M.resolve_terms(True{}, M.update_pillar_terms(True{}, recs, old_t, new_t, cur_e, u), new_t, e) ==
      M.resolve_terms(True{}, recs, old_t, e) : M.TermsPair})
  & ({M.terms_strictly_sorted(recs) == True{} : Bool} ->
     {Nat.is_le(u, e) == True{} : Bool} ->
     {M.resolve_terms(True{}, M.prune_terms_for_epoch(recs, u), old_t, e) ==
      M.resolve_terms(True{}, recs, old_t, e) : M.TermsPair}
     & {M.terms_strictly_sorted(M.prune_terms_for_epoch(recs, u)) == True{} : Bool})

# Law 12: Valid pillar terms enforce both giveBlock <= 100 and giveDelegate <= 100.
law terms_percentages_bounded_by_100:
  for +gb: Nat
  for +gd: Nat
  for hv: {M.valid_terms(M.TPair{gb, gd}) == True{} : Bool}
  {Nat.is_le(gb, 100n) == True{} : Bool}
  & {Nat.is_le(gd, 100n) == True{} : Bool}

# =============================================================================
# Section 4: Pillar Two-Pool Split & Zero-Backer Fallback (Laws 13-17)
# =============================================================================

# Law 13: Zero denominator guards: expected == 0 yields 0 for BOTH BlockReward and DelegationReward,
# and total epoch delegation weight == 0 yields 0 DelegationReward.
law pillar_zero_denominator_earns_zero:
  for +p_mom: Nat
  for +d_mom: Nat
  for +prod: Nat
  for +exp_n: Nat
  for +w_p: Nat
  for +b_exp: Nat
  for +w_tot: Nat
  {M.pillar_block_reward(p_mom, prod, 0n) == 0n : Nat}
  & {M.pillar_deleg_reward(d_mom, prod, 0n, w_p, b_exp, w_tot) == 0n : Nat}
  & {M.pillar_deleg_reward(d_mom, prod, exp_n, w_p, b_exp, 0n) == 0n : Nat}

# Law 14: Exact pillar_to_give formula floor((gb*br + gd*dr) / 100), boundedness toGive <= br + dr,
# and exact conservation owner_base + toGive == br + dr for valid gb, gd <= 100.
law pillar_owner_plus_to_give_equals_total:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  {M.pillar_to_give(br, dr, gb, gd) == Nat.div(Nat.add(Nat.mul(gb, br), Nat.mul(gd, dr)), 100n) : Nat}
  & ({Nat.is_le(gb, 100n) == True{} : Bool} ->
     {Nat.is_le(gd, 100n) == True{} : Bool} ->
     {Nat.is_le(M.pillar_to_give(br, dr, gb, gd), Nat.add(br, dr)) == True{} : Bool}
     & {Nat.add(Nat.sub(Nat.add(br, dr), M.pillar_to_give(br, dr, gb, gd)),
          M.pillar_to_give(br, dr, gb, gd)) == Nat.add(br, dr) : Nat})

# Law 15: Zero-backer fallback: when total_backer_w == 0, RewardWithdrawAddress receives the
# ENTIRE (BlockReward + DelegationReward) including toGive (never burned!).
law pillar_zero_backer_fallback_pays_withdraw_addr:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  for +ws: List<&2, Nat>
  for hgb: {Nat.is_le(gb, 100n) == True{} : Bool}
  for hgd: {Nat.is_le(gd, 100n) == True{} : Bool}
  {M.psplit_owner(M.pillar_split(br, dr, gb, gd, 0n, ws)) == Nat.add(br, dr) : Nat}
  & {M.sum_nats(M.psplit_backers(M.pillar_split(br, dr, gb, gd, 0n, ws))) == 0n : Nat}

# Law 16: Pillar DelegationReward is monotone non-decreasing in produced blocks.
law pillar_deleg_reward_monotone_in_produced:
  for +d_mom: Nat
  for +p1: Nat
  for +p2: Nat
  for +exp_n: Nat
  for +w_p: Nat
  for +b_exp: Nat
  for +w_tot: Nat
  for hle: {Nat.is_le(p1, p2) == True{} : Bool}
  {Nat.is_le(M.pillar_deleg_reward(d_mom, p1, exp_n, w_p, b_exp, w_tot),
     M.pillar_deleg_reward(d_mom, p2, exp_n, w_p, b_exp, w_tot)) == True{} : Bool}

# Law 17: When prod <= exp and w_p <= w_tot, a pillar's DelegationReward NEVER exceeds d_mom * b_exp_tot.
law pillar_full_production_bounded_by_epoch_deleg_pool:
  for +d_mom: Nat
  for +prod: Nat
  for +ep: Nat
  for +w_p: Nat
  for +b_exp: Nat
  for +wp: Nat
  for hpe: {Nat.is_le(prod, 1n+ep) == True{} : Bool}
  for hww: {Nat.is_le(w_p, 1n+wp) == True{} : Bool}
  {Nat.is_le(M.pillar_deleg_reward(d_mom, prod, 1n+ep, w_p, b_exp, 1n+wp),
     Nat.mul(d_mom, b_exp)) == True{} : Bool}

# =============================================================================
# Section 5: Sentinel Strict `> 90%` Uptime & Re-Registration Guard (Laws 18-19)
# =============================================================================

# Law 18: Exact iff characterization of Sentinel strict `> 90%` uptime eligibility:
# eligible iff start_t < end_t AND 9 * day_secs < 10 * (end_t - start_t).
law sentinel_uptime_eligible_iff:
  for +day_secs: Nat
  for +start_t: Nat
  for +end_t: Nat
  {M.sentinel_uptime_eligible(day_secs, start_t, end_t) ==
   Bool.and(Nat.is_lt(start_t, end_t),
     Nat.is_lt(Nat.mul(9n, day_secs), Nat.mul(10n, Nat.sub(end_t, start_t)))) : Bool}

# Law 19: An address with an existing Sentinel record (even revoked) can NEVER re-register.
law sentinel_revoked_address_cannot_reregister:
  for +znn_amt: Nat
  for +req_znn: Nat
  {M.sentinel_register_allowed(True{}, znn_amt, req_znn) == False{} : Bool}

# =============================================================================
# Section 6: Stake Duration Weighting & Pruning (Laws 20-22)
# =============================================================================

# Law 20: Stake weightedAmount equals exact floor(((9 + months) * amt) / 10)
# and is monotone non-decreasing in both amount and duration months.
law stake_weight_monotone_in_months_and_amount:
  for +a1: Nat
  for +a2: Nat
  for +m1: Nat
  for +m2: Nat
  {M.stake_weighted_amount(a1, m1) == Nat.div(Nat.mul(Nat.add(9n, m1), a1), 10n) : Nat}
  & ({Nat.is_le(a1, a2) == True{} : Bool} ->
     {Nat.is_le(m1, m2) == True{} : Bool} ->
     {Nat.is_le(M.stake_weighted_amount(a1, m1), M.stake_weighted_amount(a2, m2)) == True{} : Bool})

# Law 21: A stake entry revoked at or before epoch start earns strictly 0 epoch weight.
law stake_revoked_before_epoch_earns_zero:
  for +w: Nat
  for +st: Nat
  for +rp: Nat
  for +s_ep: Nat
  for +e_ep: Nat
  for hle: {Nat.is_le(1n+rp, s_ep) == True{} : Bool}
  {M.stake_entry_epoch_weight(w, st, 1n+rp, s_ep, e_ep) == 0n : Nat}

# Law 22: When sum_w == 0, revoked entries with rev_t < e_epoch are pruned post-DP but NOT pre-DP.
law stake_prune_post_dp_vs_pre_dp_when_zero_sum:
  for +rp: Nat
  for +e_ep: Nat
  for hlt: {Nat.is_lt(1n+rp, e_ep) == True{} : Bool}
  {M.stake_should_prune_rev(1n+rp, e_ep, True{}, True{}) == True{} : Bool}
  & {M.stake_should_prune_rev(1n+rp, e_ep, False{}, True{}) == False{} : Bool}
  & {M.stake_should_prune_rev(0n, e_ep, True{}, True{}) == False{} : Bool}

# =============================================================================
# Section 7: Unified Pro-Rata & Floored-Average Pool Conservation (Law 23)
# =============================================================================

# Law 23: Shared pro-rata & floored-average pool conservation instantiated across all 4 subsystems:
#   (1) Sentinel equal-share ZNN & QSR pools (with 0-count payout == 0)
#   (2) Stake QSR epoch share distribution (with 0-weight payout == 0)
#   (3) Pillar owner + backer distribution <= BlockReward + DelegationReward
#   (4) Epoch 288-tick backer averages <= floor(total tick sum / num_ticks)
law pro_rata_distribution_conserves_pools:
  for +br: Nat
  for +dr: Nat
  for +gb: Nat
  for +gd: Nat
  for +c: Nat
  for +ws: List<&2, Nat>
  for +sum_w: Nat
  for +rows: List<&2, List<&2, Nat>>
  for +ntp: Nat
  {Nat.is_le(Nat.mul(M.sshare_znn(M.sentinel_distribute(br, dr, c)), c), br) == True{} : Bool}
  & {Nat.is_le(Nat.mul(M.sshare_qsr(M.sentinel_distribute(br, dr, c)), c), dr) == True{} : Bool}
  & {M.sshare_znn(M.sentinel_distribute(br, dr, 0n)) == 0n : Nat}
  & {M.sshare_qsr(M.sentinel_distribute(br, dr, 0n)) == 0n : Nat}
  & ({Nat.is_le(M.sum_nats(ws), sum_w) == True{} : Bool} ->
       {Nat.is_le(M.sum_nats(M.stake_distribute(dr, ws, sum_w)), dr) == True{} : Bool})
  & {M.sum_nats(M.stake_distribute(dr, ws, 0n)) == 0n : Nat}
  & ({Nat.is_le(gb, 100n) == True{} : Bool} ->
     {Nat.is_le(gd, 100n) == True{} : Bool} ->
     {Nat.is_le(M.sum_nats(ws), sum_w) == True{} : Bool} ->
     {Nat.is_le(
        Nat.add(M.psplit_owner(M.pillar_split(br, dr, gb, gd, sum_w, ws)),
          M.sum_nats(M.psplit_backers(M.pillar_split(br, dr, gb, gd, sum_w, ws)))),
        Nat.add(br, dr)) == True{} : Bool})
  & {Nat.is_le(M.sum_backer_avgs(rows, 1n+ntp), Nat.div(M.sum_all_rows(rows), 1n+ntp)) == True{} : Bool}

# =============================================================================
# Section 8: MaxRewardEpochsPerCall = 50 Cap & Update Delays (Laws 24-26)
# =============================================================================

# Law 24: checkAndPerformUpdate rejects frontier_h < last_h + min_gap and accepts >=.
law update_height_gap_enforced:
  for +lh: Nat
  for +fh: Nat
  for +gap: Nat
  ({Nat.is_lt(fh, Nat.add(lh, gap)) == True{} : Bool} ->
     {M.update_height_due(lh, fh, gap) == False{} : Bool})
  & ({Nat.is_le(Nat.add(lh, gap), fh) == True{} : Bool} ->
       {M.update_height_due(lh, fh, gap) == True{} : Bool})

# Law 25: checkAndPerformUpdateEpoch enforces frontier_ts >= epoch_end_ts + settle_delay (3600s).
law update_epoch_settle_delay_enforced:
  for +fts: Nat
  for +ets: Nat
  for +delay: Nat
  ({Nat.is_lt(fts, Nat.add(ets, delay)) == True{} : Bool} ->
     {M.epoch_due(fts, ets, delay) == False{} : Bool})
  & ({Nat.is_le(Nat.add(ets, delay), fts) == True{} : Bool} ->
       {M.epoch_due(fts, ets, delay) == True{} : Bool})

# Law 26: Post-DP Update() settles at most MaxRewardEpochsPerCall = 50 epochs per call
# (exact 50 whenever due >= 50), and advances lastEpoch monotonically without overshooting due.
law update_epoch_cap_and_monotonicity:
  for +lp1: Nat
  for +is_dp: Bool
  for +pre_lim: Nat
  for +due: Nat
  {Nat.is_le(M.epochs_settled_in_call(True{}, pre_lim, due), 50n) == True{} : Bool}
  & {Nat.is_le(M.epochs_settled_in_call(True{}, pre_lim, due), due) == True{} : Bool}
  & ({Nat.is_le(50n, due) == True{} : Bool} ->
       {M.epochs_settled_in_call(True{}, pre_lim, due) == 50n : Nat})
  & {Nat.is_le(lp1, M.next_last_epoch_after_call(lp1, is_dp, pre_lim, due)) == True{} : Bool}
  & {Nat.is_le(M.next_last_epoch_after_call(lp1, is_dp, pre_lim, due), Nat.add(lp1, due)) == True{} : Bool}
  & {M.next_last_epoch_after_call(lp1, is_dp, pre_lim, 0n) == lp1 : Nat}

# =============================================================================
# Section 9: Isolated CollectReward, Ledger Conservation & PR #359 Guard (Laws 27-29)
# =============================================================================

# Law 27: CollectReward claim-once & empty refusal:
#   - A second CollectReward on the resulting state ALWAYS fails (ok == False, paid == (0, 0)).
#   - Collecting when pending ZNN == 0 and QSR == 0 is refused and leaves state unchanged.
law collect_reward_claim_once_and_empty_refused:
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +addr: Nat
  {M.cres_ok(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == False{} : Bool}
  & {M.cres_znn(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
  & {M.cres_qsr(M.collect_reward(M.cres_sys(M.collect_reward(sys, cid, addr)), cid, addr)) == 0n : Nat}
  & ({M.dep_get_znn(M.led_deps(M.get_ledger(sys, cid)), addr) == 0n : Nat} ->
     {M.dep_get_qsr(M.led_deps(M.get_ledger(sys, cid)), addr) == 0n : Nat} ->
     {M.cres_ok(M.collect_reward(sys, cid, addr)) == False{} : Bool}
     & {M.cres_sys(M.collect_reward(sys, cid, addr)) == sys : M.RewardsSys})

# Law 28: Per-contract reward ledger isolation, exact accumulation, zero-write persistence,
# history preservation, and total pending ZNN/QSR conservation across addReward and CollectReward.
law reward_ledger_isolation_and_conservation:
  for +sys: M.RewardsSys
  for +c1: M.ContractId
  for +c2: M.ContractId
  for +ep: Nat
  for +a1: Nat
  for +a2: Nat
  for +z: Nat
  for +q: Nat
  ({M.cid_eq(c1, c2) == False{} : Bool} ->
     {M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c2) == M.get_ledger(sys, c2) : M.ContractLedger})
  & ({Nat.is_eq(a1, a2) == False{} : Bool} ->
       {M.dep_get_znn(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)), a2) ==
        M.dep_get_znn(M.led_deps(M.get_ledger(sys, c1)), a2) : Nat})
  & ({Nat.is_eq(a1, a2) == False{} : Bool} ->
       {M.dep_get_qsr(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)), a2) ==
        M.dep_get_qsr(M.led_deps(M.get_ledger(sys, c1)), a2) : Nat})
  & {M.dep_has(M.led_deps(M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c1)), a1) == True{} : Bool}
  & {M.dep_get_znn(M.led_deps(M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c1)), a1) ==
     Nat.add(M.dep_get_znn(M.led_deps(M.get_ledger(sys, c1)), a1), z) : Nat}
  & {M.dep_get_qsr(M.led_deps(M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c1)), a1) ==
     Nat.add(M.dep_get_qsr(M.led_deps(M.get_ledger(sys, c1)), a1), q) : Nat}
  & {M.hist_get_znn(M.led_hist(M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c1)), a1, ep) ==
     Nat.add(M.hist_get_znn(M.led_hist(M.get_ledger(sys, c1)), a1, ep), z) : Nat}
  & {M.hist_get_qsr(M.led_hist(M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c1)), a1, ep) ==
     Nat.add(M.hist_get_qsr(M.led_hist(M.get_ledger(sys, c1)), a1, ep), q) : Nat}
  & ({M.cid_eq(c1, c2) == False{} : Bool} ->
       {M.get_ledger(M.add_reward(sys, c1, ep, a1, z, q), c2) == M.get_ledger(sys, c2) : M.ContractLedger})
  & ({M.deps_no_dups(M.led_deps(M.get_ledger(sys, c1))) == True{} : Bool} ->
       {M.led_hist(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)) ==
        M.led_hist(M.get_ledger(sys, c1)) : List<&2, M.HistRec>}
       & {Nat.add(M.cres_znn(M.collect_reward(sys, c1, a1)),
            M.dep_total_znn(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)))) ==
          M.dep_total_znn(M.led_deps(M.get_ledger(sys, c1))) : Nat}
       & {Nat.add(M.cres_qsr(M.collect_reward(sys, c1, a1)),
            M.dep_total_qsr(M.led_deps(M.get_ledger(M.cres_sys(M.collect_reward(sys, c1, a1)), c1)))) ==
          M.dep_total_qsr(M.led_deps(M.get_ledger(sys, c1))) : Nat})

# Law 29 (PR #359): Uint256 overflow guard in AddReward (pure model / post-VM-rollback state):
#   - If ANY of the 4 sums (dep.znn + z, dep.qsr + q, hist.znn + z, hist.qsr + q) exceeds max_u256,
#     add_reward_checked rejects before either write (ok == False) and leaves RewardsSys unchanged.
#     NOTE: In Go (`internal/vm/abi_common/methods.go`), if the pending deposit sum fits while the
#     history sum overflows, `AddReward` stages `SaveRewardDeposit` before returning `errUint256Overflow`;
#     the enclosing VM checkpoint (`internal/vm/supervisor/vm.go`, `ctx.Save()` / `ctx.Reset()` via
#     `rollbackEmbedded`) discards that staged write, so the unchanged-state guarantee describes this
#     pure model and the committed reward state after VM rollback (not an unrolled-back `AddReward` call).
#   - If all 4 sums fit <= max_u256, add_reward_checked succeeds (ok == True) and equals add_reward.
law uint256_overflow_rejected_in_reward_credit:
  for +max_u256: Nat
  for +sys: M.RewardsSys
  for +cid: M.ContractId
  for +ep: Nat
  for +addr: Nat
  for +z: Nat
  for +q: Nat
  ({Nat.is_lt(max_u256, Nat.add(M.dep_get_znn(M.led_deps(M.get_ledger(sys, cid)), addr), z)) == True{} : Bool} ->
     {M.ares_ok(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == False{} : Bool}
     & {M.ares_sys(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys})
  & ({Nat.is_lt(max_u256, Nat.add(M.dep_get_qsr(M.led_deps(M.get_ledger(sys, cid)), addr), q)) == True{} : Bool} ->
     {M.ares_ok(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == False{} : Bool}
     & {M.ares_sys(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys})
  & ({Nat.is_lt(max_u256, Nat.add(M.hist_get_znn(M.led_hist(M.get_ledger(sys, cid)), addr, ep), z)) == True{} : Bool} ->
     {M.ares_ok(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == False{} : Bool}
     & {M.ares_sys(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys})
  & ({Nat.is_lt(max_u256, Nat.add(M.hist_get_qsr(M.led_hist(M.get_ledger(sys, cid)), addr, ep), q)) == True{} : Bool} ->
     {M.ares_ok(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == False{} : Bool}
     & {M.ares_sys(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == sys : M.RewardsSys})
  & ({Nat.is_le(Nat.add(M.dep_get_znn(M.led_deps(M.get_ledger(sys, cid)), addr), z), max_u256) == True{} : Bool} ->
     {Nat.is_le(Nat.add(M.dep_get_qsr(M.led_deps(M.get_ledger(sys, cid)), addr), q), max_u256) == True{} : Bool} ->
     {Nat.is_le(Nat.add(M.hist_get_znn(M.led_hist(M.get_ledger(sys, cid)), addr, ep), z), max_u256) == True{} : Bool} ->
     {Nat.is_le(Nat.add(M.hist_get_qsr(M.led_hist(M.get_ledger(sys, cid)), addr, ep), q), max_u256) == True{} : Bool} ->
     {M.ares_ok(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == True{} : Bool}
     & {M.ares_sys(M.add_reward_checked(max_u256, sys, cid, ep, addr, z, q)) == M.add_reward(sys, cid, ep, addr, z, q) : M.RewardsSys})
