import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Concrete witness checks for Phase 5A (`escrow`) mutants.
# Every witness evaluates to True{} on the unmutated model and flips to False{}
# when its corresponding mutant is applied to model.bend.

# 1. htlc-unlock-allows-at-expiry
def w_htlc_unlock_allows_at_expiry() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  r = M.htlc_unlock(s1, True{}, 20n, 1n, 100n, 32n, 777n)
  Bool.and(
    Bool.not(M.htlc_unlock_window(100n, 100n)),
    M.escrow_err_eq(M.esc_err(r), M.EErrExpired{}))

# 2. htlc-unlock-keeps-entry
def w_htlc_unlock_keeps_entry() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  +r1 = M.htlc_unlock(s1, True{}, 20n, 1n, 50n, 32n, 777n)
  r2 = M.htlc_unlock(M.esc_state(r1), True{}, 20n, 1n, 55n, 32n, 777n)
  Bool.and(
    M.esc_is_ok(r1),
    M.escrow_err_eq(M.esc_err(r2), M.EErrDataNonExistent{}))

# 3. htlc-unlock-pays-sender
def w_htlc_unlock_pays_sender() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  +r = M.htlc_unlock(s1, True{}, 99n, 1n, 50n, 32n, 777n)
  Bool.and(M.esc_is_ok(r), Nat.is_eq(M.esc_recipient(r), 20n))

# 4. htlc-proxy-default-denied
def w_htlc_proxy_default_denied() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  r = M.htlc_unlock(s1, True{}, 99n, 1n, 50n, 32n, 777n)
  Bool.and(M.proxies_allowed(Nil{}, 20n), M.esc_is_ok(r))

# 5. htlc-skips-post-dp-255-gate
def w_htlc_skips_post_dp_255_gate() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 300n, 777n))
  r_post = M.htlc_unlock(s1, True{}, 20n, 1n, 50n, 256n, 777n)
  Bool.and(
    Bool.not(M.htlc_unlock_send_ok(True{}, 0n, 256n)),
    M.escrow_err_eq(M.esc_err(r_post), M.EErrInvalidPreimage{}))

# 6. htlc-reclaim-ignores-maker
def w_htlc_reclaim_ignores_maker() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  r = M.htlc_reclaim(s1, 99n, 1n, 100n)
  M.escrow_err_eq(M.esc_err(r), M.EErrPermissionDenied{})

# 7. htlc-skips-hashlock-check
def w_htlc_skips_hashlock_check() -> Bool:
  s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  r = M.htlc_unlock(s1, True{}, 20n, 1n, 50n, 32n, 888n)
  M.escrow_err_eq(M.esc_err(r), M.EErrInvalidPreimage{})

# 8. ptlc-allows-secp256k1-reclaim-lock
def w_ptlc_allows_secp256k1_reclaim_lock() -> Bool:
  r = M.ptlc_create(M.empty_escrow(), 1n, 10n, 40n, 10n, 100n, 0n, 32n, 111n, 20n, True{}, True{}, 2n, 33n, 222n)
  Bool.and(
    Bool.not(M.ptlc_reclaim_point_type_ok(2n)),
    M.escrow_err_eq(M.esc_err(r), M.EErrInvalidPointType{}))

# 9. ptlc-allows-zero-dest-for-secp256k1
def w_ptlc_allows_zero_dest_for_secp256k1() -> Bool:
  r = M.ptlc_create(M.empty_escrow(), 1n, 10n, 40n, 10n, 100n, 2n, 33n, 111n, 0n, True{}, False{}, 0n, 0n, 0n)
  M.escrow_err_eq(M.esc_err(r), M.EErrInvalidDestination{})

# 10. ptlc-proxy-unlock-pays-sender
def w_ptlc_proxy_unlock_pays_sender() -> Bool:
  s1 = M.esc_state(M.ptlc_create(M.empty_escrow(), 1n, 10n, 40n, 10n, 100n, 0n, 32n, 111n, 0n, True{}, False{}, 0n, 0n, 0n))
  +r = M.ptlc_unlock(s1, True{}, 99n, 1n, 20n, True{}, 50n, 64n, True{})
  Bool.and(M.esc_is_ok(r), Nat.is_eq(M.esc_recipient(r), 20n))

