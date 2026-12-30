import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Concrete witness checks for all 31 Phase 4B Rewards mutants in test/bend/rewards/.
# Every witness evaluates to True{} on the unmutated model and flips to False{}
# when its corresponding mutant is applied to model.bend.

# 1. znn-tail-emission-zeroed
def w_01_znn_tail_emission_zeroed() -> Bool:
  Nat.is_eq(M.znn_epoch_units(300n), 3n)

# 2. qsr-tail-emission-inflated
def w_02_qsr_tail_emission_inflated() -> Bool:
  Nat.is_eq(M.qsr_epoch_units(210n), 1n)

# 3. znn-shares-exceed-100pct
def w_03_znn_shares_exceed_100pct() -> Bool:
  +z = {100n : Nat}
  tot = Nat.add(M.znn_pillar_prod_pool(z),
    Nat.add(M.znn_pillar_deleg_pool(z),
      Nat.add(M.znn_sentinel_pool(z), M.znn_liquidity_pool(z))))
  Nat.is_le(tot, z)

# 4. qsr-shares-exceed-100pct
def w_04_qsr_shares_exceed_100pct() -> Bool:
  +q = {100n : Nat}
  tot = Nat.add(M.qsr_sentinel_pool(q),
    Nat.add(M.qsr_liquidity_pool(q), M.qsr_stake_pool(q)))
  Nat.is_le(tot, q)

# 5. pillar-per-mom-uses-ceil-div
def w_05_pillar_per_mom_uses_ceil_div() -> Bool:
  # z = 100 => prod pool = 50; 50 / 3 = 16 (ceil would be 17, 17*3=51 > 50)
  Nat.is_le(Nat.mul(M.pillar_prod_per_mom(100n, 3n), 3n), M.znn_pillar_prod_pool(100n))

# 6. delegation-locks-znn-balance
def w_06_delegation_locks_znn_balance() -> Bool:
  accts = {[M.DAcct{1n, 50n, None{}}] : List<&2, M.DelegAcct>}
  Nat.is_eq(M.acct_bal(M.delegate_acct(accts, 1n, 10n), 1n), 50n)

# 7. delegation-counts-undelegated-znn
def w_07_delegation_counts_undelegated_znn() -> Bool:
  accts = {[M.DAcct{1n, 50n, None{}}] : List<&2, M.DelegAcct>}
  Nat.is_eq(M.pillar_deleg_weight(accts, 10n), 0n)

# 8. undelegate-wipes-past-epoch-snapshot
def w_08_undelegate_wipes_past_epoch_snapshot() -> Bool:
  ds0 = {M.DState{[M.DAcct{1n, 50n, Some{10n}}], [M.BRow{1n, [50n, 50n]}]} : M.DelegState}
  ds1 = M.ds_undelegate(ds0, 1n)
  Nat.is_eq(M.snap_backer_avg(M.ds_snap(ds1), 1n, 2n), 50n)

# 9. epoch-backer-avg-uses-ceil
def w_09_epoch_backer_avg_uses_ceil() -> Bool:
  # [1, 0] over 2 ticks: floor(1/2) = 0, ceil(1/2) = 1
  +rows = {[[1n], [1n]] : List<&2, List<&2, Nat>>}
  Nat.is_le(M.sum_backer_avgs(rows, 2n), Nat.div(M.sum_all_rows(rows), 2n))

# 10. terms-effective-at-current-epoch
def w_10_terms_effective_at_current_epoch() -> Bool:
  recs = M.update_pillar_terms(True{}, Nil{}, M.TPair{0n, 50n}, M.TPair{0n, 0n}, 5n, 5n)
  M.terms_eq(M.resolve_terms(True{}, recs, M.TPair{0n, 0n}, 5n), M.TPair{0n, 50n})

