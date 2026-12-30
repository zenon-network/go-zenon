import Base
import ../common/arith.bend as Arith
import ./model.bend as M

# Concrete witness checks for all 16 registered Phase 4A (`ledger`) mutants plus
# 8 witnesses covering embedded rollback conservation and the 3 cross-cutting consensus laws.
# Every witness evaluates to True{} on the unmutated model and flips to False{}
# when its corresponding mutant is applied to model.bend.

# 1. send-does-not-debit
def w_send_does_not_debit() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  +r = M.ledger_send(l0, 1n, 2n, 40n, 1n)
  +l1 = M.lsr_ledger(r)
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r), M.LOk{}),
    Bool.and(
      Nat.is_eq(M.acct_balance(l1, 1n), 60n),
      Nat.is_eq(M.ledger_total_value(l1), 100n)))

# 2. send-allows-overspend
def w_send_allows_overspend() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 50n)
  +r = M.ledger_send(l0, 1n, 2n, 80n, 1n)
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r), M.LErrInsufficientBalance{}),
    Nat.is_eq(M.acct_balance(M.lsr_ledger(r), 1n), 50n))

# 3. send-skips-height-contig
def w_send_skips_height_contig() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  +r = M.ledger_send(l0, 1n, 2n, 40n, 2n)
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r), M.LErrHeightContig{}),
    Nat.is_eq(M.acct_height(M.lsr_ledger(r), 1n), 0n))

# 4. send-auto-confirms
def w_send_auto_confirms() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  M.maybe_send_eq(M.find_send(l1, 0n), Some{M.SRec{0n, 1n, 2n, 40n, False{}, False{}}})

# 5. receive-skips-height-contig
def w_receive_skips_height_contig() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  l2 = M.confirm_momentum(l1, [0n])
  +r = M.ledger_receive(l2, 2n, 0n, 2n, True{})
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r), M.LErrHeightContig{}),
    Nat.is_eq(M.acct_balance(M.lsr_ledger(r), 2n), 0n))

# 6. receive-allows-unconfirmed
def w_receive_allows_unconfirmed() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  +r = M.ledger_receive(l1, 2n, 0n, 1n, True{})
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r), M.LErrUnconfirmed{}),
    Nat.is_eq(M.acct_balance(M.lsr_ledger(r), 2n), 0n))

# 7. receive-allows-double-spend
def w_receive_allows_double_spend() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  l2 = M.confirm_momentum(l1, [0n])
  +r1 = M.ledger_receive(l2, 2n, 0n, 1n, True{})
  l3 = M.lsr_ledger(r1)
  +r2 = M.ledger_receive(l3, 2n, 0n, 2n, True{})
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r1), M.LOk{}),
    Bool.and(
      M.ledger_status_eq(M.lsr_status(r2), M.LErrAlreadyReceived{}),
      Nat.is_eq(M.acct_balance(M.lsr_ledger(r2), 2n), 40n)))

# 8. receive-ignores-strict-addressee
def w_receive_ignores_strict_addressee() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  +l2 = M.confirm_momentum(l1, [0n])
  r_strict = M.ledger_receive(l2, 3n, 0n, 1n, True{})
  r_legacy = M.ledger_receive(l2, 3n, 0n, 1n, False{})
  Bool.and(
    M.ledger_status_eq(M.lsr_status(r_strict), M.LErrReceiverMismatch{}),
    M.ledger_status_eq(M.lsr_status(r_legacy), M.LOk{}))

# 9. mainnet-gate-allows-non-mainnet-mismatch
def w_mainnet_gate_allows_non_mainnet_mismatch() -> Bool:
  Bool.and(
    M.strict_addressee_enforced(2n, 5n, 10n),
    Bool.not(M.strict_addressee_enforced(1n, 5n, 10n)))

# 10. mainnet-gate-uses-le-instead-of-lt
def w_mainnet_gate_uses_le_instead_of_lt() -> Bool:
  Bool.and(
    M.strict_addressee_enforced(1n, 10n, 10n),
    Bool.not(M.strict_addressee_enforced(1n, 9n, 10n)))