# 11. ptlc-reclaim-skips-lock-check
def w_ptlc_reclaim_skips_lock_check() -> Bool:
  s1 = M.esc_state(M.ptlc_create(M.empty_escrow(), 1n, 10n, 40n, 10n, 100n, 0n, 32n, 111n, 20n, True{}, True{}, 1n, 32n, 222n))
  r = M.ptlc_reclaim(s1, False{}, 10n, 1n, 100n, 0n, False{})
  M.escrow_err_eq(M.esc_err(r), M.EErrReclaimSignatureRequired{})

# 12. ptlc-secp256k1-bad-scalar-wrong-err
def w_ptlc_secp256k1_bad_scalar_wrong_err() -> Bool:
  s1 = M.esc_state(M.ptlc_create(M.empty_escrow(), 1n, 10n, 40n, 10n, 100n, 2n, 33n, 111n, 20n, True{}, False{}, 0n, 0n, 0n))
  r = M.ptlc_unlock(s1, False{}, 20n, 1n, 0n, True{}, 50n, 32n, False{})
  M.escrow_err_eq(M.esc_err(r), M.EErrInvalidPointScalar{})

# 13. stake-cancel-post-dp-allows-second
def w_stake_cancel_post_dp_allows_second() -> Bool:
  s1 = M.esc_state(M.stake_create(M.empty_escrow(), 1n, 10n, 100n, 1n, 3n, 10n, 5n))
  s2 = M.esc_state(M.stake_cancel(s1, True{}, 10n, 1n, 35n))
  r_post = M.stake_cancel(s2, True{}, 10n, 1n, 40n)
  M.escrow_err_eq(M.esc_err(r_post), M.EErrStakeAlreadyRevoked{})

# 14. stake-cancel-keeps-amount-nonzero
def w_stake_cancel_keeps_amount_nonzero() -> Bool:
  s1 = M.esc_state(M.stake_create(M.empty_escrow(), 1n, 10n, 100n, 1n, 3n, 10n, 5n))
  s2 = M.esc_state(M.stake_cancel(s1, False{}, 10n, 1n, 35n))
  +r_pre2 = M.stake_cancel(s2, False{}, 10n, 1n, 40n)
  Bool.and(M.esc_is_ok(r_pre2), Nat.is_eq(M.esc_payout(r_pre2), 0n))

# 15. plasma-cancel-early-before-expiry
def w_plasma_cancel_early_before_expiry() -> Bool:
  s1 = M.esc_state(M.plasma_fuse(M.empty_escrow(), 1n, 10n, 30n, 20n, 10n, 10n, 5n, 36n))
  r = M.plasma_cancel_fuse(s1, 10n, 1n, 40n)
  M.escrow_err_eq(M.esc_err(r), M.EErrRevokeNotDue{})

# 16. plasma-cancel-keeps-zero-beneficiary
def w_plasma_cancel_keeps_zero_beneficiary() -> Bool:
  s1 = M.esc_state(M.plasma_fuse(M.empty_escrow(), 1n, 10n, 30n, 20n, 10n, 10n, 5n, 36n))
  s2 = M.esc_state(M.plasma_cancel_fuse(s1, 10n, 1n, 41n))
  Bool.not(M.ben_key_present(M.st_ben_totals(s2), 30n))

# 17. vm-failed-call-skips-refund
def w_vm_failed_call_skips_refund() -> Bool:
  +r = M.vm_exec_escrow(M.empty_escrow(), M.StepHtlcCreate{1n, 10n, 20n, 50n, 100n, 50n, 0n, 32n, 64n, 777n})
  Bool.and(Bool.not(M.vm_ok(r)), Nat.is_eq(M.vm_refund(r), 50n))