# 11. terms-skips-baseline-at-zero
def w_11_terms_skips_baseline_at_zero() -> Bool:
  recs = M.update_pillar_terms(True{}, Nil{}, M.TPair{10n, 50n}, M.TPair{0n, 0n}, 5n, 5n)
  M.terms_eq(M.resolve_terms(True{}, recs, M.TPair{0n, 0n}, 3n), M.TPair{10n, 50n})

# 12. terms-prune-deletes-governing-record
def w_12_terms_prune_deletes_governing_record() -> Bool:
  recs = {[M.TRec{0n, M.TPair{10n, 20n}}, M.TRec{4n, M.TPair{30n, 40n}}, M.TRec{10n, M.TPair{50n, 60n}}] : List<&2, M.TermRec>}
  pruned = M.prune_terms_for_epoch(recs, 5n)
  M.terms_eq(M.resolve_terms(True{}, pruned, M.TPair{99n, 99n}, 5n), M.TPair{30n, 40n})

# 13. terms-resolve-ignores-spork-uses-live
def w_13_terms_resolve_ignores_spork_uses_live() -> Bool:
  recs = {[M.TRec{0n, M.TPair{10n, 20n}}] : List<&2, M.TermRec>}
  M.terms_eq(M.resolve_terms(True{}, recs, M.TPair{0n, 0n}, 2n), M.TPair{10n, 20n})

# 14. terms-accepts-pct-over-100
def w_14_terms_accepts_pct_over_100() -> Bool:
  Bool.not(M.valid_terms(M.TPair{101n, 50n}))

# 15. pillar-zero-expected-pays-block-reward
def w_15_pillar_zero_expected_pays_block_reward() -> Bool:
  Nat.is_eq(M.pillar_block_reward(10n, 5n, 0n), 0n)

# 16. pillar-zero-backer-burns-to-give
def w_16_pillar_zero_backer_burns_to_give() -> Bool:
  r = M.pillar_split(100n, 100n, 50n, 50n, 0n, Nil{})
  Nat.is_eq(M.psplit_owner(r), 200n)

# 17. pillar-swaps-give-block-and-delegate
def w_17_pillar_swaps_give_block_and_delegate() -> Bool:
  Nat.is_eq(M.pillar_to_give(100n, 200n, 100n, 0n), 100n)

# 18. pillar-to-give-uses-ceil-div
def w_18_pillar_to_give_uses_ceil_div() -> Bool:
  # br=1, dr=0, gb=50, gd=0 => 50/100 = 0 (ceil would be 1)
  Nat.is_eq(M.pillar_to_give(1n, 0n, 50n, 0n), 0n)

# 19. pillar-backer-share-uses-ceil-div
def w_19_pillar_backer_share_uses_ceil_div() -> Bool:
  # to_give=10, backers=[1, 1, 1] total=3 => each floor(10/3)=3, sum=9<=10 (ceil would give 4*3=12>10)
  r = M.pillar_split(10n, 0n, 100n, 100n, 3n, [1n, 1n, 1n])
  Nat.is_le(M.sum_nats(M.psplit_backers(r)), 10n)

# 20. pillar-deleg-reward-skips-exp-division
def w_20_pillar_deleg_reward_skips_exp_division() -> Bool:
  # d_mom=10, prod=4, exp=4, w_p=10, b_exp=5, w_tot=10 => (10*4*10*5 / 4) / 10 = 50 <= 50
  Nat.is_le(M.pillar_deleg_reward(10n, 4n, 4n, 10n, 5n, 10n), 50n)

# 21. sentinel-90pct-uses-ge-not-gt
def w_21_sentinel_90pct_uses_ge_not_gt() -> Bool:
  Bool.not(M.sentinel_uptime_eligible(100n, 0n, 90n))

# 22. sentinel-ignores-start-lt-end
def w_22_sentinel_ignores_start_lt_end() -> Bool:
  Bool.not(M.sentinel_uptime_eligible(100n, 10n, 10n))

# 23. sentinel-share-uses-ceil-div
def w_23_sentinel_share_uses_ceil_div() -> Bool:
  Nat.is_le(Nat.mul(M.sshare_znn(M.sentinel_distribute(10n, 10n, 3n)), 3n), 10n)

