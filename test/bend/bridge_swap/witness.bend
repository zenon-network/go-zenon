import Base
import ./model.bend as M

# Concrete witnesses for all 18 registered mutants of Phase 5B (`bridge_swap`).
# Evaluates to True{} on the clean model and flips to False{} on every mutant.

# 1. swap-allows-double-claim
def w_01() -> Bool:
  es0 = {[M.SEntry{1n, 200n, 100n}] : List<&2, M.SwapEntry>}
  +r1 = M.swap_retrieve(es0, 1n, 100n)
  r2 = M.swap_retrieve(M.sres_entries(r1), 1n, 100n)
  Bool.and(M.swap_status_ok(M.sres_status(r1)), Bool.not(M.swap_status_ok(M.sres_status(r2))))

# 2. swap-decay-omits-plus-one
def w_02() -> Bool:
  Bool.and(Nat.is_eq(M.swap_decay_pct(119n), 90n), Nat.is_eq(M.swap_decay_pct(389n), 0n))

# 3. swap-decay-starts-at-epoch-0
def w_03() -> Bool:
  Bool.and(Nat.is_eq(M.swap_decay_pct(50n), 100n), Nat.is_eq(M.swap_decay_pct(118n), 100n))

# 4. owned-wrap-burns-full-amount
def w_04() -> Bool:
  +r = M.bridge_wrap(True{}, 100n, 5n, 100n, M.WVault{0n, 0n, 0n})
  Bool.and(Nat.is_eq(M.wres_burn_delta(r), 95n), Nat.is_eq(Nat.add(M.wres_burn_delta(r), M.wres_fee(r)), 100n))

# 5. unowned-wrap-locks-net-only
def w_05() -> Bool:
  +r = M.bridge_wrap(False{}, 100n, 5n, 100n, M.WVault{0n, 0n, 0n})
  Bool.and(Nat.is_eq(M.wres_lock_delta(r), 100n), Nat.is_eq(M.wvault_locked(M.wres_vault(r)), 100n))

# 6. wrap-net-skips-fee-deduction
def w_06() -> Bool:
  +r = M.bridge_wrap(False{}, 100n, 5n, 100n, M.WVault{0n, 0n, 0n})
  Bool.and(Nat.is_eq(M.wres_net(r), 95n), Nat.is_eq(Nat.add(M.wres_fee(r), M.wres_net(r)), 100n))

# 7. unwrap-ignores-log-index
def w_07() -> Bool:
  bs0 = {M.BState{Nil{}, 100n} : M.BridgeState}
  +u1 = M.bridge_unwrap(True{}, bs0, 7n, 0n, 10n, 30n, True{})
  u_dup = M.bridge_unwrap(True{}, M.bres_state(u1), 7n, 0n, 10n, 30n, True{})
  u_diff = M.bridge_unwrap(True{}, M.bres_state(u1), 7n, 1n, 10n, 30n, True{})
  Bool.and(M.bstatus_ok(M.bres_status(u1)),
    Bool.and(Bool.not(M.bstatus_ok(M.bres_status(u_dup))), M.bstatus_ok(M.bres_status(u_diff))))

# 8. redeem-skips-delay-check
def w_08() -> Bool:
  bs0 = {M.BState{Nil{}, 100n} : M.BridgeState}
  u1 = M.bridge_unwrap(True{}, bs0, 7n, 0n, 10n, 30n, True{})
  r_early = M.bridge_redeem(True{}, M.bres_state(u1), 7n, 0n, 14n, 5n)
  Bool.not(M.bstatus_ok(M.bres_status(r_early)))

# 9. redeem-allows-revoked
def w_09() -> Bool:
  bs0 = {M.BState{Nil{}, 100n} : M.BridgeState}
  u1 = M.bridge_unwrap(True{}, bs0, 7n, 0n, 10n, 30n, True{})
  rv = M.bridge_revoke_unwrap(M.bres_state(u1), 7n, 0n)
  r_rev = M.bridge_redeem(True{}, M.bres_state(rv), 7n, 0n, 20n, 5n)
  Bool.not(M.bstatus_ok(M.bres_status(r_rev)))

# 10. redeem-allows-double-redeem
def w_10() -> Bool:
  bs0 = {M.BState{Nil{}, 100n} : M.BridgeState}
  u1 = M.bridge_unwrap(True{}, bs0, 7n, 0n, 10n, 30n, True{})
  +r1 = M.bridge_redeem(True{}, M.bres_state(u1), 7n, 0n, 15n, 5n)
  r2 = M.bridge_redeem(True{}, M.bres_state(r1), 7n, 0n, 20n, 5n)
  Bool.and(M.bstatus_ok(M.bres_status(r1)), Bool.not(M.bstatus_ok(M.bres_status(r2))))

# 11. unhalt-cooldown-uses-le
def w_11() -> Bool:
  Bool.and(
    Bool.not(M.bridge_can_perform_action(True{}, 5n, False{}, 10n, 5n, 15n, True{})),
    M.bridge_can_perform_action(True{}, 5n, False{}, 10n, 5n, 16n, True{}))

def is_tc_not_due(st: M.TCStatus) -> Bool:
  match st:
    case M.TCNotDue{}:
      True{}
    case _:
      False{}

def is_tc_executed(st: M.TCStatus) -> Bool:
  match st:
    case M.TCExecuted{}:
      True{}
    case _:
      False{}