# 11. momentum-credits-balance
def w_momentum_credits_balance() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  +l2 = M.confirm_momentum(l1, [0n])
  Bool.and(
    Nat.is_eq(M.acct_balance(l2, 0n), 0n),
    Nat.is_eq(M.ledger_total_value(l2), 100n))

# 12. embedded-refund-spork-ignores-deposit
def w_embedded_refund_spork_ignores_deposit() -> Bool:
  Bool.and(
    M.emb_outcome_eq(M.embedded_receive_outcome(True{}, True{}, True{}, False{}, 25n), M.EmbDeposited{25n}),
    M.emb_outcome_eq(M.embedded_receive_outcome(False{}, True{}, True{}, False{}, 25n), M.EmbStalled{}))

# 13. rollback-stalls-post-spork-contract
def w_rollback_stalls_post_spork_contract() -> Bool:
  Bool.and(
    M.emb_outcome_eq(M.embedded_receive_outcome(True{}, True{}, False{}, False{}, 25n), M.EmbRefundContract{25n}),
    M.emb_outcome_eq(M.embedded_receive_outcome(False{}, True{}, False{}, False{}, 25n), M.EmbStalled{}))

# 14. bsearch-skips-mid-on-left
def w_bsearch_skips_mid_on_left() -> Bool:
  sp = {M.SporkSched{True{}, 12n} : M.SporkSchedule}
  M.maybe_nat_eq(M.recovery_height_bsearch(sp, 5n, 19n), Some{12n})

# 15. spork-active-at-height-one
def w_spork_active_at_height_one() -> Bool:
  +sp = {M.SporkSched{True{}, 0n} : M.SporkSchedule}
  Bool.and(
    Bool.not(M.spork_active_at(sp, 1n)),
    M.maybe_nat_eq(M.recovery_height_bsearch(sp, 0n, 1n), None{}))

# 16. burn-recovery-allows-non-burn
def w_burn_recovery_allows_non_burn() -> Bool:
  +sp = {M.SporkSched{True{}, 12n} : M.SporkSchedule}
  Bool.and(
    M.contract_receive_ma_valid(sp, True{}, True{}, 5n, 20n, 12n),
    Bool.not(M.contract_receive_ma_valid(sp, True{}, False{}, 5n, 20n, 12n)))

# 17. emb-refund-mints-double (deepened no_value_created & descendant-inclusive refund height)
def w_emb_refund_conservation() -> Bool:
  l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  l1 = M.lsr_ledger(M.ledger_send(l0, 1n, 2n, 40n, 1n))
  +l2 = M.confirm_momentum(l1, [0n])
  +l_dep = M.ledger_emb_receive(l2, 2n, 0n, 1n, True{}, True{}, True{}, True{}, False{})
  +l_usr = M.ledger_emb_receive(l2, 2n, 0n, 2n, True{}, False{}, False{}, False{}, False{})
  +l_ctr = M.ledger_emb_receive(l2, 2n, 0n, 2n, True{}, True{}, True{}, False{}, False{})
  +l_stl = M.ledger_emb_receive(l2, 2n, 0n, 1n, True{}, False{}, True{}, True{}, False{})
  l_usr_bad_h = M.ledger_emb_receive(l2, 2n, 0n, 1n, True{}, False{}, False{}, False{}, False{})
  l_dep_bad_h = M.ledger_emb_receive(l2, 2n, 0n, 2n, True{}, True{}, True{}, True{}, False{})
  Bool.and(
    Nat.is_eq(M.ledger_total_value(l_dep), 100n),
    Bool.and(
      Nat.is_eq(M.acct_height(l_dep, 2n), 1n),
      Bool.and(
        Nat.is_eq(M.ledger_total_value(l_usr), 100n),
        Bool.and(
          Nat.is_eq(M.acct_height(l_usr, 2n), 2n),
          Bool.and(
            Nat.is_eq(M.ledger_total_value(l_ctr), 100n),
            Bool.and(
              Nat.is_eq(M.acct_height(l_ctr, 2n), 2n),
              Bool.and(
                Nat.is_eq(M.ledger_total_value(l_stl), 100n),
                Bool.and(
                  Nat.is_eq(M.acct_height(l_stl, 2n), 0n),
                  Bool.and(
                    Nat.is_eq(M.acct_height(l_usr_bad_h, 2n), 0n),
                    Nat.is_eq(M.acct_height(l_dep_bad_h, 2n), 0n))))))))))