# 24. sentinel-allows-reregister-after-revoke
def w_24_sentinel_allows_reregister_after_revoke() -> Bool:
  Bool.not(M.sentinel_register_allowed(True{}, 5000n, 5000n))

# 25. stake-weight-offset-uses-10-not-9
def w_25_stake_weight_offset_uses_10_not_9() -> Bool:
  Nat.is_eq(M.stake_weighted_amount(100n, 1n), 100n)

# 26. stake-share-uses-ceil-div
def w_26_stake_share_uses_ceil_div() -> Bool:
  Nat.is_le(M.sum_nats(M.stake_distribute(10n, [1n, 1n, 1n], 3n)), 10n)

# 27. stake-pre-dp-prunes-when-zero-sum
def w_27_stake_pre_dp_prunes_when_zero_sum() -> Bool:
  Bool.not(M.stake_should_prune_rev(5n, 10n, False{}, True{}))

# 28. update-post-dp-ignores-50-cap
def w_28_update_post_dp_ignores_50_cap() -> Bool:
  Nat.is_eq(M.epochs_settled_in_call(True{}, 1000n, 80n), 50n)

# 29. update-epoch-skips-settle-delay
def w_29_update_epoch_skips_settle_delay() -> Bool:
  Bool.not(M.epoch_due(105n, 100n, 10n))

# 30. collect-reward-allows-double-claim
def w_30_collect_reward_allows_double_claim() -> Bool:
  s0 = M.add_reward(M.empty_rewards_sys(), M.CPillar{}, 0n, 1n, 50n, 0n)
  c1 = M.collect_reward(s0, M.CPillar{}, 1n)
  c2 = M.collect_reward(M.cres_sys(c1), M.CPillar{}, 1n)
  Bool.not(M.cres_ok(c2))

# 31. add-reward-skips-zero-write
def w_31_add_reward_skips_zero_write() -> Bool:
  s0 = M.add_reward(M.empty_rewards_sys(), M.CPillar{}, 0n, 1n, 0n, 0n)
  M.dep_has(M.led_deps(M.get_ledger(s0, M.CPillar{})), 1n)

# 32. add-reward-ignores-u256-overflow (PR #359 guard)
def w_32_add_reward_ignores_u256_overflow() -> Bool:
  +s0 = M.add_reward(M.empty_rewards_sys(), M.CPillar{}, 0n, 1n, 90n, 10n)
  +r1 = M.add_reward_checked(100n, s0, M.CPillar{}, 0n, 1n, 15n, 0n)
  s1 = M.cres_sys(M.collect_reward(s0, M.CPillar{}, 1n))
  +r2 = M.add_reward_checked(100n, s1, M.CPillar{}, 0n, 1n, 15n, 0n)
  Bool.and(
    Bool.and(Bool.not(M.ares_ok(r1)), Nat.is_eq(M.dep_get_znn(M.led_deps(M.get_ledger(M.ares_sys(r1), M.CPillar{})), 1n), 90n)),
    Bool.and(Bool.not(M.ares_ok(r2)), Nat.is_eq(M.hist_get_znn(M.led_hist(M.get_ledger(M.ares_sys(r2), M.CPillar{})), 1n, 0n), 90n)))