# 18. vm-descendant-depth-skips-limit
def w_vm_descendant_depth_skips_limit() -> Bool:
  +s1 = M.esc_state(M.htlc_create(M.empty_escrow(), 1n, 10n, 20n, 50n, 10n, 100n, 0n, 32n, 64n, 777n))
  +step_unlock = {M.StepHtlcUnlock{True{}, 20n, 1n, 50n, 32n, 777n} : M.EscrowStep}
  +r_over = M.vm_exec_bounded_desc(s1, step_unlock, 2n, 1n)
  +r_at = M.vm_exec_bounded_desc(s1, step_unlock, 1n, 1n)
  step_fail_unlock = {M.StepHtlcUnlock{True{}, 20n, 1n, 100n, 32n, 777n} : M.EscrowStep}
  +r_fail_unlock = M.vm_exec_bounded_desc(s1, step_fail_unlock, 2n, 1n)
  step_fail_create = {M.StepHtlcCreate{2n, 10n, 20n, 50n, 100n, 50n, 0n, 32n, 64n, 777n} : M.EscrowStep}
  +r_fail_create = M.vm_exec_bounded_desc(s1, step_fail_create, 2n, 1n)
  over_ok = Bool.and(
    Bool.not(M.vm_ok(r_over)),
    Bool.and(
      M.escrow_err_eq(M.vm_err(r_over), M.EErrMaxDescendantDepth{}),
      Bool.and(
        Nat.is_eq(M.vm_payout(r_over), 0n),
        Bool.and(
          Nat.is_eq(M.st_htlc_vault(M.vm_state(r_over)), 50n),
          M.htlcs_has(M.st_htlcs(M.vm_state(r_over)), 1n)))))
  at_ok = Bool.and(
    M.vm_ok(r_at),
    Bool.and(
      Nat.is_eq(M.vm_payout(r_at), 50n),
      Nat.is_eq(M.st_htlc_vault(M.vm_state(r_at)), 0n)))
  fail_unlock_ok = Bool.and(
    Bool.not(M.vm_ok(r_fail_unlock)),
    Bool.and(
      M.escrow_err_eq(M.vm_err(r_fail_unlock), M.EErrExpired{}),
      Nat.is_eq(M.st_htlc_vault(M.vm_state(r_fail_unlock)), 50n)))
  fail_create_ok = Bool.and(
    Bool.not(M.vm_ok(r_fail_create)),
    Bool.and(
      M.escrow_err_eq(M.vm_err(r_fail_create), M.EErrInvalidExpirationTime{}),
      Nat.is_eq(M.vm_refund(r_fail_create), 50n)))
  Bool.and(over_ok, Bool.and(at_ok, Bool.and(fail_unlock_ok, fail_create_ok)))

def all_witnesses() -> Bool:
  Bool.and(w_htlc_unlock_allows_at_expiry(),
    Bool.and(w_htlc_unlock_keeps_entry(),
      Bool.and(w_htlc_unlock_pays_sender(),
        Bool.and(w_htlc_proxy_default_denied(),
          Bool.and(w_htlc_skips_post_dp_255_gate(),
            Bool.and(w_htlc_reclaim_ignores_maker(),
              Bool.and(w_htlc_skips_hashlock_check(),
                Bool.and(w_ptlc_allows_secp256k1_reclaim_lock(),
                  Bool.and(w_ptlc_allows_zero_dest_for_secp256k1(),
                    Bool.and(w_ptlc_proxy_unlock_pays_sender(),
                      Bool.and(w_ptlc_reclaim_skips_lock_check(),
                        Bool.and(w_ptlc_secp256k1_bad_scalar_wrong_err(),
                          Bool.and(w_stake_cancel_post_dp_allows_second(),
                            Bool.and(w_stake_cancel_keeps_amount_nonzero(),
                              Bool.and(w_plasma_cancel_early_before_expiry(),
                                Bool.and(w_plasma_cancel_keeps_zero_beneficiary(),
                                  Bool.and(w_vm_failed_call_skips_refund(),
                                    w_vm_descendant_depth_skips_limit())))))))))))))))))

def main() -> Bool:
  all_witnesses()