# 12. time-challenge-uses-le-not-lt
def w_12() -> Bool:
  r1 = M.time_challenge_step(M.CState{0n, 0n}, 9n, 5n, 10n)
  +r2 = M.time_challenge_step(M.tcres_state(r1), 9n, 5n, 15n)
  r3 = M.time_challenge_step(M.tcres_state(r2), 9n, 5n, 16n)
  Bool.and(is_tc_not_due(M.tcres_status(r2)), is_tc_executed(M.tcres_status(r3)))

# 13. guardian-majority-uses-ge
def w_13() -> Bool:
  Bool.and(
    Bool.not(M.guardian_majority_reached(3n, 6n)),
    Bool.and(Bool.not(M.guardian_majority_reached(2n, 5n)), M.guardian_majority_reached(4n, 6n)))

# 14. liquidity-tuple-post-dp-uses-wrapped-sum
def w_14() -> Bool:
  Bool.and(
    Bool.not(M.validate_liquidity_tuples(True{}, [356n], [100n], 100n, 256n)),
    M.validate_liquidity_tuples(False{}, [356n], [100n], 100n, 256n))

# 15. legacy-liquidity-fixes-11th-epoch-skip
def w_15() -> Bool:
  +lu = M.legacy_liq_update(12n, 0n)
  Bool.and(Nat.is_eq(M.lures_last_ep(lu), 11n),
    Bool.and(Nat.is_eq(M.lures_paid(lu), 10n), Nat.is_eq(M.lures_skipped(lu), 1n)))

# 16. tc-not-due-uses-wrapped-sum (PR #359 overflow-safe TimeChallenge transition)
def w_16() -> Bool:
  +rw = M.time_challenge_step_bounded(256n, M.CState{9n, 250n}, 9n, 20n, 255n)
  +rnd = M.time_challenge_step_bounded(256n, M.CState{9n, 10n}, 9n, 5n, 15n)
  +rex = M.time_challenge_step_bounded(256n, M.CState{9n, 10n}, 9n, 5n, 16n)
  Bool.and(
    Bool.and(is_tc_not_due(M.tcres_status(rw)), Nat.is_eq(M.cstate_hash(M.tcres_state(rw)), 9n)),
    Bool.and(
      Bool.not(M.tc_not_due_u64_wrap(256n, 255n, 250n, 20n)),
      Bool.and(
        is_tc_not_due(M.tcres_status(rnd)),
        Bool.and(is_tc_executed(M.tcres_status(rex)), Nat.is_eq(M.cstate_hash(M.tcres_state(rex)), 0n)))))

# 17. bridge-redeem-ignores-pair-addr / bridge-redeem-ignores-redeemable (PR #359)
# Exercises the modeled unwrap -> SetTokenPair -> redeem transition directly.
def w_17() -> Bool:
  bs0 = {M.BState{Nil{}, 100n} : M.BridgeState}
  +u = M.bridge_unwrap_pair(True{}, bs0, 7n, 0n, 10n, 40n, False{}, 7n, 42n)
  +bs_reg = M.bres_state(u)
  +r_ok = M.bridge_redeem_with_pair(True{}, bs_reg, 7n, 0n, 15n, 5n, 7n, 42n, True{})
  +r_bad_addr = M.bridge_redeem_with_pair(True{}, bs_reg, 7n, 0n, 15n, 5n, 7n, 99n, True{})
  +r_bad_zts = M.bridge_redeem_with_pair(True{}, bs_reg, 7n, 0n, 15n, 5n, 8n, 42n, True{})
  +r_unred = M.bridge_redeem_with_pair(True{}, bs_reg, 7n, 0n, 15n, 5n, 7n, 42n, False{})
  Bool.and(
    Bool.and(M.bstatus_ok(M.bres_status(r_ok)),
      Bool.and(Nat.is_eq(M.bres_paid(r_ok), 40n), Nat.is_eq(M.bstate_locked(M.bres_state(r_ok)), 60n))),
    Bool.and(
      Bool.and(Bool.not(M.bstatus_ok(M.bres_status(r_bad_addr))),
        Bool.and(Nat.is_eq(M.bres_paid(r_bad_addr), 0n), Nat.is_eq(M.bstate_locked(M.bres_state(r_bad_addr)), 100n))),
      Bool.and(
        Bool.and(Bool.not(M.bstatus_ok(M.bres_status(r_bad_zts))), Nat.is_eq(M.bstate_locked(M.bres_state(r_bad_zts)), 100n)),
        Bool.and(Bool.not(M.bstatus_ok(M.bres_status(r_unred))),
          Bool.and(Nat.is_eq(M.bres_paid(r_unred), 0n), Nat.is_eq(M.bstate_locked(M.bres_state(r_unred)), 100n))))))

def main() -> Bool:
  Bool.and(w_01(),
  Bool.and(w_02(),
  Bool.and(w_03(),
  Bool.and(w_04(),
  Bool.and(w_05(),
  Bool.and(w_06(),
  Bool.and(w_07(),
  Bool.and(w_08(),
  Bool.and(w_09(),
  Bool.and(w_10(),
  Bool.and(w_11(),
  Bool.and(w_12(),
  Bool.and(w_13(),
  Bool.and(w_14(),
  Bool.and(w_15(),
  Bool.and(w_16(),
           w_17()))))))))))))))))