# Regression check (Finding #22): live transfer & direct credit to missing recipients
# insert an undelegated row for positive credits, conserve total ZNN supply, and update
# existing recipients in place while preserving their delegation.
def w_live_transfer_missing_recipient() -> Bool:
  +ds0 = {M.DState{[M.DAcct{1n, 10n, Some{10n}}], [M.BRow{1n, [10n, 10n]}]} : M.DelegState}
  +ds1 = M.ds_apply_live_op(M.OpLiveTransfer{1n, 2n, 4n}, ds0)
  +l1 = M.ds_live(ds1)
  ok1 = Bool.and(
    Nat.is_eq(M.total_znn_supply(l1), 10n),
    Bool.and(
      Nat.is_eq(M.acct_bal(l1, 1n), 6n),
      Bool.and(
        Nat.is_eq(M.acct_bal(l1, 2n), 4n),
        Nat.is_eq(M.total_delegated_weight(l1), 6n))))
  +ds2 = M.ds_apply_live_ops([M.OpLiveDelegate{2n, 20n}, M.OpLiveTransfer{1n, 2n, 2n}], ds1)
  +l2 = M.ds_live(ds2)
  ok2 = Bool.and(
    Nat.is_eq(M.total_znn_supply(l2), 10n),
    Bool.and(
      Nat.is_eq(M.acct_bal(l2, 2n), 6n),
      Nat.is_eq(M.pillar_deleg_weight(l2, 20n), 6n)))
  +ds3 = M.ds_apply_live_ops([M.OpLiveCredit{3n, 5n}, M.OpLiveCredit{4n, 0n}], ds2)
  +l3 = M.ds_live(ds3)
  ok3 = Bool.and(
    Nat.is_eq(M.total_znn_supply(l3), 15n),
    Bool.and(
      Nat.is_eq(M.acct_bal(l3, 3n), 5n),
      Bool.and(
        Bool.not(M.acct_has(l3, 4n)),
        Nat.is_eq(M.total_delegated_weight(l3), 10n))))
  Bool.and(ok1, Bool.and(ok2, ok3))

def main() -> Bool:
  Bool.and(w_01_znn_tail_emission_zeroed(),
  Bool.and(w_02_qsr_tail_emission_inflated(),
  Bool.and(w_03_znn_shares_exceed_100pct(),
  Bool.and(w_04_qsr_shares_exceed_100pct(),
  Bool.and(w_05_pillar_per_mom_uses_ceil_div(),
  Bool.and(w_06_delegation_locks_znn_balance(),
  Bool.and(w_07_delegation_counts_undelegated_znn(),
  Bool.and(w_08_undelegate_wipes_past_epoch_snapshot(),
  Bool.and(w_09_epoch_backer_avg_uses_ceil(),
  Bool.and(w_10_terms_effective_at_current_epoch(),
  Bool.and(w_11_terms_skips_baseline_at_zero(),
  Bool.and(w_12_terms_prune_deletes_governing_record(),
  Bool.and(w_13_terms_resolve_ignores_spork_uses_live(),
  Bool.and(w_14_terms_accepts_pct_over_100(),
  Bool.and(w_15_pillar_zero_expected_pays_block_reward(),
  Bool.and(w_16_pillar_zero_backer_burns_to_give(),
  Bool.and(w_17_pillar_swaps_give_block_and_delegate(),
  Bool.and(w_18_pillar_to_give_uses_ceil_div(),
  Bool.and(w_19_pillar_backer_share_uses_ceil_div(),
  Bool.and(w_20_pillar_deleg_reward_skips_exp_division(),
  Bool.and(w_21_sentinel_90pct_uses_ge_not_gt(),
  Bool.and(w_22_sentinel_ignores_start_lt_end(),
  Bool.and(w_23_sentinel_share_uses_ceil_div(),
  Bool.and(w_24_sentinel_allows_reregister_after_revoke(),
  Bool.and(w_25_stake_weight_offset_uses_10_not_9(),
  Bool.and(w_26_stake_share_uses_ceil_div(),
  Bool.and(w_27_stake_pre_dp_prunes_when_zero_sum(),
  Bool.and(w_28_update_post_dp_ignores_50_cap(),
  Bool.and(w_29_update_epoch_skips_settle_delay(),
  Bool.and(w_30_collect_reward_allows_double_claim(),
  Bool.and(w_31_add_reward_skips_zero_write(),
  Bool.and(w_32_add_reward_ignores_u256_overflow(),
           w_live_transfer_missing_recipient()))))))))))))))))))))))))))))))))