# 18. hardening-leaks-recency-when-off
def w_hardening_recency_gate() -> Bool:
  +r = {M.RuleRecency{False{}, True{}, True{}} : M.HardeningRule}
  Bool.and(
    M.rule_outcome_eq(M.gated_step(False{}, r), M.frozen_legacy_v0010_step(r)),
    Bool.not(M.rule_outcome_eq(M.gated_step(True{}, r), M.frozen_legacy_v0010_step(r))))

# 19. hardening-leaks-bridge-redeem-when-off (method availability vs active strict pair check)
def w_hardening_bridge_gate() -> Bool:
  +r_valid = {M.RuleBridgeRedeemPair{True{}, True{}, True{}} : M.HardeningRule}
  +r_zts_only = {M.RuleBridgeRedeemPair{True{}, False{}, True{}} : M.HardeningRule}
  +r_addr_only = {M.RuleBridgeRedeemPair{False{}, True{}, True{}} : M.HardeningRule}
  +r_unredeem = {M.RuleBridgeRedeemPair{True{}, True{}, False{}} : M.HardeningRule}
  Bool.and(
    M.rule_outcome_eq(M.gated_step(False{}, r_valid), M.ROBridgeUnavailable{}),
    Bool.and(
      M.rule_outcome_eq(M.gated_step(False{}, r_zts_only), M.ROBridgeUnavailable{}),
      Bool.and(
        M.rule_outcome_eq(M.gated_step(True{}, r_valid), M.ROBridgeRedeem{True{}}),
        Bool.and(
          M.rule_outcome_eq(M.gated_step(True{}, r_zts_only), M.ROBridgeRedeem{False{}}),
          Bool.and(
            M.rule_outcome_eq(M.gated_step(True{}, r_addr_only), M.ROBridgeRedeem{False{}}),
            M.rule_outcome_eq(M.gated_step(True{}, r_unredeem), M.ROBridgeRedeem{False{}}))))))

# 20. verify-skips-plasma-cap
def w_verify_plasma_cap() -> Bool:
  +l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  blk_over = {M.VSend{1n, 2n, 40n, 1n, False{}, 200n, 10n} : M.VerifierBlock}
  blk_ok = {M.VSend{1n, 2n, 40n, 1n, False{}, 100n, 10n} : M.VerifierBlock}
  Bool.and(
    Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_over, 100n, False{}, 0n, False{}, True{}, True{}))),
    M.verify_res_accepted(M.verify_block(l0, blk_ok, 100n, False{}, 0n, False{}, True{}, True{})))

# 21. verify-skips-pow-target
def w_verify_pow_target() -> Bool:
  +l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  blk_low = {M.VSend{1n, 2n, 40n, 1n, False{}, 50n, 5n} : M.VerifierBlock}
  blk_ok = {M.VSend{1n, 2n, 40n, 1n, False{}, 50n, 10n} : M.VerifierBlock}
  Bool.and(
    Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_low, 100n, True{}, 10n, False{}, True{}, True{}))),
    M.verify_res_accepted(M.verify_block(l0, blk_ok, 100n, True{}, 10n, False{}, True{}, True{})))

# 22. verify-skips-recency-post-dp (distinguishing independent canonicality vs DP-gated recency)
def w_verify_recency_post_dp() -> Bool:
  +l0 = M.ledger_fund(M.empty_ledger(), 1n, 100n)
  +blk_user = {M.VSend{1n, 2n, 40n, 1n, False{}, 50n, 10n} : M.VerifierBlock}
  +blk_emb = {M.VSend{1n, 2n, 40n, 1n, True{}, 50n, 10n} : M.VerifierBlock}
  Bool.and(
    Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_user, 100n, False{}, 0n, True{}, True{}, False{}))),
    Bool.and(
      M.verify_res_accepted(M.verify_block(l0, blk_user, 100n, False{}, 0n, True{}, True{}, True{})),
      Bool.and(
        Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_user, 100n, False{}, 0n, False{}, False{}, True{}))),
        Bool.and(
          Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_emb, 100n, False{}, 0n, True{}, False{}, True{}))),
          Bool.and(
            Bool.not(M.verify_res_accepted(M.verify_block(l0, blk_emb, 100n, False{}, 0n, False{}, False{}, True{}))),
            Bool.and(
              M.verify_res_accepted(M.verify_block(l0, blk_user, 100n, False{}, 0n, False{}, True{}, False{})),
              M.verify_res_accepted(M.verify_block(l0, blk_emb, 100n, False{}, 0n, True{}, True{}, False{}))))))))

# 23. token-burn-allows-total-underflow
def w_token_burn_total_underflow() -> Bool:
  +r_bad = M.token_burn(50n, 100n, True{}, 60n)
  +r_ok = M.token_burn(50n, 100n, True{}, 20n)
  Bool.and(
    M.token_burn_status_eq(M.tb_status(r_bad), M.TBErrUnderflow{}),
    Bool.and(
      Nat.is_eq(M.tb_total_supply(r_bad), 50n),
      Bool.and(
        M.token_burn_status_eq(M.tb_status(r_ok), M.TBOk{}),
        Nat.is_eq(M.tb_total_supply(r_ok), 30n))))

# 24. token-burn-allows-nonmintable-max-underflow
def w_token_burn_max_underflow() -> Bool:
  +r_bad = M.token_burn(100n, 40n, False{}, 50n)
  +r_ok = M.token_burn(100n, 40n, False{}, 30n)
  Bool.and(
    M.token_burn_status_eq(M.tb_status(r_bad), M.TBErrUnderflow{}),
    Bool.and(
      Nat.is_eq(M.tb_total_supply(r_bad), 100n),
      Bool.and(
        Nat.is_eq(M.tb_max_supply(r_bad), 40n),
        Bool.and(
          M.token_burn_status_eq(M.tb_status(r_ok), M.TBOk{}),
          Bool.and(
            Nat.is_eq(M.tb_total_supply(r_ok), 70n),
            Nat.is_eq(M.tb_max_supply(r_ok), 10n))))))

def all_witnesses() -> Bool:
  Bool.and(w_send_does_not_debit(),
    Bool.and(w_send_allows_overspend(),
      Bool.and(w_send_skips_height_contig(),
        Bool.and(w_send_auto_confirms(),
          Bool.and(w_receive_skips_height_contig(),
            Bool.and(w_receive_allows_unconfirmed(),
              Bool.and(w_receive_allows_double_spend(),
                Bool.and(w_receive_ignores_strict_addressee(),
                  Bool.and(w_mainnet_gate_allows_non_mainnet_mismatch(),
                    Bool.and(w_mainnet_gate_uses_le_instead_of_lt(),
                      Bool.and(w_momentum_credits_balance(),
                        Bool.and(w_embedded_refund_spork_ignores_deposit(),
                          Bool.and(w_rollback_stalls_post_spork_contract(),
                            Bool.and(w_bsearch_skips_mid_on_left(),
                              Bool.and(w_spork_active_at_height_one(),
                                Bool.and(w_burn_recovery_allows_non_burn(),
                                  Bool.and(w_emb_refund_conservation(),
                                    Bool.and(w_hardening_recency_gate(),
                                      Bool.and(w_hardening_bridge_gate(),
                                        Bool.and(w_verify_plasma_cap(),
                                          Bool.and(w_verify_pow_target(),
                                            Bool.and(w_verify_recency_post_dp(),
                                              Bool.and(w_token_burn_total_underflow(),
                                                w_token_burn_max_underflow())))))))))))))))))))))))

def main() -> Bool:
  all_witnesses()
